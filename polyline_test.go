package routing

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
)

func TestPolyline(t *testing.T) {
	points := []Point{{38.5, -120.2}, {40.7, -120.95}, {43.252, -126.453}}
	const encoded = "_p~iF~ps|U_ulLnnqC_mqNvxq`@"
	if got := must(EncodePolyline(points, 5)); got != encoded {
		t.Fatalf("%q", got)
	}
	if !slices.Equal(must(DecodePolyline(encoded, 5)), points) {
		t.Fatal("wrong coordinates")
	}
	points = append(points, Point{-90, -180}, Point{90, 180}, Point{-0.000001, 0.000001})
	if !slices.Equal(must(DecodePolyline(must(EncodePolyline(points, 6)), 6)), points) {
		t.Fatal("precision lost")
	}
	for _, bad := range []string{"?", "??_", "______?", "_??", "!", "\xff", "~~~~~^?"} {
		if _, err := DecodePolyline(bad, 6); !errors.Is(err, ErrInvalidPolyline) {
			t.Fatalf("accepted %q", bad)
		}
	}
	if _, err := EncodePolyline([]Point{{math.NaN(), 0}}, 6); err == nil {
		t.Fatal("accepted NaN")
	}
	if _, err := EncodePolyline(nil, 7); err == nil {
		t.Fatal("invalid precision")
	}
	if _, err := DecodePolyline("", 4); err == nil {
		t.Fatal("invalid precision")
	}
}

func FuzzDecodePolyline(f *testing.F) {
	for _, s := range []string{"", "??", "_p~iF~ps|U", "~", "????", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, precision := range []int{5, 6} {
			path, err := DecodePolyline(s, precision)
			if err == nil && must(EncodePolyline(path, precision)) != s {
				t.Fatal("non-canonical decoding")
			}
		}
	})
}

func TestHaversine(t *testing.T) {
	r := RouteRequest{Waypoints: []Point{{0, 1}}}
	res := must((HaversineFallback{}).Route(t.Context(), r))
	if math.Abs(res.DistanceMeters-2*111195.08*1.3) > 0.1 || math.Abs(res.DurationSeconds-res.DistanceMeters*3.6/30) > 1e-8 || res.IsRoadRoute() || !res.Fallback || res.Provenance != ProvenanceHaversineFallback {
		t.Fatal(res)
	}
	custom := HaversineFallback{CircuityFactor: 1, SpeedKPH: 60}
	meters := must(custom.Route(t.Context(), RouteRequest{Origin: Point{0, 179}, Destination: Point{0, -179}})).DistanceMeters
	if math.Abs(meters-222390.16) > 0.1 {
		t.Fatal(meters)
	}
	if _, err := (HaversineFallback{SpeedKPH: -1}).Route(t.Context(), r); err != ErrInvalidConfig {
		t.Fatal(err)
	}
	if _, err := custom.Route(t.Context(), RouteRequest{Destination: Point{0, 181}}); err != ErrInvalidRequest {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := custom.Route(ctx, r); err != context.Canceled {
		t.Fatal(err)
	}
}
