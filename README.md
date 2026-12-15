# go-routing-resilience

[![CI](https://github.com/Appforge-Solution/go-routing-resilience/actions/workflows/ci.yml/badge.svg)](https://github.com/Appforge-Solution/go-routing-resilience/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/Appforge-Solution/go-routing-resilience.svg)](https://pkg.go.dev/github.com/Appforge-Solution/go-routing-resilience)
[![Go 1.25+](https://img.shields.io/badge/Go-1.25%2B-00ADD8)](go.mod)
[![License MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A route across a river can look short until the nearest bridge is several kilometers away.
When a routing engine goes down, a straight-line estimate can keep an ETA visible.
Using it to calculate a fare or assign a vehicle can be expensive.

This standard-library Go module gives self-hosted Valhalla and OSRM users an explicit
road-route check, independent cancellation for shared requests, sampled migration
comparisons and historical ETA calibration. All public distances use meters and
durations use seconds.

## Quickstart

```sh
go get github.com/Appforge-Solution/go-routing-resilience
```

The [compiled examples](example_test.go) use the package name `routing`.
For a runnable program, put the following in `main.go` and start the two local engines.

```go
package main

import (
	"context"
	"log"
	"time"

	routing "github.com/Appforge-Solution/go-routing-resilience"
)

func main() {
	valhalla, err := routing.NewValhalla("http://localhost:8002", routing.ValhallaConfig{Costing: "auto"})
	if err != nil {
		log.Fatal(err)
	}
	osrm, err := routing.NewOSRM("http://localhost:5000", routing.OSRMConfig{})
	if err != nil {
		log.Fatal(err)
	}

	chain, err := routing.NewRouterChain(routing.ChainConfig{
		Engines: []routing.Engine{
			{Name: "valhalla", Router: valhalla, Timeout: 800 * time.Millisecond},
			{Name: "osrm", Router: osrm, Timeout: 500 * time.Millisecond},
			{Name: "estimate", Router: routing.HaversineFallback{}},
		},
		CacheSize: 2048,
		CacheTTL:  20 * time.Second,
	})
	if err != nil {
		log.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req := routing.RouteRequest{
		Origin:      routing.Point{Lat: 47.4979, Lon: 19.0402},
		Destination: routing.Point{Lat: 47.5149, Lon: 19.0775},
	}
	res, err := chain.Route(ctx, req)
	if err != nil {
		log.Print(err)
		return
	}
	if !res.IsRoadRoute() {
		log.Printf("Estimate only, %.0f seconds. Skip pricing.", res.DurationSeconds)
		return
	}
	log.Printf("%s road distance %.0f m", res.Engine, res.DistanceMeters)
}
```

**Check the error first, then require `res.IsRoadRoute()` before pricing.**
For road-only operation, leave the last engine out of the chain.

| Result | Provenance | Fallback | Road route |
| --- | --- | --- | --- |
| First road engine | `ProvenancePrimary` | false | yes |
| Later road engine | `ProvenanceSecondary` | false | yes |
| Haversine estimate | `ProvenanceHaversineFallback` | true | no |
| Zero value | unknown | false | no |

The estimate sums great-circle distances through all waypoints, applies
`CircuityFactor` (default 1.3) and assumes `SpeedKPH` (default 30). It provides
no road geometry. Custom estimators must mark their results as fallback.
The chain treats successful unmarked custom engines as road routers.

### Chain behavior under load

- Reuse the chain across requests. It attempts engines in order, with a default
  budget of 2 seconds each. Invalid requests and configuration errors stop the
  chain. Other errors, including no route, advance to the next engine.
  If every attempt fails, inspect the joined errors with `errors.Is`.
- Concurrent requests share a flight keyed by profile, ordered coordinates and
  departure timestamp including offset. Coordinates round to four decimal places
  by default (about 11 m of latitude per grid step). Set `Precision` from 1 to 9.
  Nearby points can snap to different roads, so increase precision near barriers.
- Each waiter can leave on cancellation. Shared work retains the first caller's
  context values via `context.WithoutCancel` and can finish after all waiters
  leave. Per-engine timeouts and panic recovery are enforced by the chain. Separate
  tenants and policies into different chains.
- The LRU holds up to 1,024 road results for 30 seconds by default. Errors and
  fallback estimates skip the cache. `DisableCache` keeps in-flight coalescing.
- Implement `OnRoute(routing.RouteEvent)` and pass it as `ChainConfig.Observer`
  for one event per engine attempt or cache hit. The hook runs synchronously
  outside the cache lock. Keep it fast and safe for concurrent calls.

## Valhalla health canary

Use the client from the quickstart in a readiness probe. A successful HTTP status
alone can hide an empty tileset. `Health` returns `ErrUnhealthy` when
`/status?verbose=true` omits `tileset_last_modified` or reports a nonpositive value.
Run checks independently of route requests.

```go
ctx, cancel := context.WithTimeout(context.Background(), time.Second)
defer cancel()
if err := valhalla.Health(ctx); err != nil {
	log.Printf("Valhalla is unavailable (%v)", err)
	return
}
```

## Compare OSRM with Valhalla on live traffic

This example keeps OSRM primary and samples 5% of successful calls for Valhalla.
Reuse the two clients, `ctx` and `req` from the quickstart. Replace the chain call with this example.

```go
live, err := routing.NewShadowRouter(routing.ShadowConfig{
	Primary:     osrm,
	Shadow:      valhalla,
	SampleRate:  0.05,
	MaxInFlight: 8,
	Timeout:     time.Second,
	OnDiff: func(d routing.ShadowDiff) {
		if d.ShadowErr != nil {
			log.Print(d.ShadowErr)
			return
		}
		if d.Primary.IsRoadRoute() && d.Shadow.IsRoadRoute() {
			log.Printf("Distance change %+.0f m, ETA change %+.0f s",
				d.DistanceDeltaMeters, d.DurationDeltaSeconds)
		}
	},
})
if err != nil {
	log.Fatal(err)
}

res, err := live.Route(ctx, req)
if err != nil {
	log.Print(err)
	return
}
log.Print(res.Engine) // osrm
```

A full semaphore drops the comparison immediately. A worker holds its slot through
`OnDiff`, so a slow callback cannot build an unbounded queue. Sampling defaults
to zero. The default worker limit is 8 and the shadow timeout is 2 seconds.
Only send traffic to an authorized comparison service.

Deltas are shadow minus primary. Percentages divide by the primary value and
multiply by 100. Skip zero baselines in percentage metrics, since the corresponding
field is zero by convention. Track shadow errors separately. Saturation can bias
samples away from peak periods.

## Calibrate ETAs by local hour of week

Use the original router ETA from completed trips. Keep a separate history for each
market and comparable engine/profile. The example uses 30 synthetic Monday trips
at 08:15 in Budapest and prints a corrected ETA of 750 seconds. Add `fmt` to the quickstart imports for this example.

```go
market, err := time.LoadLocation("Europe/Budapest")
if err != nil {
	log.Fatal(err)
}
cal, err := routing.NewETACalibrator(routing.CalibratorConfig{Location: market})
if err != nil {
	log.Fatal(err)
}

departure := time.Date(2026, time.March, 9, 8, 15, 0, 0, market)
var samples []routing.TripSample
for i := 1; i <= 30; i++ {
	samples = append(samples, routing.TripSample{
		DepartedAt:   departure.AddDate(0, 0, -7*i),
		EstimatedSec: 600, ActualSec: 750,
	})
}
cal.Rebuild(samples)
raw := routing.RouteResult{DurationSeconds: 600, Provenance: routing.ProvenancePrimary}
adjusted := cal.Apply(departure, raw)
fmt.Println(adjusted.DurationSeconds, adjusted.Multiplier)
// Output: 750 1.25
```

`Rebuild` replaces the entire window in one atomic publication. It drops fallback,
missing-time, nonpositive and nonfinite samples. In each of 168 local weekday/hour
buckets it takes the median actual-to-estimated ratio, then clamps the result
to [0.8, 2.5]. Fewer than 30 valid samples leave a bucket neutral. Configure
`Location` (default UTC), `MinSamples`, `MinMultiplier` and `MaxMultiplier`
to change those defaults. Repeated local hours share a bucket.

`Multiplier(t)` and `Apply(t, res)` read snapshots without locks. Apply after
routing to keep raw ETAs in the cache. Fallbacks and previously adjusted results
pass through unchanged. Persist history in your own store and rebuild on startup.

## Engine and geometry contracts

| API | Behavior |
| --- | --- |
| Valhalla `/route` | Converts kilometers to meters and joins polyline6 legs. Costing defaults to `auto`. Also supports `taxi`, `bicycle` and `pedestrian`. |
| OSRM `/route/v1` | Requests full polyline6 geometry. Defaults to `driving`. |
| Valhalla `/sources_to_targets` | Converts each reachable pair from kilometers to meters. |
| OSRM `/table/v1` | Requests distance and duration annotations in meters and seconds. |

Leave `Profile` empty to use client defaults. For shared profiles, `auto` and
`taxi` map to OSRM `driving`, `bicycle` to `cycling` and `pedestrian` to
`walking`. Match the configured OSRM dataset to the intended travel mode.
Supply `DepartureTime` in the origin's local time zone for Valhalla. It sends
wall-clock minutes. OSRM v1 ignores the field.

Call `Matrix(ctx, routing.MatrixRequest{Sources: origins, Targets: destinations})`
on either client. Check the error and `result.Cells[i][j].Reachable` before using
a pair. An unreachable pair and a zero-meter trip have distinct representations.

Use `routing.DecodePolyline(res.Geometry, 6)` and `routing.EncodePolyline(points, 6)`.
Pass 5 for polyline5 data. `routing.RouteLengthMeters(points)` sums great-circle
segments. Simplified geometry may understate the engine's road distance.

Both clients refuse redirects and default to a 5-second timeout and an 8 MiB
response limit. Configure `HTTPConfig` to change those values or provide a
transport. Use `errors.Is` with `ErrNoRoute` (including Valhalla 170/171/442 and OSRM
NoRoute/NoSegment/NoTable), `ErrEngineRejected` (other upstream HTTP 4xx rejections,
which `RouterChain` fails over past), `ErrTransient` (transport, HTTP 408, 429 or 5xx),
`ErrInvalidResponse` or `ErrResponseTooLarge`. Caller cancellation and deadlines remain inspectable.

## Companion packages

Other open-source mobility packages from AppForge:

- [go-geo-dispatch](https://github.com/Appforge-Solution/go-geo-dispatch): Go dispatch engine with expanding-radius offer waves, per-unit leases and holding zones.
- [go-fare-engine](https://github.com/Appforge-Solution/go-fare-engine): Go fare engine for taximeters, airport transfers, meter review and VAT-inclusive settlement.
- [route-progress-ts](https://github.com/Appforge-Solution/route-progress-ts): TypeScript live route progress: traveled/remaining split, GPS-noise-proof rerouting and heading smoothing.

Need this built into a production system? See AppForge's [logistics and mobility software development](https://appforge.hu/en/software-development-logistics/).

## Development

```sh
gofmt -l .
go vet ./...
go test -race -count=1 ./...
go mod tidy -diff
```

Tests use local HTTP fixtures and require no routing services.
See [SECURITY.md](SECURITY.md) for deployment boundaries and private reporting.

## Integration skill

```sh
npx skills add Appforge-Solution/go-routing-resilience
```

Read the [integration skill](skills/go-routing-resilience/SKILL.md) or
[llms.txt](llms.txt) for a compact source index. Released under the [MIT license](LICENSE).

<sub>Maintained by [AppForge Solution Kft.](https://appforge.hu) — custom enterprise ERP, mobility platforms, and production AI engineering in Budapest & the EU.</sub>
