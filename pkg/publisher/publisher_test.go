// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package publisher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/utils/loggerfactory"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

func TestPublisher(t *testing.T) {
	fnName := "test-fn"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/"+fnName, r.URL.Path)
		require.Equal(t, "aaa", r.Header.Get("X-Fission-Test"))
		require.Contains(t, r.Header, "Traceparent")
	}))

	ctx := t.Context()
	logger := loggerfactory.GetLogger()
	shutdown, err := otelUtils.InitProvider(ctx, logger, fnName)
	require.NoError(t, err)
	if shutdown != nil {
		defer shutdown(ctx)
	}

	wp := MakeWebhookPublisher(logger, s.URL)
	wp.Publish(ctx, "", map[string]string{"X-Fission-Test": "aaa"}, http.MethodPost, fnName)
	time.Sleep(time.Second * 1)
}

func TestPublisherSubpath(t *testing.T) {
	subpath := "/api/v1/read"
	fnName := "test-fn-subpath"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/"+fnName+subpath, r.URL.Path)
		require.Equal(t, "aaa", r.Header.Get("X-Fission-Test"))
		require.Contains(t, r.Header, "Traceparent")
	}))

	ctx := t.Context()
	logger := loggerfactory.GetLogger()
	shutdown, err := otelUtils.InitProvider(ctx, logger, fnName)
	require.NoError(t, err)
	if shutdown != nil {
		defer shutdown(ctx)
	}

	wp := MakeWebhookPublisher(logger, s.URL)
	wp.Publish(ctx, "", map[string]string{"X-Fission-Test": "aaa"}, http.MethodGet, fnName+subpath)
	time.Sleep(time.Second * 1)
}

// countingSink is a logr.LogSink that counts error-level log calls; all
// other LogSink behavior is no-op. Used to assert that retried 404s do not
// flood the error log (they log at V(1) until the final give-up).
type countingSink struct {
	mu     sync.Mutex
	errors int
}

func (s *countingSink) Init(logr.RuntimeInfo)    {}
func (s *countingSink) Enabled(int) bool         { return true }
func (s *countingSink) Info(int, string, ...any) {}
func (s *countingSink) Error(error, string, ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errors++
}
func (s *countingSink) WithValues(...any) logr.LogSink { return s }
func (s *countingSink) WithName(string) logr.LogSink   { return s }

func (s *countingSink) errorCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errors
}

// TestWebhookPublisherRetriesNotFound verifies that a 404 from the router
// (route not yet reconciled into the mux for a freshly created trigger) is
// treated as transient and retried, instead of dropping the event — and
// that the retried attempts log quietly (V(1)) rather than flooding the
// error log with one error per attempt.
func TestWebhookPublisherRetriesNotFound(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hits++
		if hits < 3 {
			http.NotFound(w, r) // route not reconciled yet
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sink := &countingSink{}
	p := MakeWebhookPublisher(logr.New(sink), srv.URL)
	p.Publish(t.Context(), "", map[string]string{}, http.MethodPost, "test-fn")

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return hits >= 3
	}, 15*time.Second, 100*time.Millisecond, "publisher should retry past transient 404s")

	require.Zero(t, sink.errorCount(),
		"retried 404s that eventually succeed must not produce error-level logs")
}

// TestWebhookPublisherDoesNotRetryOtherClientErrors verifies that a 4xx
// other than 404 stays terminal (no retry), matching the pre-existing
// behaviour for bad-request responses.
func TestWebhookPublisherDoesNotRetryOtherClientErrors(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hits++
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	logger := loggerfactory.GetLogger()
	p := MakeWebhookPublisher(logger, srv.URL)
	p.Publish(t.Context(), "", map[string]string{}, http.MethodPost, "test-fn")

	require.Never(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return hits > 1
	}, 3*time.Second, 100*time.Millisecond, "publisher should not retry non-404 client errors")
}

// TestWebhookPublisherTransportFailureRetriesQuietly verifies that a
// transport-level failure (nothing listening → connection refused) is retried
// like a transient 404 — quietly at V(1) per attempt — and surfaces exactly
// one error on the final give-up, rather than one error per attempt.
func TestWebhookPublisherTransportFailureRetriesQuietly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing is listening now: POSTs fail at the transport level

	sink := &countingSink{}
	p := MakeWebhookPublisher(logr.New(sink), url)
	// Keep the give-up fast: 3 attempts, ~10ms+20ms of backoff.
	p.maxRetries = 3
	p.retryDelay = 10 * time.Millisecond
	p.Publish(t.Context(), "", map[string]string{}, http.MethodPost, "test-fn")

	require.Eventually(t, func() bool {
		return sink.errorCount() == 1
	}, 5*time.Second, 10*time.Millisecond,
		"a transport failure should surface exactly one error on the final give-up")
	require.Never(t, func() bool {
		return sink.errorCount() > 1
	}, 300*time.Millisecond, 30*time.Millisecond,
		"transport retries must log quietly (V(1)), not one error per attempt")
}

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// synctest also checks that no worker remains after the final drain.
func TestPublisherIdleExit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := MakeWebhookPublisher(logr.Discard(), "http://router")
		var paths []string
		p.httpClient = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
			paths = append(paths, r.URL.Path)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})}
		for i := range 3 {
			p.Publish(t.Context(), "", nil, http.MethodPost, fmt.Sprint(i))
			synctest.Wait()
		}
		assert.Equal(t, []string{"/0", "/1", "/2"}, paths)
	})
}

func TestPublisherFullQueueCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := MakeWebhookPublisher(logr.Discard(), "http://router")
		release := make(chan struct{})
		var paths []string
		p.httpClient = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
			paths = append(paths, r.URL.Path)
			<-release
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var want []string
		for i := range cap(p.requestChannel) + 1 {
			p.Publish(t.Context(), "", nil, http.MethodPost, fmt.Sprint(i))
			want = append(want, fmt.Sprint("/", i))
		}
		done := make(chan struct{})
		go func() { p.Publish(ctx, "", nil, http.MethodPost, "cancelled"); close(done) }()
		synctest.Wait()
		assert.Len(t, paths, 1)
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("a canceled sender is stuck behind a full queue")
		}
		close(release)
		synctest.Wait()
		assert.Equal(t, want, paths)
	})
}

func TestPublisherRetryAfterIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := MakeWebhookPublisher(logr.Discard(), "http://router")
		var values []string
		p.httpClient = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
			values = append(values, r.Header.Get("X-Event"))
			status := http.StatusOK
			if len(values) == 1 {
				status = http.StatusNotFound
			}
			return &http.Response{StatusCode: status, Body: http.NoBody}, nil
		})}
		headers := map[string]string{"X-Event": "first"}
		p.Publish(t.Context(), "", headers, http.MethodPost, "target")
		synctest.Wait()
		assert.Zero(t, p.pending.Load())
		headers["X-Event"] = "next"
		time.Sleep(2 * p.retryDelay)
		synctest.Wait()
		assert.Equal(t, []string{"first", "first"}, values)
		assert.Zero(t, p.pending.Load())
	})
}

func TestPublisherConcurrentDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := MakeWebhookPublisher(logr.Discard(), "http://router")
		// Only the serialized worker may append. The race detector also
		// checks that two workers cannot enter this transport together.
		var received, want []string
		p.httpClient = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
			received = append(received, r.URL.Path)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})}
		var senders sync.WaitGroup
		for i := range 128 {
			want = append(want, fmt.Sprint("/", i))
			senders.Go(func() { p.Publish(t.Context(), "", nil, http.MethodPost, fmt.Sprint(i)) })
		}
		senders.Wait()
		synctest.Wait()
		assert.ElementsMatch(t, want, received)
		assert.Zero(t, p.pending.Load())
	})
}
