package routing

import (
	"context"
	"math/rand/v2"
	"time"
)

// ShadowDiff reports shadow minus primary. Percentages are signed
// and are zero when the primary denominator is zero. Ignore deltas on error.
type ShadowDiff struct {
	Primary, Shadow                        RouteResult
	DistanceDeltaMeters, DistanceDeltaPct  float64
	DurationDeltaSeconds, DurationDeltaPct float64
	ShadowErr                              error
}

// ShadowConfig controls sampling of successful primary requests. OnDiff is
// called concurrently within the shadow worker limit.
type ShadowConfig struct {
	Primary, Shadow Router
	SampleRate      float64
	MaxInFlight     int
	Timeout         time.Duration
	OnDiff          func(ShadowDiff)
}

// ShadowRouter returns the primary result without waiting for comparisons.
type ShadowRouter struct {
	config ShadowConfig
	slots  chan struct{}
}

// NewShadowRouter defaults to 8 simultaneous comparisons and a 2s timeout.
// SampleRate must be in [0,1]. Zero disables sampling.
func NewShadowRouter(c ShadowConfig) (*ShadowRouter, error) {
	if c.Primary == nil || c.Shadow == nil || c.OnDiff == nil || !finite(c.SampleRate) ||
		c.SampleRate < 0 || c.SampleRate > 1 || c.MaxInFlight < 0 || c.Timeout < 0 {
		return nil, ErrInvalidConfig
	}
	if c.MaxInFlight == 0 {
		c.MaxInFlight = 8
	}
	if c.Timeout == 0 {
		c.Timeout = 2 * time.Second
	}
	return &ShadowRouter{config: c, slots: make(chan struct{}, c.MaxInFlight)}, nil
}

// Route drops a sampled comparison immediately when all slots are occupied.
func (s *ShadowRouter) Route(ctx context.Context, r RouteRequest) (RouteResult, error) {
	if err := ctx.Err(); err != nil {
		return RouteResult{}, err
	}
	primary, err := s.config.Primary.Route(ctx, r)
	if err == nil && ctx.Err() == nil && rand.Float64() < s.config.SampleRate {
		select {
		case s.slots <- struct{}{}:
			go s.compare(context.WithoutCancel(ctx), r.clone(), primary)
		default:
		}
	}
	return primary, err
}

func (s *ShadowRouter) compare(ctx context.Context, req RouteRequest, primary RouteResult) {
	defer func() { <-s.slots }()
	defer func() { _ = recover() }()
	ctx, cancel := context.WithTimeout(ctx, s.config.Timeout)
	shadow, err := s.config.Shadow.Route(ctx, req)
	if err == nil {
		err = ctx.Err()
	}
	cancel()
	d := ShadowDiff{Primary: primary, Shadow: shadow, ShadowErr: err}
	if err == nil {
		d.DistanceDeltaMeters = shadow.DistanceMeters - primary.DistanceMeters
		d.DurationDeltaSeconds = shadow.DurationSeconds - primary.DurationSeconds
		if primary.DistanceMeters > 0 {
			d.DistanceDeltaPct = d.DistanceDeltaMeters / primary.DistanceMeters * 100
		}
		if primary.DurationSeconds > 0 {
			d.DurationDeltaPct = d.DurationDeltaSeconds / primary.DurationSeconds * 100
		}
	}
	s.config.OnDiff(d)
}
