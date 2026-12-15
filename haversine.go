package routing

import (
	"context"
	"math"
)

// HaversineFallback estimates each leg without road data. Zero fields use
// a 1.3 circuity factor and 30 km/h. It never produces road provenance.
type HaversineFallback struct {
	CircuityFactor float64
	SpeedKPH       float64
}

// Route estimates travel through all requested waypoints.
func (h HaversineFallback) Route(ctx context.Context, r RouteRequest) (RouteResult, error) {
	if err := ctx.Err(); err != nil {
		return RouteResult{}, err
	}
	if !r.valid() {
		return RouteResult{}, ErrInvalidRequest
	}
	factor, speed := h.CircuityFactor, h.SpeedKPH
	if factor == 0 {
		factor = 1.3
	}
	if speed == 0 {
		speed = 30
	}
	if !finite(factor) || !finite(speed) || factor < 1 || speed <= 0 {
		return RouteResult{}, ErrInvalidConfig
	}
	meters := RouteLengthMeters(r.points()) * factor
	seconds := meters * 3.6 / speed
	if !validMetrics(meters, seconds) {
		return RouteResult{}, ErrInvalidConfig
	}
	return RouteResult{DistanceMeters: meters, DurationSeconds: seconds, Engine: "haversine", Fallback: true, Provenance: ProvenanceHaversineFallback, Multiplier: 1}, nil
}

// RouteLengthMeters sums great-circle distances on a mean-radius Earth.
// Pass valid WGS84 points in path order.
func RouteLengthMeters(points []Point) float64 {
	const rad = math.Pi / 180
	const radius = 6371008.8
	var total float64
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		lat, lon := math.Sin((b.Lat-a.Lat)*rad/2), math.Sin((b.Lon-a.Lon)*rad/2)
		h := lat*lat + math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*lon*lon
		total += 2 * radius * math.Asin(math.Sqrt(min(1, h)))
	}
	return total
}
