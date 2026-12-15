package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTPConfig controls a client. Zero values select a 5s timeout, an 8 MiB
// response limit and http.DefaultTransport. Supply authentication via Transport.
type HTTPConfig struct {
	Timeout          time.Duration
	MaxResponseBytes int64
	Transport        http.RoundTripper `json:"-"`
}

// String implements fmt.Stringer with a fixed, redacted value so that %v and
// %s never print transport internals, which may contain credentials.
func (HTTPConfig) String() string { return "HTTPConfig" }

// GoString implements fmt.GoStringer with a fixed, redacted value so that %#v
// never prints transport internals, which may contain credentials.
func (HTTPConfig) GoString() string { return "HTTPConfig" }

type engineHTTP struct {
	base   string
	client *http.Client
	limit  int64
}

func newHTTP(base string, c HTTPConfig) (engineHTTP, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		c.Timeout < 0 || c.MaxResponseBytes < 0 || c.MaxResponseBytes == math.MaxInt64 {
		return engineHTTP{}, ErrInvalidConfig
	}
	if c.Timeout == 0 {
		c.Timeout = 5 * time.Second
	}
	if c.MaxResponseBytes == 0 {
		c.MaxResponseBytes = 8 << 20
	}
	client := &http.Client{
		Timeout:       c.Timeout,
		Transport:     c.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return engineHTTP{strings.TrimRight(base, "/"), client, c.MaxResponseBytes}, nil
}

// Strip URLs (including coordinates) and untrusted engine error text.
func transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrTransient, context.DeadlineExceeded)
	}
	return ErrTransient
}

// Embed these fields in each wire response to classify engine errors without
// parsing large geometries and matrices twice.
type engineStatus struct {
	ErrorCode int    `json:"error_code"`
	Code      string `json:"code"`
}

func (s engineStatus) engineError() error {
	switch s.ErrorCode {
	case 170, 171, 442:
		return ErrNoRoute
	}
	switch s.Code {
	case "NoRoute", "NoTable", "NoSegment":
		return ErrNoRoute
	case "", "Ok":
		if s.ErrorCode == 0 {
			return nil
		}
	}
	return ErrEngineRejected
}

func (h engineHTTP) do(ctx context.Context, path string, payload any, out interface{ engineError() error }) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var body io.Reader
	method := http.MethodGet
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return ErrInvalidRequest
		}
		body = bytes.NewReader(data)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, body)
	if err != nil {
		return ErrInvalidRequest
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	res, err := h.client.Do(req)
	if err != nil {
		return transportError(ctx, err)
	}
	defer res.Body.Close()
	status := res.StatusCode
	if status >= 500 || status == 408 || status == 429 {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
		return fmt.Errorf("%w: HTTP %d", ErrTransient, status)
	}
	if status >= 300 && status < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
		return fmt.Errorf("%w: HTTP %d", ErrInvalidResponse, status)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, h.limit+1))
	if err != nil {
		return transportError(ctx, err)
	}
	if int64(len(data)) > h.limit {
		return ErrResponseTooLarge
	}
	if status >= 400 {
		var failure engineStatus
		if json.Unmarshal(data, &failure) == nil && failure.engineError() == ErrNoRoute {
			return ErrNoRoute
		}
		return fmt.Errorf("%w: HTTP %d", ErrEngineRejected, status)
	}
	if json.Unmarshal(data, out) != nil {
		return ErrInvalidResponse
	}
	return out.engineError()
}
