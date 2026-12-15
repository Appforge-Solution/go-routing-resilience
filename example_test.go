package routing_test

import (
	"context"
	"fmt"
	"log"
	"time"

	routing "github.com/Appforge-Solution/go-routing-resilience"
)

func ExampleRouterChain() {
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

func ExampleValhalla_Health() {
	valhalla, err := routing.NewValhalla("http://localhost:8002", routing.ValhallaConfig{})
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := valhalla.Health(ctx); err != nil {
		log.Printf("Valhalla is unavailable (%v)", err)
		return
	}
}

func ExampleShadowRouter() {
	osrm, err := routing.NewOSRM("http://localhost:5000", routing.OSRMConfig{})
	if err != nil {
		log.Fatal(err)
	}
	valhalla, err := routing.NewValhalla("http://localhost:8002", routing.ValhallaConfig{})
	if err != nil {
		log.Fatal(err)
	}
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
	req := routing.RouteRequest{
		Origin:      routing.Point{Lat: 47.4979, Lon: 19.0402},
		Destination: routing.Point{Lat: 47.5149, Lon: 19.0775},
	}
	res, err := live.Route(context.Background(), req)
	if err != nil {
		log.Print(err)
		return
	}
	log.Print(res.Engine) // osrm
}

func ExampleETACalibrator() {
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
}
