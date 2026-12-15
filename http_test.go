package routing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func serve(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL
}

var matrixReq = MatrixRequest{Sources: []Point{{1, 2}, {3, 4}}, Targets: []Point{{5, 6}, {7, 8}}}

func checkMatrix(t *testing.T, router MatrixRouter) {
	t.Helper()
	m := must(router.Matrix(t.Context(), matrixReq))
	want := [][]MatrixCell{{{0, 0, true}, {}}, {{1250, 61, true}, {500, 44, true}}}
	if len(m.Cells) != 2 || !slices.Equal(m.Cells[0], want[0]) || !slices.Equal(m.Cells[1], want[1]) {
		t.Fatalf("bad matrix: %+v", m)
	}
}

func TestValhalla(t *testing.T) {
	points := []Point{{1, 2}, {3, 4}, {5, 6}}
	first, second := must(EncodePolyline(points[:2], 6)), must(EncodePolyline(points[1:], 6))
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/engine/status" {
			if r.Method != "GET" || r.URL.Query().Get("verbose") != "true" {
				t.Error("expected verbose health check")
			}
			fmt.Fprint(w, `{"tileset_last_modified":12345}`)
			return
		}
		var p struct {
			Costing, Units              string
			Locations, Sources, Targets []Point
			ShapeFormat                 string `json:"shape_format"`
			Departure                   struct {
				Type  int
				Value string
			} `json:"date_time"`
		}
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&p) != nil || p.Units != "kilometers" {
			t.Errorf("request: %+v", p)
		}
		switch r.URL.Path {
		case "/engine/route":
			if p.Costing != "pedestrian" || !slices.Equal(p.Locations, points) || p.ShapeFormat != "polyline6" || p.Departure.Value != "2026-03-01T10:12" || p.Departure.Type != 1 {
				t.Errorf("%+v", p)
			}
			fmt.Fprintf(w, `{"trip":{"summary":{"length":1.25,"time":61},"legs":[{"shape":%q},{"shape":%q}]}}`, first, second)
		case "/engine/sources_to_targets":
			if p.Costing != "taxi" || !slices.Equal(p.Sources, matrixReq.Sources) || !slices.Equal(p.Targets, matrixReq.Targets) {
				t.Errorf("%+v", p)
			}
			fmt.Fprint(w, `{"sources_to_targets":[[{"distance":0,"time":0},{"distance":null,"time":null}],[{"distance":1.25,"time":61},{"distance":0.5,"time":44}]]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	client := must(NewValhalla(base+"/engine/", ValhallaConfig{Costing: "taxi"}))
	if err := client.Health(t.Context()); err != nil {
		t.Fatal(err)
	}
	departure := time.Date(2026, 3, 1, 10, 12, 30, 0, time.FixedZone("local", 3600))
	res := must(client.Route(t.Context(), RouteRequest{Origin: points[0], Destination: points[2], Waypoints: points[1:2], Profile: "walking", DepartureTime: &departure}))
	if res.DistanceMeters != 1250 || res.DurationSeconds != 61 || !res.IsRoadRoute() || !slices.Equal(must(DecodePolyline(res.Geometry, 6)), points) {
		t.Fatal(res)
	}
	checkMatrix(t, client)
}

func TestOSRM(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("expected GET")
		}
		switch r.URL.Path {
		case "/route/v1/cycling/2,1;4,3;6,5":
			if r.URL.Query().Get("geometries") != "polyline6" || r.URL.Query().Get("overview") != "full" {
				t.Error(r.URL)
			}
			fmt.Fprint(w, `{"code":"Ok","routes":[{"distance":1250,"duration":61,"geometry":"??"}]}`)
		case "/table/v1/driving/2,1;4,3;6,5;8,7":
			if r.URL.RawQuery != "sources=0;1&destinations=2;3&annotations=distance,duration" {
				t.Error(r.URL)
			}
			fmt.Fprint(w, `{"code":"Ok","distances":[[0,null],[1250,500]],"durations":[[0,null],[61,44]]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	client := must(NewOSRM(base, OSRMConfig{}))
	res := must(client.Route(t.Context(), RouteRequest{Origin: Point{1, 2}, Destination: Point{5, 6}, Waypoints: []Point{{3, 4}}, Profile: "bicycle"}))
	if res.DistanceMeters != 1250 || res.DurationSeconds != 61 || !res.IsRoadRoute() || res.Geometry != "??" {
		t.Fatal(res)
	}
	checkMatrix(t, client)
}

func TestEngineErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"valhalla no path 442", 400, `{"error_code":442,"error":"No path could be found for input"}`, ErrNoRoute},
		{"valhalla unconnected 170", 400, `{"error_code":170,"error":"No suitable edges near location"}`, ErrNoRoute},
		{"valhalla no edges 171", 400, `{"error_code":171,"error":"No suitable edges near location"}`, ErrNoRoute},
		{"valhalla max distance 154", 400, `{"error_code":154,"error":"Path distance exceeds the max distance limit"}`, ErrEngineRejected},
		{"no path", 200, `{"code":"NoRoute"}`, ErrNoRoute},
		{"no segment", 400, `{"code":"NoSegment"}`, ErrNoRoute},
		{"bad request", 400, `{"code":"InvalidQuery"}`, ErrEngineRejected},
		{"unavailable", 503, "offline", ErrTransient},
		{"overloaded", 429, "", ErrTransient},
		{"malformed", 200, "{", ErrInvalidResponse},
		{"missing fields", 200, `{}`, ErrInvalidResponse},
		{"negative", 200, `{"code":"Ok","routes":[{"distance":-10,"duration":2}],"trip":{"summary":{"length":-1,"time":2}}}`, ErrInvalidResponse},
		{"large", 200, strings.Repeat("x", 129), ErrResponseTooLarge},
		{"redirect", 302, "", ErrInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			base := serve(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			cfg := HTTPConfig{MaxResponseBytes: 128}
			v := must(NewValhalla(base, ValhallaConfig{HTTPConfig: cfg}))
			o := must(NewOSRM(base, OSRMConfig{HTTPConfig: cfg}))
			for _, router := range []Router{v, o} {
				if _, err := router.Route(t.Context(), RouteRequest{}); !errors.Is(err, tc.want) {
					t.Errorf("%T: got %v want %v", router, err, tc.want)
				}
			}
			if hits.Load() != 2 {
				t.Error("followed redirect")
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPPrivacyAndValidation(t *testing.T) {
	cfg := HTTPConfig{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("private transport detail") })}
	const base = "http://example.invalid/private"
	o := must(NewOSRM(base, OSRMConfig{HTTPConfig: cfg}))
	v := must(NewValhalla(base, ValhallaConfig{HTTPConfig: cfg}))
	for _, r := range []Router{v, o} {
		_, err := r.Route(t.Context(), RouteRequest{})
		if !errors.Is(err, ErrTransient) || strings.Contains(fmt.Sprintf("%+v %#v %v", r, r, err), "private") {
			t.Fatalf("unsafe error or format: %v", err)
		}
		if _, err := r.Route(t.Context(), RouteRequest{Profile: "../path"}); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := r.Route(ctx, RouteRequest{}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	for _, raw := range []string{"", "://", "ftp://example.invalid", "http://example.invalid/?option=1", "http://user@example.invalid"} {
		if _, err := NewOSRM(raw, OSRMConfig{}); !errors.Is(err, ErrInvalidConfig) {
			t.Fatal(err)
		}
	}
	if _, err := NewValhalla(base, ValhallaConfig{Costing: "invalid"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatal(err)
	}
}

func TestHealthAndMatrixValidation(t *testing.T) {
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			fmt.Fprint(w, `{"tileset_last_modified":0}`)
		case "/sources_to_targets":
			fmt.Fprint(w, `{"sources_to_targets":[[{"distance":1,"time":null}]]}`)
		default:
			fmt.Fprint(w, `{"code":"Ok","distances":[[1]],"durations":[[]]}`)
		}
	})
	v := must(NewValhalla(base, ValhallaConfig{}))
	if err := v.Health(t.Context()); !errors.Is(err, ErrUnhealthy) {
		t.Fatal(err)
	}
	for _, m := range []MatrixRouter{v, must(NewOSRM(base, OSRMConfig{}))} {
		if _, err := m.Matrix(t.Context(), MatrixRequest{}); err != ErrInvalidRequest {
			t.Fatal(err)
		}
		if _, err := m.Matrix(t.Context(), MatrixRequest{Sources: []Point{{}}, Targets: []Point{{}}}); err != ErrInvalidResponse {
			t.Fatal(err)
		}
	}
}

func TestHTTPChainRecovery(t *testing.T) {
	var healthy atomic.Bool
	var attempts atomic.Int32
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		switch r.URL.Path {
		case "/route":
			if !healthy.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"trip":{"summary":{"length":2.5,"time":180},"legs":[{"shape":"??"}]}}`)
		case "/route/v1/driving/2,1;4,3":
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"code":"NoRoute"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	v := must(NewValhalla(base, ValhallaConfig{}))
	o := must(NewOSRM(base, OSRMConfig{}))
	chain := must(NewRouterChain(ChainConfig{Engines: []Engine{
		{Name: "valhalla", Router: v}, {Name: "osrm", Router: o}, {Name: "estimate", Router: HaversineFallback{}},
	}}))
	req := RouteRequest{Origin: Point{1, 2}, Destination: Point{3, 4}}
	estimate := must(chain.Route(t.Context(), req))
	if !estimate.Fallback || estimate.IsRoadRoute() || estimate.Provenance != ProvenanceHaversineFallback {
		t.Fatal(estimate)
	}
	healthy.Store(true)
	road := must(chain.Route(t.Context(), req))
	if !road.IsRoadRoute() || road.Provenance != ProvenancePrimary || road.DistanceMeters != 2500 || road.DurationSeconds != 180 {
		t.Fatal(road)
	}
	if cached := must(chain.Route(t.Context(), req)); cached != road || attempts.Load() != 3 {
		t.Fatalf("cached %+v, upstream calls %d", cached, attempts.Load())
	}
}

func TestValhalla4xxFailsOverToOSRM(t *testing.T) {
	for _, code := range []int{442, 171, 154} {
		t.Run(fmt.Sprintf("valhalla_%d", code), func(t *testing.T) {
			base := serve(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/route":
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprintf(w, `{"error_code":%d,"error":"outside coverage"}`, code)
				case "/route/v1/driving/2,1;4,3":
					fmt.Fprint(w, `{"code":"Ok","routes":[{"distance":1400,"duration":95,"geometry":"??"}]}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			})
			v := must(NewValhalla(base, ValhallaConfig{}))
			o := must(NewOSRM(base, OSRMConfig{}))
			chain := must(NewRouterChain(ChainConfig{Engines: []Engine{
				{Name: "valhalla", Router: v}, {Name: "osrm", Router: o},
			}}))
			res := must(chain.Route(t.Context(), RouteRequest{Origin: Point{1, 2}, Destination: Point{3, 4}}))
			if res.Engine != "osrm" || res.Provenance != ProvenanceSecondary || res.DistanceMeters != 1400 {
				t.Fatalf("expected OSRM failover for Valhalla %d, got %+v", code, res)
			}
		})
	}
}

func TestHTTPClientDeadline(t *testing.T) {
	cfg := HTTPConfig{Timeout: 10 * time.Millisecond, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	client := must(NewOSRM("http://example.invalid", OSRMConfig{HTTPConfig: cfg}))
	_, err := client.Route(t.Context(), RouteRequest{})
	if !errors.Is(err, ErrTransient) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
