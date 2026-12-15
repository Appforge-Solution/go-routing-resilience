package routing

import (
	"math"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"
)

func TestCalibratorGateAndApply(t *testing.T) {
	var c ETACalibrator
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	samples := []TripSample{
		{at, 100, 900, true}, {at, 0, 100, false}, {at, 100, -1, false}, {at, 100, math.Inf(1), false},
		{at, math.NaN(), 100, false}, {at, math.SmallestNonzeroFloat64, 100, false}, {time.Time{}, 100, 500, false},
	}
	for range 29 {
		samples = append(samples, TripSample{at, 100, 150, false})
	}
	c.Rebuild(samples)
	res := RouteResult{DurationSeconds: 100, DistanceMeters: 500, Provenance: ProvenanceSecondary}
	if c.Multiplier(at) != 1 || c.Apply(at, res) != res {
		t.Fatal("sparse bucket calibrated")
	}
	c.Rebuild(append(samples, TripSample{at, 100, 10000, false}))
	calibrated := c.Apply(at, res)
	if !calibrated.Calibrated || calibrated.DurationSeconds != 150 || calibrated.Multiplier != 1.5 || calibrated.DistanceMeters != 500 || c.Apply(at, calibrated) != calibrated {
		t.Fatal(calibrated)
	}
	for _, estimate := range []RouteResult{{Fallback: true, DurationSeconds: 100}, {Provenance: ProvenanceHaversineFallback, DurationSeconds: 100}} {
		if c.Apply(at, estimate) != estimate {
			t.Fatal("adjusted fallback")
		}
	}
	if c.Multiplier(at.Add(time.Hour)) != 1 || c.Multiplier(at.AddDate(0, 0, 7)) != 1.5 {
		t.Fatal("wrong weekly bucket")
	}
	c.Rebuild(nil)
	if c.Multiplier(at) != 1 {
		t.Fatal("old data survived replacement")
	}
}

func TestCalibratorLocalTime(t *testing.T) {
	loc := must(time.LoadLocation("Europe/Budapest"))
	c := must(NewETACalibrator(CalibratorConfig{Location: loc, MinSamples: 2}))
	// Both instants fall in the repeated local 02:00 hour.
	at := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)
	c.Rebuild([]TripSample{{at, 10, 12, false}, {at.Add(time.Hour), 10, 18, false}})
	if got := c.Multiplier(at.Add(time.Hour)); got != 1.5 {
		t.Fatal(got)
	}
	if c.Multiplier(at.Add(2*time.Hour)) != 1 {
		t.Fatal("leaked into next hour")
	}
	if bucket(at, loc) != 2 {
		t.Fatal("expected Sunday 02:00")
	}
}

func TestCalibratorClampsAndConcurrency(t *testing.T) {
	at := time.Now()
	for _, cfg := range []CalibratorConfig{{MinSamples: -1}, {MinMultiplier: 3}, {MaxMultiplier: math.NaN()}} {
		if _, err := NewETACalibrator(cfg); err == nil {
			t.Fatal("invalid configuration")
		}
	}
	c := must(NewETACalibrator(CalibratorConfig{MinSamples: 1, MinMultiplier: 0.9, MaxMultiplier: 2}))
	rebuild := func(actual float64) { c.Rebuild([]TripSample{{at, 100, actual, false}}) }
	rebuild(1)
	if c.Multiplier(at) != 0.9 {
		t.Fatal("minimum clamp")
	}
	rebuild(999)
	if c.Multiplier(at) != 2 {
		t.Fatal("maximum clamp")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 500 {
				if m := c.Multiplier(at); m != 0.9 && m != 2 {
					t.Errorf("partial snapshot: %v", m)
					return
				}
			}
		}()
	}
	for range 100 {
		rebuild(1)
		rebuild(999)
	}
	wg.Wait()
}
