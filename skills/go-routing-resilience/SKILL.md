---
name: go-routing-resilience
description: Integrate or review Go routing with self-hosted Valhalla and OSRM, including safe fallback billing, route coalescing, shadow comparisons, matrix units and weekly ETA calibration.
---

# Integrate go-routing-resilience

Import `github.com/Appforge-Solution/go-routing-resilience` as `routing`. Use the
[quickstart](https://github.com/Appforge-Solution/go-routing-resilience/blob/main/README.md) for constructors. Keep the module standard-library only.

## Preserve routing semantics

- Check `err` before using a result. Require `res.IsRoadRoute()` for road-based
  billing or dispatch. Add `HaversineFallback{}` last only when estimates are useful.
  A custom estimator must set `Fallback` and `ProvenanceHaversineFallback`.
- Choose a separate chain per tenant and routing policy. Configure engine deadlines,
  keep context cancellation local to each waiter and pass immutable requests.
  Reuse clients and chains across calls. Context values are outside the cache key.
- Pass Valhalla departure times in the origin's local time zone. Probe
  `Valhalla.Health(ctx)` for readiness. Check `errors.Is(err, routing.ErrNoRoute)`
  separately from `routing.ErrTransient`.
- Index matrices as `Cells[source][target]` and check `Reachable`. Both clients
  return meters and seconds. Use `DecodePolyline(res.Geometry, 6)` for route shapes.

## Compare and calibrate

Sample only authorized traffic. Compare matching profiles with `NewShadowRouter`.
Handle `ShadowErr` before aggregating deltas. Exclude fallback results and zero
baselines from percentage statistics. Keep callbacks bounded and concurrency-safe.

Build one calibrator per market and comparable engine/profile. Call `Rebuild` with
the complete historical window, using the original ETA and recorded fallback flag.
Apply the snapshot after routing and caching. Keep raw and adjusted ETAs distinct.

## Verify changes

Use local HTTP fixtures and channel-controlled concurrent tests. Exercise tileless
status, kilometer conversion, cancellation of the first waiter, saturation drops
and the minimum sample gate. Run `gofmt -l .`, `go vet ./...`,
`go test -race -count=1 ./...` and `go mod tidy -diff`.
