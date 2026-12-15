// Package routing provides resilient road routing, live comparisons and local ETA calibration.
package routing

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"
)

// Point is a WGS84 position in degrees.
type Point struct{ Lat, Lon float64 }

// RouteRequest visits Waypoints in order. An empty Profile selects each engine's default.
type RouteRequest struct {
	Origin, Destination Point
	Waypoints           []Point
	Profile             string
	DepartureTime       *time.Time
}

// Provenance identifies the source of a result. The zero value is unknown.
type Provenance uint8

const (
	// ProvenancePrimary marks a road route from the first engine in a RouterChain.
	ProvenancePrimary Provenance = iota + 1
	// ProvenanceSecondary marks a road route from a later engine after the primary failed.
	ProvenanceSecondary
	// ProvenanceHaversineFallback marks a straight-line estimate produced because no
	// engine answered. It is not a road route: never use it to price a fare or assign a vehicle.
	ProvenanceHaversineFallback
)

// RouteResult carries SI units and, when available, polyline6 geometry.
// Multiplier is 1 on uncalibrated results from the built-in engines.
type RouteResult struct {
	DistanceMeters, DurationSeconds float64
	Geometry, Engine                string
	Provenance                      Provenance
	Fallback, Calibrated            bool
	Multiplier                      float64
}

// IsRoadRoute requires explicit road provenance. Unknown results fail closed.
func (r RouteResult) IsRoadRoute() bool {
	return !r.Fallback && (r.Provenance == ProvenancePrimary || r.Provenance == ProvenanceSecondary)
}

// Router implementations must be safe for concurrent calls and honor cancellation.
// Treat requests as immutable.
type Router interface {
	Route(context.Context, RouteRequest) (RouteResult, error)
}

// MatrixRequest computes every source-to-target pair.
type MatrixRequest struct {
	Sources, Targets []Point
	Profile          string
}

// MatrixCell distinguishes unreachable pairs from zero-length routes.
type MatrixCell struct {
	DistanceMeters, DurationSeconds float64
	Reachable                       bool
}

// MatrixResult.Cells is indexed by source, then target.
type MatrixResult struct {
	Cells  [][]MatrixCell
	Engine string
}

// MatrixRouter calculates road distances and durations in one request.
type MatrixRouter interface {
	Matrix(context.Context, MatrixRequest) (MatrixResult, error)
}

// Routing errors can be checked with errors.Is.
var (
	ErrInvalidRequest   = errors.New("routing: invalid request")
	ErrInvalidConfig    = errors.New("routing: invalid configuration")
	ErrEngineRejected   = errors.New("routing: engine rejected request")
	ErrNoRoute          = errors.New("routing: no route")
	ErrTransient        = errors.New("routing: temporary engine failure")
	ErrInvalidResponse  = errors.New("routing: malformed engine response")
	ErrResponseTooLarge = errors.New("routing: response too large")
	ErrUnhealthy        = errors.New("routing: tiles unavailable")
)

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func validMetrics(distance, duration float64) bool {
	return finite(distance) && distance >= 0 && finite(duration) && duration >= 0
}

func (p Point) valid() bool { return math.Abs(p.Lat) <= 90 && math.Abs(p.Lon) <= 180 }

func validPoints(points []Point) bool {
	for _, p := range points {
		if !p.valid() {
			return false
		}
	}
	return true
}

func (r RouteRequest) valid() bool {
	return r.Origin.valid() && r.Destination.valid() && validPoints(r.Waypoints)
}

func (r RouteRequest) points() []Point {
	points := make([]Point, 1, len(r.Waypoints)+2)
	points[0] = r.Origin
	return append(append(points, r.Waypoints...), r.Destination)
}

func (r RouteRequest) clone() RouteRequest {
	r.Waypoints = slices.Clone(r.Waypoints)
	if r.DepartureTime != nil {
		t := *r.DepartureTime
		r.DepartureTime = &t
	}
	return r
}

func (r MatrixRequest) valid() bool {
	return len(r.Sources) > 0 && len(r.Targets) > 0 && validPoints(r.Sources) && validPoints(r.Targets)
}

func roadResult(engine string, distance, duration float64, geometry string) (RouteResult, error) {
	if !validMetrics(distance, duration) {
		return RouteResult{}, ErrInvalidResponse
	}
	return RouteResult{
		DistanceMeters: distance, DurationSeconds: duration, Geometry: geometry,
		Engine: engine, Provenance: ProvenancePrimary, Multiplier: 1,
	}, nil
}

func cell(distance, duration *float64, scale float64) (MatrixCell, error) {
	if distance == nil && duration == nil {
		return MatrixCell{}, nil
	}
	if distance == nil || duration == nil || !validMetrics(*distance*scale, *duration) {
		return MatrixCell{}, ErrInvalidResponse
	}
	return MatrixCell{DistanceMeters: *distance * scale, DurationSeconds: *duration, Reachable: true}, nil
}
