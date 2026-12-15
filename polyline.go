package routing

import (
	"errors"
	"math"
	"strings"
)

// ErrInvalidPolyline indicates invalid coordinates, precision, or encoding.
var ErrInvalidPolyline = errors.New("routing: invalid polyline")

// EncodePolyline encodes WGS84 points with 5 or 6 decimal places.
func EncodePolyline(points []Point, precision int) (string, error) {
	if precision != 5 && precision != 6 {
		return "", ErrInvalidPolyline
	}
	scale := math.Pow10(precision)
	var b strings.Builder
	write := func(delta int32) {
		n := uint32(delta<<1) ^ uint32(delta>>31)
		for n >= 32 {
			b.WriteByte(byte(n&31) + 95)
			n >>= 5
		}
		b.WriteByte(byte(n) + 63)
	}
	var lat, lon int32
	for _, p := range points {
		if !p.valid() {
			return "", ErrInvalidPolyline
		}
		y, x := int32(math.Round(p.Lat*scale)), int32(math.Round(p.Lon*scale))
		write(y - lat)
		write(x - lon)
		lat, lon = y, x
	}
	return b.String(), nil
}

// DecodePolyline rejects truncated, overlong and out-of-range coordinates.
func DecodePolyline(encoded string, precision int) ([]Point, error) {
	if precision != 5 && precision != 6 {
		return nil, ErrInvalidPolyline
	}
	scale := math.Pow10(precision)
	read := func() (int32, bool) {
		var n uint32
		// The maximum legal delta spans 360 degrees, or 30 zigzag bits.
		for shift := 0; shift < 30 && len(encoded) > 0; shift += 5 {
			v := encoded[0] - 63
			encoded = encoded[1:]
			if v > 63 {
				return 0, false
			}
			n |= uint32(v&31) << shift
			if v < 32 {
				return int32(n>>1) ^ -int32(n&1), shift == 0 || v != 0
			}
		}
		return 0, false
	}
	var points []Point
	var lat, lon int32
	for len(encoded) > 0 {
		dy, ok := read()
		if !ok {
			return nil, ErrInvalidPolyline
		}
		dx, ok := read()
		if !ok {
			return nil, ErrInvalidPolyline
		}
		lat += dy
		lon += dx
		p := Point{float64(lat) / scale, float64(lon) / scale}
		if !p.valid() {
			return nil, ErrInvalidPolyline
		}
		points = append(points, p)
	}
	return points, nil
}
