package routing

import (
	"slices"
	"sync/atomic"
	"time"
)

// TripSample pairs the original, uncalibrated ETA with observed travel time.
type TripSample struct {
	DepartedAt              time.Time
	EstimatedSec, ActualSec float64
	Fallback                bool
}

// CalibratorConfig defaults to UTC, 30 samples, and a [0.8, 2.5] multiplier range.
type CalibratorConfig struct {
	Location                     *time.Location
	MinSamples                   int
	MinMultiplier, MaxMultiplier float64
}

type week [7 * 24]float64

// ETACalibrator publishes immutable weekly snapshots. Its zero value uses defaults.
type ETACalibrator struct {
	config  CalibratorConfig
	current atomic.Pointer[week]
}

func (c CalibratorConfig) defaults() CalibratorConfig {
	if c.Location == nil {
		c.Location = time.UTC
	}
	if c.MinSamples == 0 {
		c.MinSamples = 30
	}
	if c.MinMultiplier == 0 {
		c.MinMultiplier = 0.8
	}
	if c.MaxMultiplier == 0 {
		c.MaxMultiplier = 2.5
	}
	return c
}

// NewETACalibrator constructs an initially neutral calibrator.
func NewETACalibrator(c CalibratorConfig) (*ETACalibrator, error) {
	c = c.defaults()
	if c.MinSamples < 1 || !finite(c.MinMultiplier) || !finite(c.MaxMultiplier) || c.MinMultiplier <= 0 || c.MaxMultiplier < c.MinMultiplier {
		return nil, ErrInvalidConfig
	}
	return &ETACalibrator{config: c}, nil
}

func bucket(t time.Time, loc *time.Location) int {
	local := t.In(loc)
	return int(local.Weekday())*24 + local.Hour()
}

// Rebuild replaces all 168 buckets at once. Sunday midnight is bucket zero.
// Repeated daylight-saving hours share a bucket. Missing data resets to neutral.
func (c *ETACalibrator) Rebuild(samples []TripSample) {
	cfg := c.config.defaults()
	var groups [168][]float64
	for _, s := range samples {
		if s.Fallback || s.DepartedAt.IsZero() || !finite(s.EstimatedSec) || !finite(s.ActualSec) || s.EstimatedSec <= 0 || s.ActualSec <= 0 {
			continue
		}
		ratio := s.ActualSec / s.EstimatedSec
		if !finite(ratio) || ratio <= 0 {
			continue
		}
		i := bucket(s.DepartedAt, cfg.Location)
		groups[i] = append(groups[i], ratio)
	}
	next := new(week)
	for i, ratios := range groups {
		if len(ratios) < cfg.MinSamples {
			continue
		}
		slices.Sort(ratios)
		n := len(ratios)
		median := ratios[n/2]
		if n%2 == 0 {
			low := ratios[n/2-1]
			median = low + (median-low)/2
		}
		next[i] = min(cfg.MaxMultiplier, max(cfg.MinMultiplier, median))
	}
	c.current.Store(next)
}

func (c *ETACalibrator) lookup(t time.Time) (float64, bool) {
	snapshot := c.current.Load()
	if snapshot != nil {
		m := snapshot[bucket(t, c.config.defaults().Location)]
		if m > 0 {
			return m, true
		}
	}
	return 1, false
}

// Multiplier returns 1 for buckets below the sample threshold.
func (c *ETACalibrator) Multiplier(t time.Time) float64 {
	m, _ := c.lookup(t)
	return m
}

// Apply adjusts a copy once, leaving estimates and sparse buckets untouched.
func (c *ETACalibrator) Apply(t time.Time, res RouteResult) RouteResult {
	if res.Fallback || res.Provenance == ProvenanceHaversineFallback || res.Calibrated || res.DurationSeconds <= 0 {
		return res
	}
	if m, ok := c.lookup(t); ok && finite(res.DurationSeconds*m) {
		res.DurationSeconds *= m
		res.Multiplier = m
		res.Calibrated = true
	}
	return res
}
