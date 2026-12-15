package routing

import "context"

// ValhallaConfig selects the default costing (auto if empty).
type ValhallaConfig struct {
	HTTPConfig
	Costing string
}

// Valhalla is a reusable client for a self-hosted Valhalla instance.
type Valhalla struct {
	http    engineHTTP
	costing string
}

// String implements fmt.Stringer with a fixed, redacted value so that %v and
// %s never print the base URL or HTTP client, which may embed credentials.
func (Valhalla) String() string { return "Valhalla" }

// GoString implements fmt.GoStringer with a fixed, redacted value so that %#v
// never prints the base URL or HTTP client, which may embed credentials.
func (Valhalla) GoString() string { return "Valhalla" }

// NewValhalla accepts an HTTP(S) base URL, optionally including a path prefix.
func NewValhalla(base string, c ValhallaConfig) (*Valhalla, error) {
	h, err := newHTTP(base, c.HTTPConfig)
	if err != nil {
		return nil, err
	}
	costing := valhallaCosting(c.Costing)
	if costing == "" {
		return nil, ErrInvalidConfig
	}
	return &Valhalla{h, costing}, nil
}

func valhallaCosting(profile string) string {
	switch profile {
	case "", "driving", "car", "auto":
		return "auto"
	case "taxi":
		return "taxi"
	case "cycling", "bike", "bicycle":
		return "bicycle"
	case "walking", "foot", "pedestrian":
		return "pedestrian"
	}
	return ""
}

func (v *Valhalla) profile(profile string) string {
	if profile == "" {
		return v.costing
	}
	return valhallaCosting(profile)
}

// Health checks that verbose status includes a positive tileset timestamp.
func (v *Valhalla) Health(ctx context.Context) error {
	var status struct {
		engineStatus
		Modified int64 `json:"tileset_last_modified"`
	}
	if err := v.http.do(ctx, "/status?verbose=true", nil, &status); err != nil {
		return err
	}
	if status.Modified <= 0 {
		return ErrUnhealthy
	}
	return nil
}

type location struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

func locations(points []Point) []location {
	result := make([]location, len(points))
	for i, p := range points {
		result[i] = location(p)
	}
	return result
}

type departure struct {
	Type  int    `json:"type"`
	Value string `json:"value"`
}

type valhallaRequest struct {
	Costing     string     `json:"costing"`
	Units       string     `json:"units"`
	Locations   []location `json:"locations,omitempty"`
	ShapeFormat string     `json:"shape_format,omitempty"`
	Departure   *departure `json:"date_time,omitempty"`
	Sources     []location `json:"sources,omitempty"`
	Targets     []location `json:"targets,omitempty"`
	Verbose     bool       `json:"verbose,omitempty"`
}

type valhallaLeg struct {
	Shape string `json:"shape"`
}

// Route requests a polyline6 path. DepartureTime is interpreted in the
// origin's local wall clock, at minute precision, as required by Valhalla.
func (v *Valhalla) Route(ctx context.Context, r RouteRequest) (RouteResult, error) {
	costing := v.profile(r.Profile)
	if !r.valid() || costing == "" {
		return RouteResult{}, ErrInvalidRequest
	}
	payload := valhallaRequest{
		Costing: costing, Units: "kilometers", Locations: locations(r.points()), ShapeFormat: "polyline6",
	}
	if r.DepartureTime != nil {
		payload.Departure = &departure{Type: 1, Value: r.DepartureTime.Format("2006-01-02T15:04")}
	}
	var response struct {
		engineStatus
		Trip struct {
			Summary struct{ Length, Time *float64 }
			Legs    []valhallaLeg
			Status  int
			Units   string
		}
	}
	if err := v.http.do(ctx, "/route", payload, &response); err != nil {
		return RouteResult{}, err
	}
	trip := response.Trip
	s := trip.Summary
	if s.Length == nil || s.Time == nil || trip.Status != 0 || (trip.Units != "" && trip.Units != "kilometers") {
		return RouteResult{}, ErrInvalidResponse
	}
	geometry, err := joinLegs(trip.Legs)
	if err != nil {
		return RouteResult{}, err
	}
	return roadResult("valhalla", *s.Length*1000, *s.Time, geometry)
}

// Each leg starts with absolute coordinates, so strings cannot be concatenated.
func joinLegs(legs []valhallaLeg) (string, error) {
	if len(legs) == 1 {
		return legs[0].Shape, nil
	}
	var path []Point
	for _, leg := range legs {
		if leg.Shape == "" {
			return "", nil
		}
		points, err := DecodePolyline(leg.Shape, 6)
		if err != nil {
			return "", ErrInvalidResponse
		}
		if len(path) > 0 && path[len(path)-1] == points[0] {
			points = points[1:]
		}
		path = append(path, points...)
	}
	return EncodePolyline(path, 6)
}

// Matrix normalizes Valhalla's kilometer distances to meters.
func (v *Valhalla) Matrix(ctx context.Context, r MatrixRequest) (MatrixResult, error) {
	costing := v.profile(r.Profile)
	if !r.valid() || costing == "" {
		return MatrixResult{}, ErrInvalidRequest
	}
	payload := valhallaRequest{
		Costing: costing, Units: "kilometers", Sources: locations(r.Sources), Targets: locations(r.Targets), Verbose: true,
	}
	var response struct {
		engineStatus
		Rows  [][]struct{ Distance, Time *float64 } `json:"sources_to_targets"`
		Units string
	}
	if err := v.http.do(ctx, "/sources_to_targets", payload, &response); err != nil {
		return MatrixResult{}, err
	}
	if len(response.Rows) != len(r.Sources) || (response.Units != "" && response.Units != "kilometers") {
		return MatrixResult{}, ErrInvalidResponse
	}
	cells := make([][]MatrixCell, len(response.Rows))
	for i, row := range response.Rows {
		if len(row) != len(r.Targets) {
			return MatrixResult{}, ErrInvalidResponse
		}
		cells[i] = make([]MatrixCell, len(row))
		for j, pair := range row {
			c, err := cell(pair.Distance, pair.Time, 1000)
			if err != nil {
				return MatrixResult{}, err
			}
			cells[i][j] = c
		}
	}
	return MatrixResult{Cells: cells, Engine: "valhalla"}, nil
}
