package routing

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"
)

func TestShadowSaturationAndDiff(t *testing.T) {
	primary := RouteResult{DistanceMeters: 100, DurationSeconds: 50, Engine: "primary"}
	started, release := make(chan struct{}, 1), make(chan struct{})
	var calls atomic.Int32
	diffs := make(chan ShadowDiff, 2)
	shadow := routeFunc(func(ctx context.Context, r RouteRequest) (RouteResult, error) {
		calls.Add(1)
		started <- struct{}{}
		select {
		case <-release:
			if r.Waypoints[0].Lat != 1 {
				t.Error("mutable shadow input")
			}
			return RouteResult{DistanceMeters: 90, DurationSeconds: 60}, nil
		case <-ctx.Done():
			return RouteResult{}, ctx.Err()
		}
	})
	s := must(NewShadowRouter(ShadowConfig{Primary: fixedResult(primary, nil), Shadow: shadow, SampleRate: 1, MaxInFlight: 1, OnDiff: func(d ShadowDiff) { diffs <- d }}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := RouteRequest{Waypoints: []Point{{1, 2}}}
	if got := must(s.Route(ctx, req)); got != primary {
		t.Fatal(got)
	}
	receive(t, started)
	cancel()
	req.Waypoints[0].Lat = 2
	for range 100 {
		if got := must(s.Route(t.Context(), req)); got != primary {
			t.Fatal(got)
		}
	}
	close(release)
	d := receive(t, diffs)
	if calls.Load() != 1 || d.Primary != primary || d.ShadowErr != nil || d.DistanceDeltaMeters != -10 || d.DistanceDeltaPct != -10 || d.DurationDeltaSeconds != 10 || d.DurationDeltaPct != 20 {
		t.Fatalf("%+v, calls=%d", d, calls.Load())
	}
}

func TestShadowPolicy(t *testing.T) {
	diffs := make(chan ShadowDiff, 1)
	cfg := ShadowConfig{Primary: fixedResult(RouteResult{}, nil), Shadow: routeFunc(func(ctx context.Context, _ RouteRequest) (RouteResult, error) {
		<-ctx.Done()
		return RouteResult{}, ctx.Err()
	}), Timeout: time.Millisecond, OnDiff: func(d ShadowDiff) { diffs <- d }}
	s := must(NewShadowRouter(cfg))
	must(s.Route(t.Context(), RouteRequest{}))
	if len(s.slots) != 0 {
		t.Fatal("unexpected comparison")
	}
	cfg.SampleRate = 1
	s = must(NewShadowRouter(cfg))
	must(s.Route(t.Context(), RouteRequest{}))
	if d := receive(t, diffs); !errors.Is(d.ShadowErr, context.DeadlineExceeded) {
		t.Fatal(d)
	}
	cfg.Shadow = fixedResult(RouteResult{DistanceMeters: 10, DurationSeconds: 10}, nil)
	s = must(NewShadowRouter(cfg))
	must(s.Route(t.Context(), RouteRequest{}))
	if d := receive(t, diffs); d.DistanceDeltaPct != 0 || d.DurationDeltaPct != 0 {
		t.Fatal(d)
	}
	cfg.Primary = fixedResult(RouteResult{}, ErrNoRoute)
	s = must(NewShadowRouter(cfg))
	if _, err := s.Route(t.Context(), RouteRequest{}); err != ErrNoRoute || len(s.slots) != 0 {
		t.Fatal(err)
	}
	for _, rate := range []float64{-1, 1.1, math.NaN()} {
		cfg.SampleRate = rate
		if _, err := NewShadowRouter(cfg); !errors.Is(err, ErrInvalidConfig) {
			t.Fatal(err)
		}
	}
}

func TestShadowPanicRecoveryReleasesSlot(t *testing.T) {
	done := make(chan struct{})
	s := must(NewShadowRouter(ShadowConfig{
		Primary:     fixedResult(RouteResult{DistanceMeters: 100, DurationSeconds: 30}, nil),
		Shadow:      routeFunc(func(context.Context, RouteRequest) (RouteResult, error) { panic("shadow boom") }),
		SampleRate:  1,
		MaxInFlight: 1,
		OnDiff:      func(ShadowDiff) {},
	}))
	if _, err := s.Route(t.Context(), RouteRequest{}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for len(s.slots) > 0 {
			time.Sleep(time.Millisecond)
		}
		close(done)
	}()
	receive(t, done)
}
