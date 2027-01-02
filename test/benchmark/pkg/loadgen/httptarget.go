// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package loadgen

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"time"
)

// HTTPTargetConfig describes an HTTP request to issue repeatedly under load.
type HTTPTargetConfig struct {
	URL     string
	Method  string      // default GET
	Body    []byte      // optional request body
	Headers http.Header // optional static headers

	KeepAlive   bool          // false -> a fresh connection per request
	Concurrency int           // sizes the idle-connection pool
	Timeout     time.Duration // per-request timeout; 0 -> no client timeout

	// WrapTransport, if set, wraps the tuned base transport before it is used.
	// It is the injection point for HMAC signing of the router internal
	// listener; loadgen itself stays free of Fission auth code.
	WrapTransport func(http.RoundTripper) http.RoundTripper

	// ObserveHeader names a response header whose value is captured per
	// request and handed to Observe. Loadgen stays protocol-generic: the
	// caller decides what the header means (Fission's upgrade scoring reads
	// the RFC-0015 X-Fission-Component attribution header through this).
	ObserveHeader string
	// Observe, if set, is called once per issued request from the request
	// goroutine. It must be safe for concurrent use.
	Observe func(Observation)
}

// Observation is one issued request's outcome, as seen by the client.
type Observation struct {
	// Status is the HTTP status code, or 0 when the request produced no
	// response at all (dial error, connection reset, client timeout) — the
	// transport-level failures a status-only view cannot distinguish from
	// the load driver's own saturation accounting.
	Status int
	// HeaderVal is the response's ObserveHeader value ("" when absent or if
	// no response headers arrived).
	HeaderVal string
	// Err is nil exactly when the request completed with a 2xx status.
	Err error
	// Latency is the client-side request duration, including any transport
	// error path — a 30s value on a transport failure is a client timeout,
	// which reads very differently from a fast connection refusal.
	Latency time.Duration
}

// HTTPStatusError preserves the response code for workload-specific accounting.
type HTTPStatusError int

func (e HTTPStatusError) Error() string { return fmt.Sprintf("unexpected status %d", int(e)) }

// HTTPTarget is a reusable, tuned HTTP client bound to one request shape. Its
// Do method satisfies Doer.
type HTTPTarget struct {
	cfg    HTTPTargetConfig
	client *http.Client
}

// NewHTTPTarget builds an HTTPTarget with a transport sized to the expected
// concurrency.
func NewHTTPTarget(cfg HTTPTargetConfig) *HTTPTarget {
	if cfg.Method == "" {
		cfg.Method = http.MethodGet
	}
	pool := max(cfg.Concurrency*2, 2)
	tr := &http.Transport{
		MaxIdleConns:        pool,
		MaxIdleConnsPerHost: pool,
		DisableKeepAlives:   !cfg.KeepAlive,
		IdleConnTimeout:     90 * time.Second,
	}
	var rt http.RoundTripper = tr
	if cfg.WrapTransport != nil {
		rt = cfg.WrapTransport(tr)
	}
	return &HTTPTarget{
		cfg:    cfg,
		client: &http.Client{Transport: rt, Timeout: cfg.Timeout, CheckRedirect: StopRedirect},
	}
}

// StopRedirect keeps a benchmark request on its original route.
func StopRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Do issues one request and returns the number of response bytes read. A
// non-2xx status is reported as an error so it counts against the error rate.
func (t *HTTPTarget) Do(ctx context.Context) (int64, error) {
	var body io.Reader
	if len(t.cfg.Body) > 0 {
		body = bytes.NewReader(t.cfg.Body)
	}
	req, err := http.NewRequestWithContext(ctx, t.cfg.Method, t.cfg.URL, body)
	if err != nil {
		return 0, err
	}
	if t.cfg.Headers != nil {
		req.Header = maps.Clone(t.cfg.Headers)
	}
	start := time.Now()
	resp, err := t.client.Do(req)
	if err != nil {
		if t.cfg.Observe != nil {
			t.cfg.Observe(Observation{Err: err, Latency: time.Since(start)})
		}
		return 0, err
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	// Preserve explicit failure codes for workload accounting, including 429.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err = HTTPStatusError(resp.StatusCode)
	}
	if t.cfg.Observe != nil {
		t.cfg.Observe(Observation{
			Status:    resp.StatusCode,
			HeaderVal: resp.Header.Get(t.cfg.ObserveHeader),
			Err:       err,
			Latency:   time.Since(start),
		})
	}
	return n, err
}
