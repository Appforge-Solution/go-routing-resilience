package routing

import (
	"container/list"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"
)

// Engine is one ordered attempt. Name labels observations and fills empty
// result engine names. Timeout defaults to 2s.
type Engine struct {
	Name    string
	Router  Router
	Timeout time.Duration
}

// RouteEvent represents one upstream attempt (shared by all waiters) or cache hit.
type RouteEvent struct {
	Engine     string
	Elapsed    time.Duration
	CacheHit   bool
	Provenance Provenance
	Fallback   bool
	Err        error
}

// Observer runs synchronously outside the chain lock. Keep it fast and thread-safe.
type Observer interface{ OnRoute(RouteEvent) }

// ChainConfig controls the per-chain cache and coalescing key. Defaults are
// 4 decimal places, 1024 entries and a 30s TTL. DisableCache keeps coalescing.
type ChainConfig struct {
	Engines      []Engine
	Precision    int
	CacheSize    int
	CacheTTL     time.Duration
	DisableCache bool
	Observer     Observer
}

type routeKey struct {
	profile, path, departure string
}
type entry struct {
	key     routeKey
	result  RouteResult
	expires time.Time
}
type flight struct {
	done   chan struct{}
	result RouteResult
	err    error
}

// RouterChain shares in-flight work across callers with equivalent requests.
// Construct a separate chain for each tenant or routing policy.
type RouterChain struct {
	engines  []Engine
	scale    float64
	capacity int
	ttl      time.Duration
	observer Observer
	mu       sync.Mutex
	cache    map[routeKey]*list.Element
	lru      list.List
	flights  map[routeKey]*flight
}

// NewRouterChain copies its configuration. Precision may be 1..9 or zero for default.
func NewRouterChain(c ChainConfig) (*RouterChain, error) {
	if len(c.Engines) == 0 || c.Precision < 0 || c.Precision > 9 || c.CacheSize < 0 || c.CacheTTL < 0 {
		return nil, ErrInvalidConfig
	}
	engines := slices.Clone(c.Engines)
	for i, e := range engines {
		if e.Router == nil || e.Timeout < 0 {
			return nil, ErrInvalidConfig
		}
		if e.Timeout == 0 {
			engines[i].Timeout = 2 * time.Second
		}
		if e.Name == "" {
			engines[i].Name = fmt.Sprintf("engine-%d", i+1)
		}
	}
	if c.Precision == 0 {
		c.Precision = 4
	}
	if c.CacheSize == 0 {
		c.CacheSize = 1024
	}
	if c.DisableCache {
		c.CacheSize = 0
	}
	if c.CacheTTL == 0 {
		c.CacheTTL = 30 * time.Second
	}
	return &RouterChain{
		engines: engines, scale: math.Pow10(c.Precision), capacity: c.CacheSize, ttl: c.CacheTTL, observer: c.Observer,
		cache: make(map[routeKey]*list.Element), flights: make(map[routeKey]*flight),
	}, nil
}

func (c *RouterChain) key(r RouteRequest) routeKey {
	buf := make([]byte, 0, 16*(2+len(r.Waypoints)))
	add := func(p Point) {
		buf = binary.LittleEndian.AppendUint64(buf, uint64(int64(math.Round(p.Lat*c.scale))))
		buf = binary.LittleEndian.AppendUint64(buf, uint64(int64(math.Round(p.Lon*c.scale))))
	}
	add(r.Origin)
	for _, p := range r.Waypoints {
		add(p)
	}
	add(r.Destination)
	key := routeKey{profile: r.Profile, path: string(buf)}
	if r.DepartureTime != nil {
		key.departure = r.DepartureTime.Truncate(time.Minute).Format("2006-01-02T15:04Z07:00")
	}
	return key
}

// Route waits only for this caller's context. A flight has its own engine
// deadlines and can finish even if every waiter has gone away.
func (c *RouterChain) Route(ctx context.Context, r RouteRequest) (RouteResult, error) {
	if err := ctx.Err(); err != nil {
		return RouteResult{}, err
	}
	if !r.valid() {
		return RouteResult{}, ErrInvalidRequest
	}
	key := c.key(r)
	c.mu.Lock()
	if elem := c.cache[key]; elem != nil {
		item := elem.Value.(entry)
		if time.Now().Before(item.expires) {
			c.lru.MoveToFront(elem)
			c.mu.Unlock()
			res := item.result
			c.observe(RouteEvent{Engine: res.Engine, CacheHit: true, Provenance: res.Provenance})
			return res, nil
		}
		c.lru.Remove(elem)
		delete(c.cache, key)
	}
	f, joined := c.flights[key]
	if !joined {
		f = &flight{done: make(chan struct{})}
		c.flights[key] = f
	}
	c.mu.Unlock()
	if !joined {
		go c.run(context.WithoutCancel(ctx), r.clone(), key, f)
	}
	select {
	case <-ctx.Done():
		return RouteResult{}, ctx.Err()
	case <-f.done:
		if err := ctx.Err(); err != nil {
			return RouteResult{}, err
		}
		return f.result, f.err
	}
}

func (c *RouterChain) run(ctx context.Context, r RouteRequest, key routeKey, f *flight) {
	defer func() {
		if rec := recover(); rec != nil {
			f.result = RouteResult{}
			f.err = fmt.Errorf("%w: router panic", ErrTransient)
		}
		c.mu.Lock()
		if c.capacity > 0 && f.err == nil && f.result.IsRoadRoute() {
			item := entry{key, f.result, time.Now().Add(c.ttl)}
			c.cache[key] = c.lru.PushFront(item)
			if c.lru.Len() > c.capacity {
				oldest := c.lru.Back()
				delete(c.cache, oldest.Value.(entry).key)
				c.lru.Remove(oldest)
			}
		}
		delete(c.flights, key)
		c.mu.Unlock()
		close(f.done)
	}()
	f.result, f.err = c.route(ctx, r)
}

func (c *RouterChain) observe(event RouteEvent) {
	if c.observer != nil {
		c.observer.OnRoute(event)
	}
}

func callAttempt(ctx context.Context, r Router, req RouteRequest) (RouteResult, error) {
	type outcome struct {
		res RouteResult
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				ch <- outcome{err: fmt.Errorf("%w: router panic", ErrTransient)}
			}
		}()
		res, err := r.Route(ctx, req)
		ch <- outcome{res: res, err: err}
	}()
	select {
	case out := <-ch:
		return out.res, out.err
	case <-ctx.Done():
		return RouteResult{}, ctx.Err()
	}
}

func (c *RouterChain) route(ctx context.Context, req RouteRequest) (RouteResult, error) {
	var failures []error
	for i, e := range c.engines {
		start := time.Now()
		attempt, cancel := context.WithTimeout(ctx, e.Timeout)
		res, err := callAttempt(attempt, e.Router, req)
		if err == nil {
			err = attempt.Err()
		}
		cancel()
		if err == nil && !validMetrics(res.DistanceMeters, res.DurationSeconds) {
			err = ErrInvalidResponse
		}
		event := RouteEvent{Engine: e.Name, Elapsed: time.Since(start), Err: err}
		if err != nil {
			c.observe(event)
			failures = append(failures, fmt.Errorf("%s: %w", e.Name, err))
			if errors.Is(err, ErrInvalidRequest) || errors.Is(err, ErrInvalidConfig) {
				break
			}
			continue
		}
		if res.Engine == "" {
			res.Engine = e.Name
		}
		switch {
		case res.Fallback || res.Provenance == ProvenanceHaversineFallback:
			res.Fallback = true
			res.Provenance = ProvenanceHaversineFallback
		case i > 0 || res.Provenance == ProvenanceSecondary:
			res.Provenance = ProvenanceSecondary
		default:
			res.Provenance = ProvenancePrimary
		}
		event.Provenance, event.Fallback = res.Provenance, res.Fallback
		c.observe(event)
		return res, nil
	}
	return RouteResult{}, errors.Join(failures...)
}
