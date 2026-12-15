package routing

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"
)

type routeFunc func(context.Context, RouteRequest) (RouteResult, error)

func (f routeFunc) Route(ctx context.Context, r RouteRequest) (RouteResult, error) { return f(ctx, r) }

type observeFunc func(RouteEvent)

func (f observeFunc) OnRoute(e RouteEvent) { f(e) }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for result")
		panic("unreachable")
	}
}

func fixedResult(res RouteResult, err error) routeFunc {
	return func(context.Context, RouteRequest) (RouteResult, error) { return res, err }
}

// Signal once Route has joined the flight and selected its wait channels.
type waiterContext struct {
	context.Context
	waiting chan struct{}
}

func (c waiterContext) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestWaiterCancellation(t *testing.T) {
	for _, cancelFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "leader", false: "follower"}[cancelFirst], func(t *testing.T) {
			type traceKey struct{}
			var calls atomic.Int32
			started, release := make(chan struct{}, 2), make(chan struct{})
			router := routeFunc(func(ctx context.Context, r RouteRequest) (RouteResult, error) {
				calls.Add(1)
				if ctx.Value(traceKey{}) != "value" {
					t.Error("lost context value")
				}
				started <- struct{}{}
				select {
				case <-ctx.Done():
					return RouteResult{}, ctx.Err()
				case <-release:
					if r.Waypoints[0].Lat != 1 || r.DepartureTime.Hour() != 5 {
						t.Error("caller mutated shared request")
					}
					return RouteResult{DistanceMeters: 23}, nil
				}
			})
			chain := must(NewRouterChain(ChainConfig{Engines: []Engine{{Router: router}}, DisableCache: true}))
			departure := time.Date(2026, 1, 1, 5, 0, 0, 0, time.UTC)
			req := RouteRequest{Waypoints: []Point{{Lat: 1}}, DepartureTime: &departure}
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), traceKey{}, "value"))
			defer cancel()
			first, second := context.Context(ctx), context.Background()
			if !cancelFirst {
				first, second = context.WithoutCancel(ctx), ctx
			}
			run := func(ctx context.Context, out chan error) {
				res, err := chain.Route(ctx, req)
				if err == nil && res.DistanceMeters != 23 {
					t.Error("wrong result")
				}
				out <- err
			}
			a, b := make(chan error, 1), make(chan error, 1)
			go run(first, a)
			receive(t, started)
			waiting := make(chan struct{}, 1)
			go run(waiterContext{second, waiting}, b)
			receive(t, waiting)
			if !cancelFirst {
				a, b = b, a
			}
			cancel()
			if err := receive(t, a); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled caller: %v", err)
			}
			req.Waypoints[0].Lat = 2
			departure = departure.Add(time.Hour)
			close(release)
			if err := receive(t, b); err != nil || calls.Load() != 1 {
				t.Fatalf("sibling: %v, calls: %d", err, calls.Load())
			}
		})
	}
}

func TestFailoverAndObserver(t *testing.T) {
	timeout := routeFunc(func(ctx context.Context, _ RouteRequest) (RouteResult, error) {
		<-ctx.Done()
		return RouteResult{}, ctx.Err()
	})
	var events []RouteEvent
	chain := must(NewRouterChain(ChainConfig{
		Engines:  []Engine{{Name: "slow", Router: timeout, Timeout: time.Millisecond}, {Name: "backup", Router: fixedResult(RouteResult{DurationSeconds: 10}, nil)}},
		Observer: observeFunc(func(e RouteEvent) { events = append(events, e) }),
	}))
	for range 2 {
		r := must(chain.Route(t.Context(), RouteRequest{}))
		if r.Engine != "backup" || !r.IsRoadRoute() || r.Provenance != ProvenanceSecondary {
			t.Fatalf("%+v", r)
		}
	}
	if len(events) != 3 || !errors.Is(events[0].Err, context.DeadlineExceeded) || events[1].Provenance != ProvenanceSecondary || !events[2].CacheHit {
		t.Fatalf("%+v", events)
	}
}

func TestFallbackNeverCached(t *testing.T) {
	var calls atomic.Int32
	road := routeFunc(func(context.Context, RouteRequest) (RouteResult, error) {
		if calls.Add(1) == 1 {
			return RouteResult{}, ErrTransient
		}
		return RouteResult{DurationSeconds: 15}, nil
	})
	chain := must(NewRouterChain(ChainConfig{Engines: []Engine{{Router: road}, {Router: HaversineFallback{}}}}))
	r := must(chain.Route(t.Context(), RouteRequest{}))
	if r.IsRoadRoute() || !r.Fallback || r.Provenance != ProvenanceHaversineFallback {
		t.Fatalf("%+v", r)
	}
	if !must(chain.Route(t.Context(), RouteRequest{})).IsRoadRoute() {
		t.Fatal("fallback cached")
	}
	if (RouteResult{}).IsRoadRoute() {
		t.Fatal("unknown route billable")
	}
}

func TestCacheKeyAndEviction(t *testing.T) {
	var calls atomic.Int32
	router := routeFunc(func(context.Context, RouteRequest) (RouteResult, error) {
		return RouteResult{DistanceMeters: float64(calls.Add(1))}, nil
	})
	chain := must(NewRouterChain(ChainConfig{Engines: []Engine{{Router: router}}, CacheSize: 2}))
	a := RouteRequest{Origin: Point{1.00001, 2}}
	jitter := a
	jitter.Origin.Lat = 1.00002
	b := a
	b.Profile = "walking"
	c := a
	c.Waypoints = []Point{{3, 4}, {5, 6}}
	d := a
	now := time.Now()
	d.DepartureTime = &now
	reversed := a
	reversed.Waypoints = []Point{{5, 6}, {3, 4}}
	for _, tc := range []struct {
		req  RouteRequest
		want float64
	}{{a, 1}, {b, 2}, {jitter, 1}, {c, 3}, {b, 4}, {reversed, 5}, {d, 6}, {a, 7}} {
		if got := must(chain.Route(t.Context(), tc.req)).DistanceMeters; got != tc.want {
			t.Fatalf("%+v got %v want %v", tc.req, got, tc.want)
		}
	}
	for _, cfg := range []ChainConfig{{CacheTTL: time.Nanosecond}, {DisableCache: true}, {Precision: 6}} {
		cfg.Engines = []Engine{{Router: router}}
		ch := must(NewRouterChain(cfg))
		first := must(ch.Route(t.Context(), a))
		if cfg.CacheTTL > 0 {
			time.Sleep(time.Millisecond)
		}
		if first == must(ch.Route(t.Context(), jitter)) {
			t.Fatalf("unexpected reuse %+v", cfg)
		}
	}
}

func TestChainErrors(t *testing.T) {
	chain := must(NewRouterChain(ChainConfig{Engines: []Engine{{Router: fixedResult(RouteResult{}, ErrNoRoute)}, {Router: fixedResult(RouteResult{DistanceMeters: math.NaN()}, nil)}}}))
	if _, err := chain.Route(t.Context(), RouteRequest{}); !errors.Is(err, ErrNoRoute) || !errors.Is(err, ErrInvalidResponse) {
		t.Fatal(err)
	}
	if _, err := chain.Route(t.Context(), RouteRequest{Origin: Point{91, 0}}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := chain.Route(ctx, RouteRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	chain = must(NewRouterChain(ChainConfig{Engines: []Engine{{Router: fixedResult(RouteResult{}, ErrInvalidRequest)}, {Router: HaversineFallback{}}}}))
	if _, err := chain.Route(t.Context(), RouteRequest{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatal(err)
	}
	for _, cfg := range []ChainConfig{{}, {Engines: []Engine{{}}}, {Engines: []Engine{{Router: HaversineFallback{}, Timeout: -1}}}, {Precision: 10, Engines: []Engine{{Router: HaversineFallback{}}}}} {
		if _, err := NewRouterChain(cfg); !errors.Is(err, ErrInvalidConfig) {
			t.Fatal(err)
		}
	}
}

func TestPanicAndUnresponsiveRouterRecovery(t *testing.T) {
	panicking := routeFunc(func(context.Context, RouteRequest) (RouteResult, error) {
		panic("boom")
	})
	chain := must(NewRouterChain(ChainConfig{Engines: []Engine{
		{Name: "panic", Router: panicking},
		{Name: "backup", Router: fixedResult(RouteResult{DistanceMeters: 500, DurationSeconds: 40}, nil)},
	}}))
	res := must(chain.Route(t.Context(), RouteRequest{}))
	if res.Engine != "backup" || res.Provenance != ProvenanceSecondary {
		t.Fatalf("expected failover after panic, got %+v", res)
	}

	release := make(chan struct{})
	defer close(release)
	ignoringCtx := routeFunc(func(context.Context, RouteRequest) (RouteResult, error) {
		<-release
		return RouteResult{DistanceMeters: 999}, nil
	})
	chain = must(NewRouterChain(ChainConfig{Engines: []Engine{
		{Name: "hung", Router: ignoringCtx, Timeout: 15 * time.Millisecond},
		{Name: "backup", Router: fixedResult(RouteResult{DistanceMeters: 300, DurationSeconds: 25}, nil)},
	}}))
	start := time.Now()
	res = must(chain.Route(t.Context(), RouteRequest{}))
	if res.Engine != "backup" || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("deadline not enforced: %+v in %v", res, time.Since(start))
	}

	var calls atomic.Int32
	counter := routeFunc(func(context.Context, RouteRequest) (RouteResult, error) {
		return RouteResult{DistanceMeters: float64(calls.Add(1))}, nil
	})
	chain = must(NewRouterChain(ChainConfig{Engines: []Engine{{Router: counter}}}))
	t1 := time.Date(2026, 3, 1, 10, 12, 5, 0, time.UTC)
	t2 := time.Date(2026, 3, 1, 10, 12, 48, 0, time.UTC)
	r1 := must(chain.Route(t.Context(), RouteRequest{DepartureTime: &t1}))
	r2 := must(chain.Route(t.Context(), RouteRequest{DepartureTime: &t2}))
	if r1.DistanceMeters != r2.DistanceMeters || calls.Load() != 1 {
		t.Fatalf("sub-minute departure times did not share cache: calls=%d", calls.Load())
	}
}
