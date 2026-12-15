package routing

import (
	"context"
	"strconv"
	"strings"
)

// OSRMConfig selects the default profile (driving if empty).
type OSRMConfig struct {
	HTTPConfig
	Profile string
}

// OSRM is a reusable client for the OSRM v1 API.
type OSRM struct {
	http           engineHTTP
	defaultProfile string
}

// String implements fmt.Stringer with a fixed, redacted value so that %v and
// %s never print the base URL or HTTP client, which may embed credentials.
func (OSRM) String() string { return "OSRM" }

// GoString implements fmt.GoStringer with a fixed, redacted value so that %#v
// never prints the base URL or HTTP client, which may embed credentials.
func (OSRM) GoString() string { return "OSRM" }

// NewOSRM accepts an HTTP(S) base URL and a profile name.
func NewOSRM(base string, c OSRMConfig) (*OSRM, error) {
	h, err := newHTTP(base, c.HTTPConfig)
	if err != nil {
		return nil, err
	}
	if c.Profile == "" {
		c.Profile = "driving"
	}
	if !safeProfile(c.Profile) {
		return nil, ErrInvalidConfig
	}
	return &OSRM{h, c.Profile}, nil
}

func safeProfile(s string) bool {
	if s == "" {
		return false
	}
	for _, ch := range s {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

func (o *OSRM) profile(p string) string {
	switch p {
	case "":
		return o.defaultProfile
	case "auto", "taxi":
		return "driving"
	case "bicycle":
		return "cycling"
	case "pedestrian":
		return "walking"
	}
	return p
}

func coordinates(points []Point) string {
	var b strings.Builder
	for i, p := range points {
		if i > 0 {
			b.WriteByte(';')
		}
		b.WriteString(strconv.FormatFloat(p.Lon, 'f', -1, 64))
		b.WriteByte(',')
		b.WriteString(strconv.FormatFloat(p.Lat, 'f', -1, 64))
	}
	return b.String()
}

// Route returns the first OSRM path in meters and seconds. OSRM v1 does
// not use DepartureTime.
func (o *OSRM) Route(ctx context.Context, r RouteRequest) (RouteResult, error) {
	profile := o.profile(r.Profile)
	if !r.valid() || !safeProfile(profile) {
		return RouteResult{}, ErrInvalidRequest
	}
	path := "/route/v1/" + profile + "/" + coordinates(r.points()) + "?overview=full&geometries=polyline6"
	var response struct {
		engineStatus
		Routes []struct {
			Distance, Duration *float64
			Geometry           string
		}
	}
	if err := o.http.do(ctx, path, nil, &response); err != nil {
		return RouteResult{}, err
	}
	if response.Code != "Ok" || len(response.Routes) == 0 {
		return RouteResult{}, ErrInvalidResponse
	}
	route := response.Routes[0]
	if route.Distance == nil || route.Duration == nil {
		return RouteResult{}, ErrInvalidResponse
	}
	return roadResult("osrm", *route.Distance, *route.Duration, route.Geometry)
}

func indices(start, count int) string {
	parts := make([]string, count)
	for i := range parts {
		parts[i] = strconv.Itoa(start + i)
	}
	return strings.Join(parts, ";")
}

// Matrix requests both distance and duration annotations, in meters and seconds.
func (o *OSRM) Matrix(ctx context.Context, r MatrixRequest) (MatrixResult, error) {
	profile := o.profile(r.Profile)
	if !r.valid() || !safeProfile(profile) {
		return MatrixResult{}, ErrInvalidRequest
	}
	n, m := len(r.Sources), len(r.Targets)
	path := "/table/v1/" + profile + "/" + coordinates(r.Sources) + ";" + coordinates(r.Targets) +
		"?sources=" + indices(0, n) + "&destinations=" + indices(n, m) + "&annotations=distance,duration"
	var response struct {
		engineStatus
		Distances, Durations [][]*float64
	}
	if err := o.http.do(ctx, path, nil, &response); err != nil {
		return MatrixResult{}, err
	}
	if response.Code != "Ok" || len(response.Distances) != n || len(response.Durations) != n {
		return MatrixResult{}, ErrInvalidResponse
	}
	cells := make([][]MatrixCell, n)
	for i, row := range response.Distances {
		if len(row) != m || len(response.Durations[i]) != m {
			return MatrixResult{}, ErrInvalidResponse
		}
		cells[i] = make([]MatrixCell, m)
		for j, d := range row {
			c, err := cell(d, response.Durations[i][j], 1)
			if err != nil {
				return MatrixResult{}, err
			}
			cells[i][j] = c
		}
	}
	return MatrixResult{Cells: cells, Engine: "osrm"}, nil
}
