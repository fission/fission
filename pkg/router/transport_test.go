// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/error/network"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

// scriptedResolver returns pre-scripted answers per Resolve call and records
// invalidations — the fake seam that makes the retry transport testable
// without a live executor stub (impossible before the RFC-0002 extraction).
type scriptedResolver struct {
	answers     []*url.URL // consumed per call; last answer repeats
	fromCache   bool
	calls       atomic.Int64
	invalidated atomic.Int64
	// lastStickyKey records the stickyKey RoundTrip passed into the most
	// recent Resolve call (RFC-0025 Task 5 test seam: proves the Admit-side
	// key the resolver ranks endpoints by is exactly what the caller
	// computed, e.g. what a weighted pick already consumed).
	lastStickyKey atomic.Pointer[string]
	// lastFnName records the resolved fn's Name from the most recent Resolve
	// call -- a second RFC-0025 Task 5 test seam, proving WHICH backend the
	// weighted pick actually chose (fh.function is unobservable from outside
	// handler() directly, since functionHandler.handler has a value
	// receiver).
	lastFnName atomic.Pointer[string]
}

func (s *scriptedResolver) Resolve(_ context.Context, fn *fv1.Function, stickyKey string) (ResolvedEntry, error) {
	s.lastStickyKey.Store(&stickyKey)
	if fn != nil {
		name := fn.Name
		s.lastFnName.Store(&name)
	}
	n := int(s.calls.Add(1)) - 1
	if n >= len(s.answers) {
		n = len(s.answers) - 1
	}
	return ResolvedEntry{SvcURL: s.answers[n], FromCache: s.fromCache}, nil
}

func (s *scriptedResolver) Invalidate(*fv1.Function, *url.URL, InvalidateReason) {
	s.invalidated.Add(1)
}

// nopTapper records taps/untaps and their target URLs.
type nopTapper struct {
	taps      atomic.Int64
	untaps    atomic.Int64
	lastTap   atomic.Pointer[url.URL]
	lastUntap atomic.Pointer[url.URL]
}

func (n *nopTapper) Tap(_ *fv1.Function, u *url.URL) {
	n.taps.Add(1)
	n.lastTap.Store(u)
}
func (n *nopTapper) UnTap(_ context.Context, _ *fv1.Function, u *url.URL) error {
	n.untaps.Add(1)
	n.lastUntap.Store(u)
	return nil
}

func poolmgrFnForTransport() *fv1.Function {
	fn := &fv1.Function{Name: "fn", Namespace: "default"}
	fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypePoolmgr
	return fn
}

func newTestRRT(resolver AddressResolver, tapper Tapper, maxRetries, svcAddrRetryCount int) *RetryingRoundTripper {
	return &RetryingRoundTripper{
		logger:   loggerfactory.GetLogger(),
		resolver: resolver,
		tapper:   tapper,
		fn:       poolmgrFnForTransport(),
		params: &tsRoundTripperParams{
			timeout:           50 * time.Millisecond,
			timeoutExponent:   2,
			keepAliveTime:     time.Second,
			maxRetries:        maxRetries,
			svcAddrRetryCount: svcAddrRetryCount,
		},
		funcTimeout: 5 * time.Second,
	}
}

func TestRoundTripProxiesToResolvedAddress(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer upstream.Close()
	u, err := url.Parse(upstream.URL)
	require.NoError(t, err)

	tapper := &nopTapper{}
	rrt := newTestRRT(&scriptedResolver{answers: []*url.URL{u}}, tapper, 3, 2)
	req := httptest.NewRequest("GET", "http://router.example/fission-function/fn", nil)

	resp, err := rrt.RoundTrip(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusTeapot, resp.StatusCode)

	// Classic poolmgr requests untap (async) once the round trip returns.
	assert.Eventually(t, func() bool { return tapper.untaps.Load() == 1 }, time.Second, 10*time.Millisecond)
}

// TestRoundTripRetriesDialErrorThenSucceeds: a connection-refused address is
// re-resolved on the next attempt (without cache invalidation — only timeout
// errors climb the invalidation ladder), and the second (live) address serves
// the request. Golden behavior locked by this test.
func TestRoundTripRetriesDialErrorThenSucceeds(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/item%2F42?x=a%2Fb", r.RequestURI)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	live, err := url.Parse(upstream.URL)
	require.NoError(t, err)

	// A dead-but-fast-failing address: a closed port on localhost.
	dead := mustParseURL(t, "http://127.0.0.1:1")

	resolver := &scriptedResolver{answers: []*url.URL{dead, live}, fromCache: true}
	rrt := newTestRRT(resolver, &nopTapper{}, 5, 1)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://router.example/fission-function/fn/item%2F42?x=a%2Fb", nil)

	resp, err := rrt.RoundTrip(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.GreaterOrEqual(t, resolver.calls.Load(), int64(2), "must re-resolve after the dead address")
	assert.Zero(t, resolver.invalidated.Load(), "connection refused does not invalidate (timeout-only ladder)")
}

// TestRoundTripInvalidatesCacheOnTimeouts: dial timeouts increment the retry
// counter; at svcAddrRetryCount the cached address is invalidated and the next
// attempt re-resolves.
func TestRoundTripInvalidatesCacheOnTimeouts(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	live, err := url.Parse(upstream.URL)
	require.NoError(t, err)

	// A blackholed address (TEST-NET-1, RFC 5737): dials time out rather than
	// being refused, exercising the timeout ladder.
	blackhole := mustParseURL(t, "http://192.0.2.1:80")

	resolver := &scriptedResolver{answers: []*url.URL{blackhole, live}, fromCache: true}
	rrt := newTestRRT(resolver, &nopTapper{}, 6, 1) // svcAddrRetryCount=1 → invalidate after first timeout
	req := httptest.NewRequest("GET", "http://router.example/fission-function/fn", nil)

	resp, err := rrt.RoundTrip(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.GreaterOrEqual(t, resolver.invalidated.Load(), int64(1), "cached timing-out address must be invalidated at the threshold")
	assert.GreaterOrEqual(t, resolver.calls.Load(), int64(2), "must re-resolve after invalidation")
}

// TestRoundTripExhaustsRetries: dial errors all the way exhaust maxRetries and
// surface an error.
func TestRoundTripExhaustsRetries(t *testing.T) {
	t.Parallel()
	dead := mustParseURL(t, "http://127.0.0.1:1")
	resolver := &scriptedResolver{answers: []*url.URL{dead}, fromCache: true}
	rrt := newTestRRT(resolver, &nopTapper{}, 3, 1)
	req := httptest.NewRequest("GET", "http://router.example/fission-function/fn", nil)

	resp, err := rrt.RoundTrip(req) //nolint:bodyclose // resp is nil on error
	require.Error(t, err)
	assert.Nil(t, resp)
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u
}

// releaseTrackingResolver scripts answers with per-resolution release tracking.
type releaseTrackingResolver struct {
	answers     []*url.URL
	tapURL      *url.URL // optional: entries carry it (endpoint-LB shape)
	calls       atomic.Int64
	invalidated atomic.Int64
	released    []*atomic.Int64
	mu          sync.Mutex
}

func (s *releaseTrackingResolver) Resolve(_ context.Context, _ *fv1.Function, _ string) (ResolvedEntry, error) {
	n := int(s.calls.Add(1)) - 1
	if n >= len(s.answers) {
		n = len(s.answers) - 1
	}
	counter := &atomic.Int64{}
	s.mu.Lock()
	s.released = append(s.released, counter)
	s.mu.Unlock()
	var once sync.Once
	return ResolvedEntry{
		SvcURL:    s.answers[n],
		TapURL:    s.tapURL,
		FromCache: true,
		Release:   func() { once.Do(func() { counter.Add(1) }) },
	}, nil
}

func (s *releaseTrackingResolver) Invalidate(*fv1.Function, *url.URL, InvalidateReason) {
	s.invalidated.Add(1)
}

// TestStreamingRetryReleasesAbandonedSlots guards the RFC-0002 admission-slot
// leak: a streaming request whose first admitted endpoint fails to dial must
// release that slot when it re-resolves — the handler defer only ever sees the
// LAST resolution, and a leaked slot pins the pod's in-flight counter forever.
func TestStreamingRetryReleasesAbandonedSlots(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	live, err := url.Parse(upstream.URL)
	require.NoError(t, err)
	dead := mustParseURL(t, "http://127.0.0.1:1")

	resolver := &releaseTrackingResolver{answers: []*url.URL{dead, live}}
	rrt := newTestRRT(resolver, &nopTapper{}, 5, 1)
	rrt.policy = proxyPolicy{streaming: true} // streaming holds the final slot until drain

	req := httptest.NewRequest("GET", "http://router.example/fission-function/fn", nil)
	resp, err := rrt.RoundTrip(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.GreaterOrEqual(t, resolver.calls.Load(), int64(2), "the dead endpoint must force a re-resolve")
	require.GreaterOrEqual(t, resolver.invalidated.Load(), int64(1),
		"a dial failure on an index-admitted endpoint must invalidate (quarantine) it, not just retry")

	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	for i, counter := range resolver.released[:len(resolver.released)-1] {
		assert.Equalf(t, int64(1), counter.Load(), "abandoned slot %d must be released on re-resolve", i)
	}
	last := resolver.released[len(resolver.released)-1]
	assert.Zero(t, last.Load(), "the serving slot is held until the handler-level release (stream drain)")
}

// TestSettleReleasesEndpointLBSlots: a newdeploy endpoint-LB entry carries a
// router-local release; settle must return it at request completion and must
// NOT fire the poolmgr UnTap RPC for it. (Before settle, both dispatch sites
// were poolmgr-gated, so LB slots would never have been returned.)
func TestSettleReleasesEndpointLBSlots(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	live, err := url.Parse(upstream.URL)
	require.NoError(t, err)

	resolver := &releaseTrackingResolver{answers: []*url.URL{live}}
	tapper := &nopTapper{}
	rrt := newTestRRT(resolver, tapper, 3, 2)
	rrt.fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeNewdeploy

	req := httptest.NewRequest("GET", "http://router.example/fission-function/fn", nil)
	resp, err := rrt.RoundTrip(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	require.Len(t, resolver.released, 1)
	assert.Equal(t, int64(1), resolver.released[0].Load(), "the LB slot must be released at RoundTrip return")
	assert.Zero(t, tapper.untaps.Load(), "no UnTap RPC for router-admitted non-poolmgr entries")
}

// TestSettleDispatchMatrix pins the full release-vs-UnTap dispatch table:
// router-admitted entries (release != nil) return the slot and never UnTap,
// regardless of executor type; executor-resolved poolmgr entries UnTap (on
// the tap target, not the dial target); deploy-backed VIP entries do nothing.
// The newdeploy/release-nil cell is the load-bearing one — the executor-type
// check inside settle is the ONLY guard since the call sites stopped being
// poolmgr-gated.
func TestSettleDispatchMatrix(t *testing.T) {
	t.Parallel()
	dial := mustParseURL(t, "http://10.0.0.9:8888")
	tap := mustParseURL(t, "http://svc-fn.default:80")

	cases := []struct {
		name         string
		executorType fv1.ExecutorType
		withRelease  bool
		wantUntaps   int64
		wantRelease  bool
	}{
		{"default executor-resolved unTaps", "", false, 1, false},
		{"default router-admitted releases", "", true, 0, true},
		{"poolmgr executor-resolved unTaps", fv1.ExecutorTypePoolmgr, false, 1, false},
		{"poolmgr router-admitted releases", fv1.ExecutorTypePoolmgr, true, 0, true},
		{"newdeploy VIP is a no-op", fv1.ExecutorTypeNewdeploy, false, 0, false},
		{"newdeploy endpoint-LB releases", fv1.ExecutorTypeNewdeploy, true, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tapper := &nopTapper{}
			rrt := newTestRRT(&scriptedResolver{answers: []*url.URL{dial}}, tapper, 1, 1)
			rrt.fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = tc.executorType

			var released atomic.Int64
			var release func()
			if tc.withRelease {
				release = func() { released.Add(1) }
			}
			// The UnTap goroutine records the count and URL separately.
			// Wait for both writes before checking either value.
			synctest.Test(t, func(t *testing.T) {
				rrt.release, rrt.tapURL = release, tap
				rrt.settle()
				synctest.Wait()
				assert.Equal(t, tc.wantUntaps, tapper.untaps.Load())
				if tc.wantUntaps > 0 {
					got := tapper.lastUntap.Load()
					require.NotNil(t, got)
					assert.Equal(t, tap.Host, got.Host, "UnTap must target the tap URL")
				}
			})
			if tc.wantRelease {
				assert.EqualValues(t, 1, released.Load())
			} else {
				assert.Zero(t, released.Load())
			}
		})
	}
}

// TestDialLadderTimeoutClassification pins the RFC-0014 invariant that moving
// the per-attempt dial timeout from Dialer.Timeout to a context deadline does
// NOT change error classification: a timed-out dial must still be a dial
// error AND a timeout error, or the retry ladder (which counts timeouts
// toward address invalidation) silently changes behavior.
func TestDialLadderTimeoutClassification(t *testing.T) {
	t.Parallel()
	params := newTestParams(1, 1)
	transport, _ := params.sharedTransport()

	// TEST-NET-1 (RFC 5737): guaranteed unroutable; the 50ms ladder deadline
	// fires first. (Same address the pre-existing timeout-ladder test uses.)
	ctx := context.WithValue(t.Context(), dialTimeoutKey{}, 50*time.Millisecond)
	_, err := transport.DialContext(ctx, "tcp", "192.0.2.1:8888")
	require.Error(t, err)

	netErr := network.Adapter(err)
	require.NotNil(t, netErr, "a ladder-deadline dial failure must classify as a network error")
	assert.True(t, netErr.IsDialError(), "must classify as a dial error (Op == dial)")
	assert.True(t, netErr.IsTimeoutError(), "must classify as a timeout (counts toward the invalidation ladder)")
}

// TestTransportRecoversFromStaleConnection pins the pooled-connection failure
// mode RFC-0014 introduces: a pooled conn whose backend died is detected on
// reuse, and the transport transparently retries replayable requests (GET, no
// body) on a fresh connection — the caller sees a 200, not an error.
func TestTransportRecoversFromStaleConnection(t *testing.T) {
	t.Parallel()
	srv, newConns := connCountingServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	params := newTestParams(3, 2)
	do := func() error {
		rrt := &RetryingRoundTripper{
			logger:      loggerfactory.GetLogger(),
			resolver:    &scriptedResolver{answers: []*url.URL{u}},
			tapper:      &nopTapper{},
			fn:          poolmgrFnForTransport(),
			params:      params,
			funcTimeout: 5 * time.Second,
		}
		req := httptest.NewRequest("GET", "http://router.example/fission-function/fn", nil)
		resp, err := rrt.RoundTrip(req)
		if err != nil {
			return err
		}
		drain(t, resp)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return nil
	}

	require.NoError(t, do()) // establishes a pooled conn
	require.EqualValues(t, 1, newConns.Load())

	// Kill every established connection server-side: the pooled conn is now
	// stale and the next reuse attempt fails at write/read, not dial.
	srv.CloseClientConnections()

	// Common case: Go's transport detects the dead reused conn and retries the
	// replayable GET transparently. Rare race: the conn is taken before the
	// FIN is processed and the failure shape is one Go deliberately does NOT
	// auto-retry (the request may have executed) — then the documented
	// stale-conn error surfaces, and the NEXT request dials fresh and works.
	if err := do(); err != nil {
		assert.True(t, isStaleConnErr(err),
			"a surfaced raced error must be the stale-conn class, got: %v", err)
		require.NoError(t, do(), "the request after the raced one must dial fresh and succeed")
	}
	assert.LessOrEqual(t, newConns.Load(), int64(3), "recovery must not storm new connections")
}

// TestStaleConnectionPOSTSurfacesErrorWithoutQuarantine pins the one place
// users see the pooled-transport failure class (RFC-0014): a NON-replayable
// request (POST with a body) riding a pooled conn whose backend died must
// surface an error (not hang), must NOT quarantine the endpoint (the failure
// indicts the connection, not the pod), and must still settle its slot.
func TestStaleConnectionPOSTSurfacesErrorWithoutQuarantine(t *testing.T) {
	t.Parallel()
	var posts atomic.Int64
	var leaked, fresh, reused, status atomic.Bool
	logger := funcr.NewJSON(func(line string) {
		if strings.Contains(line, "private-marker") {
			leaked.Store(true)
		}
		if strings.Contains(line, `"reused":false`) {
			fresh.Store(true)
		}
		if strings.Contains(line, `"reused":true`) && strings.Contains(line, `"idle_ms":`) {
			reused.Store(true)
		}
		if strings.Contains(line, `"status":200`) {
			status.Store(true)
		}
	}, funcr.Options{Verbosity: 1})
	srv, connections := connCountingServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.Method == http.MethodPost {
			// Abort after the body arrives so the client cannot know whether
			// the function ran. Closing before the POST races idle eviction.
			posts.Add(1)
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Set-Cookie", "session=private-marker")
		_, _ = w.Write([]byte("ok"))
	}))
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	params := newTestParams(3, 2)
	tapper := &nopTapper{}

	// Warm the pool with a GET.
	warm := &RetryingRoundTripper{
		logger: logger, isDebugEnv: true, resolver: &scriptedResolver{answers: []*url.URL{u}},
		tapper: tapper, fn: poolmgrFnForTransport(), params: params, funcTimeout: 5 * time.Second,
	}
	resp, err := warm.RoundTrip(httptest.NewRequest("GET", "http://router.example/fn", nil))
	require.NoError(t, err)
	drain(t, resp)

	resolver := &releaseTrackingResolver{answers: []*url.URL{u}}
	rrt := &RetryingRoundTripper{
		logger: logger, isDebugEnv: true, resolver: resolver,
		tapper: tapper, fn: poolmgrFnForTransport(), params: params, funcTimeout: 5 * time.Second,
	}
	req := httptest.NewRequest("POST", "http://router.example/fn", strings.NewReader("payload"))
	req.Header.Set("X-Fission-Auth-Signature", "private-marker")
	req.URL.RawQuery = "key=private-marker"
	req.ContentLength = -1 // unknown length: GetBody unset -> NOT replayable
	resp2, err := rrt.RoundTrip(req)
	if resp2 != nil {
		drain(t, resp2)
	}
	require.Error(t, err)
	assert.False(t, leaked.Load(), "debug log exposed HTTP metadata")
	assert.True(t, fresh.Load(), "warm-up must report a fresh connection")
	assert.True(t, status.Load(), "warm-up must report the response status")
	assert.True(t, reused.Load(), "failed POST must report reuse and idle duration")
	assert.EqualValues(t, 1, connections.Load(), "POST must reuse the warm connection")
	assert.EqualValues(t, 1, posts.Load(), "POST must never be replayed")
	assert.True(t, isStaleConnErr(err) || errors.Is(err, io.ErrUnexpectedEOF),
		"the surfaced error must be the stale-conn class, got: %v", err)
	assert.Zero(t, resolver.invalidated.Load(),
		"a stale-conn write failure must NOT quarantine the endpoint")
	// The settle defer still fired for the admitted slot.
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	require.Len(t, resolver.released, 1)
	for i, c := range resolver.released {
		assert.EqualValuesf(t, 1, c.Load(), "slot %d must be settled on the relay return", i)
	}
}

// TestDialLadderGrowsPerAttempt pins that the backoff-scaled dial budget
// actually GROWS across retry attempts now that it rides a context value:
// hoisting the WithValue out of the retry loop (or breaking the multiply)
// would silently flatten the cold-pod fast-retry ladder.
func TestDialLadderGrowsPerAttempt(t *testing.T) {
	// NOT parallel: rewires the shared transport's DialContext.
	params := newTestParams(3, 99) // svcAddrRetryCount high: stay on one address
	transport, _ := params.sharedTransport()

	var mu sync.Mutex
	var seen []time.Duration
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		d, _ := ctx.Value(dialTimeoutKey{}).(time.Duration)
		mu.Lock()
		seen = append(seen, d)
		mu.Unlock()
		return nil, &net.OpError{Op: "dial", Net: network, Err: &timeoutErr{}}
	}

	dead := mustParseURL(t, "http://192.0.2.1:8888")
	rrt := &RetryingRoundTripper{
		logger: loggerfactory.GetLogger(), resolver: &scriptedResolver{answers: []*url.URL{dead}, fromCache: true},
		tapper: &nopTapper{}, fn: poolmgrFnForTransport(), params: params, funcTimeout: 5 * time.Second,
	}
	_, err := rrt.RoundTrip(httptest.NewRequest("GET", "http://router.example/fn", nil)) //nolint:bodyclose
	require.Error(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.GreaterOrEqual(t, len(seen), 3, "the retry loop must attempt multiple dials")
	for i := 1; i < len(seen); i++ {
		assert.Greaterf(t, seen[i], seen[i-1],
			"attempt %d's dial budget (%v) must exceed attempt %d's (%v) — the ladder must grow",
			i, seen[i], i-1, seen[i-1])
	}
}

// timeoutErr is a minimal net.Error with Timeout()==true for ladder tests.
type timeoutErr struct{}

func (*timeoutErr) Error() string   { return "synthetic dial timeout" }
func (*timeoutErr) Timeout() bool   { return true }
func (*timeoutErr) Temporary() bool { return true }

// reasonRecordingResolver returns the same admitted-style entry (Release set)
// on every Resolve and tallies Invalidate calls by reason.
type reasonRecordingResolver struct {
	answer *url.URL
	soft   atomic.Int64
	hard   atomic.Int64
}

func (s *reasonRecordingResolver) Resolve(_ context.Context, _ *fv1.Function, _ string) (ResolvedEntry, error) {
	return ResolvedEntry{SvcURL: s.answer, FromCache: true, Release: func() {}}, nil
}

func (s *reasonRecordingResolver) Invalidate(_ *fv1.Function, _ *url.URL, reason InvalidateReason) {
	if reason == InvalidateSoft {
		s.soft.Add(1)
	} else {
		s.hard.Add(1)
	}
}

// TestSoftStrikeOncePerRequest guards the strike budget: a request's retry
// ladder re-dials the same admitted endpoint, and must contribute at most ONE
// soft strike per endpoint — striking per attempt would let a single
// saturated request burn the whole dialTimeoutStrikeLimit budget and
// quarantine the function's only endpoint by itself. The ladder-exhausted
// hard invalidate must also never fire for index-admitted entries
// (release != nil), even with a low svcAddrRetryCount.
func TestSoftStrikeOncePerRequest(t *testing.T) {
	t.Parallel()
	// Blackholed address (TEST-NET-1, RFC 5737): dials time out (soft class).
	blackhole := mustParseURL(t, "http://192.0.2.1:80")
	resolver := &reasonRecordingResolver{answer: blackhole}
	rrt := newTestRRT(resolver, &nopTapper{}, 4, 1) // retry threshold 1: ladder exhausts on every timeout
	req := httptest.NewRequest("GET", "http://router.example/fission-function/fn", nil)

	resp, err := rrt.RoundTrip(req) //nolint:bodyclose // resp is nil on error
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Equal(t, int64(1), resolver.soft.Load(), "one soft strike per endpoint per request")
	assert.Zero(t, resolver.hard.Load(), "ladder exhaustion must not hard-invalidate index-admitted endpoints")
}

// A cached Service can outlive its last pod. Use the real address cache so
// re-resolving without evicting the refused entry cannot pass this test.
// TestRoundTripScaleToZeroRefusalRetriesAtBaseInterval verifies that a refused
// connection on a scale-to-zero container/newdeploy function is retried at the
// base retry interval instead of with exponential backoff. The exponential
// ladder burned ~25s and then returned the raw dial error (HTTP 500) while the
// Service endpoints were still waking up (#3183).
func TestRoundTripScaleToZeroRefusalRetriesAtBaseInterval(t *testing.T) {
	t.Parallel()
	dead, err := url.Parse("http://127.0.0.1:1")
	require.NoError(t, err)

	for _, fromCache := range []bool{true, false} {
		resolver := &scriptedResolver{answers: []*url.URL{dead}, fromCache: fromCache}
		rrt := newTestRRT(resolver, &nopTapper{}, 6, 5)
		fn := &fv1.Function{Name: "fn", Namespace: "default"}
		fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeContainer
		fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = 0
		rrt.fn = fn

		req := httptest.NewRequest("GET", "http://router.example/fission-function/fn", nil)
		start := time.Now()
		_, err := rrt.RoundTrip(req)
		require.Error(t, err)
		elapsed := time.Since(start)

		// Five waits at the 50ms base interval (~300ms with jitter) instead of
		// 50+100+200+400+800ms = 1.55s.
		assert.Less(t, elapsed, time.Second, "fromCache=%v", fromCache)
		if fromCache {
			assert.GreaterOrEqual(t, resolver.invalidated.Load(), int64(1))
		} else {
			assert.Zero(t, resolver.invalidated.Load())
		}
	}
}

// TestRoundTripFixedScaleRefusalStillBacksOff verifies the exponential backoff
// remains in place for non-scale-to-zero functions.
func TestRoundTripFixedScaleRefusalStillBacksOff(t *testing.T) {
	t.Parallel()
	dead, err := url.Parse("http://127.0.0.1:1")
	require.NoError(t, err)
	resolver := &scriptedResolver{answers: []*url.URL{dead}, fromCache: true}
	rrt := newTestRRT(resolver, &nopTapper{}, 5, 5)
	fn := &fv1.Function{Name: "fn", Namespace: "default"}
	fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeContainer
	fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = 1
	rrt.fn = fn

	req := httptest.NewRequest("GET", "http://router.example/fission-function/fn", nil)
	start := time.Now()
	_, err = rrt.RoundTrip(req)
	require.Error(t, err)
	elapsed := time.Since(start)

	// Four waits: 50+100+200+400ms = 750ms minimum.
	assert.GreaterOrEqual(t, elapsed, 700*time.Millisecond)
}

func TestRoundTripRefusedIdleService(t *testing.T) {
	t.Parallel()
	for _, backend := range []fv1.ExecutorType{fv1.ExecutorTypeContainer, fv1.ExecutorTypeNewdeploy} {
		t.Run(string(backend), func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(upstream.Close)
			exec := &stubExecutor{addr: strings.TrimPrefix(upstream.URL, "http://")}
			resolver := newIdentityResolver()
			resolver.executor = exec
			rrt := newTestRRT(resolver, &nopTapper{}, 2, 5)
			rrt.fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = backend
			resolver.fmap.assign(&rrt.fn.ObjectMeta, mustParseURL(t, "http://127.0.0.1:1"))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://router.example/fission-function/fn", nil)
			resp, err := rrt.RoundTrip(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, 1, exec.calls)
		})
	}
}

func TestServiceRefusalKeepsRefresh(t *testing.T) {
	t.Parallel()
	r := newIdentityResolver()
	fn := newdeployFn("refresh")
	old := mustParseURL(t, "http://fn.default")
	fresh := mustParseURL(t, old.String())
	r.fmap.assign(&fn.ObjectMeta, old)
	r.fmap.assign(&fn.ObjectMeta, fresh)
	r.Invalidate(fn, old, InvalidateRefusedService)
	got, err := r.fromCache(fn)
	require.NoError(t, err)
	require.Same(t, fresh, got)
}

func TestServiceRefusalLastAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		minScale int
		cached   bool
		want     int64
	}{
		{"idle", 0, true, 1},
		{"fixed", 1, true, 0},
		{"fresh", 0, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolver := &scriptedResolver{answers: []*url.URL{mustParseURL(t, "http://127.0.0.1:1")}, fromCache: tc.cached}
			rrt := newTestRRT(resolver, &nopTapper{}, 1, 5)
			rrt.fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeContainer
			rrt.fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = tc.minScale
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://router.example/fission-function/fn", nil)
			resp, err := rrt.RoundTrip(req)
			if resp != nil {
				resp.Body.Close()
			}
			require.Error(t, err)
			assert.Equal(t, tc.want, resolver.invalidated.Load())
		})
	}
}

// Keep the peer open so a server FIN cannot hide use of an expired socket.
func TestRuntimeIdleConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		params := newTestParams(1, 1)
		tr, _ := params.sharedTransport()
		defer tr.CloseIdleConnections()
		var dials atomic.Int32
		tr.DialContext = func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				reader := bufio.NewReader(server)
				for {
					req, err := http.ReadRequest(reader)
					if err != nil {
						return
					}
					_, err = io.Copy(io.Discard, req.Body)
					_ = req.Body.Close()
					if !assert.NoError(t, err) {
						return
					}
					if _, err := io.WriteString(server, "HTTP/1.1 204 No Content\r\n\r\n"); !assert.NoError(t, err) {
						return
					}
				}
			}()
			return client, nil
		}
		post := func() {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://runtime:8888/", strings.NewReader("{}"))
			require.NoError(t, err)
			resp, err := tr.RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, http.StatusNoContent, resp.StatusCode)
		}
		post()
		time.Sleep(time.Second)
		post()
		assert.Equal(t, int32(1), dials.Load(), "reuse the warm socket")
		time.Sleep(5 * time.Second)
		post()
		assert.Equal(t, int32(2), dials.Load(), "dial before Node can close the idle socket")
	})
}
