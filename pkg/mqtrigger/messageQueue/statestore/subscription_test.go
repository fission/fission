// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package statestore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/mqtrigger/mqpub"
	"github.com/fission/fission/pkg/statestore"
	_ "github.com/fission/fission/pkg/statestore/memory"
)

// received is one delivery the scripted function endpoint captured.
type received struct {
	Body        string
	ContentType string
	Topic       string
	RespTopic   string
}

// fnEndpoint is a scripted stand-in for the router-internal function URL.
type fnEndpoint struct {
	mu     sync.Mutex
	got    []received
	status int    // response status (default 200)
	body   string // response body
	failN  int    // fail the first N requests with 500
}

func (f *fnEndpoint) handler(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.got = append(f.got, received{
		Body:        string(b),
		ContentType: r.Header.Get("Content-Type"),
		Topic:       r.Header.Get("X-Fission-MQTrigger-Topic"),
		RespTopic:   r.Header.Get("X-Fission-MQTrigger-RespTopic"),
	})
	n := len(f.got)
	failN, status, body := f.failN, f.status, f.body
	f.mu.Unlock()
	if n <= failN {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (f *fnEndpoint) deliveries() []received {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]received(nil), f.got...)
}

// newTestProvider builds a Statestore over the memory driver pointed at the
// scripted endpoint (its URL stands in for the router internal listener).
func newTestProvider(t *testing.T, routerURL string) *Statestore {
	t.Helper()
	caps, err := statestore.Open(t.Context(), statestore.Config{Driver: "memory"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = caps.Close() })
	el, err := caps.EventLog()
	require.NoError(t, err)
	kv, err := caps.KV()
	require.NoError(t, err)
	logger := logr.Discard()
	if testing.Verbose() {
		logger = funcr.New(func(prefix, args string) { t.Log(prefix, args) }, funcr.Options{Verbosity: 2})
	}
	// Closing any parallel httptest server closes idle connections on
	// the default transport. Give each provider its own connection pool
	// so unrelated cleanup cannot cause an extra delivery attempt.
	client := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	return &Statestore{
		logger:          logger,
		routerURL:       routerURL,
		caps:            caps,
		el:              el,
		kv:              kv,
		pub:             mqpub.NewStatestorePublisher(el),
		client:          client,
		subs:            newSubscriptionSet(),
		reaperMaxAge:    maxStreamAge,
		reaperMaxEvents: maxStreamEvents,
		pollOverride:    10 * time.Millisecond,
	}
}

func testTrigger(name, topic string, mutate func(*fv1.MessageQueueTrigger)) *fv1.MessageQueueTrigger {
	tr := &fv1.MessageQueueTrigger{
		Name: name, Namespace: "ns",
		Spec: fv1.MessageQueueTriggerSpec{
			FunctionReference: fv1.FunctionReference{Type: fv1.FunctionReferenceTypeFunctionName, Name: "fn"},
			MessageQueueType:  fv1.MessageQueueTypeStatestore,
			Topic:             topic,
			MaxRetries:        1,
			ContentType:       "application/json",
		},
	}
	if mutate != nil {
		mutate(tr)
	}
	return tr
}

// A successful Subscribe must make an immediate publish safe.
func startSub(t *testing.T, s *Statestore, trigger *fv1.MessageQueueTrigger) *subscription {
	t.Helper()
	msub, err := s.Subscribe(t.Context(), trigger)
	require.NoError(t, err)
	// SAFETY: Subscribe returns a *subscription behind the interface.
	sub := msub.(*subscription)
	t.Cleanup(func() { _ = sub.Stop() })
	require.True(t, sub.started.Load(), "subscription must establish its cursor before returning")
	return sub
}

func publish(t *testing.T, s *Statestore, topic, contentType, payload string) {
	t.Helper()
	require.NoError(t, s.pub.Publish(t.Context(), "ns", fv1.MessageQueueTypeStatestore, topic, contentType, []byte(payload)))
}

func TestSubscriptionDeliversInOrder(t *testing.T) {
	t.Parallel()
	fn := &fnEndpoint{}
	srv := httptest.NewServer(http.HandlerFunc(fn.handler))
	defer srv.Close()
	s := newTestProvider(t, srv.URL)

	sub := startSub(t, s, testTrigger("t1", "orders", nil))

	publish(t, s, "orders", "application/json", `{"n":1}`)
	publish(t, s, "orders", "text/plain", "two")

	require.Eventually(t, func() bool { return len(fn.deliveries()) == 2 }, 5*time.Second, 10*time.Millisecond)
	got := fn.deliveries()
	assert.Equal(t, `{"n":1}`, got[0].Body)
	assert.Equal(t, "application/json", got[0].ContentType, "the published contentType is replayed")
	assert.Equal(t, "orders", got[0].Topic)
	assert.Equal(t, "two", got[1].Body)
	assert.Equal(t, "text/plain", got[1].ContentType)

	// The cursor durably reaches the last delivered seq.
	require.Eventually(t, func() bool { return sub.committed.Load() == 2 }, 5*time.Second, 10*time.Millisecond)
}

func TestSubscriptionStartsAtHead(t *testing.T) {
	t.Parallel()
	fn := &fnEndpoint{}
	srv := httptest.NewServer(http.HandlerFunc(fn.handler))
	defer srv.Close()
	s := newTestProvider(t, srv.URL)

	// Published BEFORE the subscription exists: not delivered (start-at-head).
	publish(t, s, "orders", "", "before")

	startSub(t, s, testTrigger("t1", "orders", nil))
	publish(t, s, "orders", "", "after")

	require.Eventually(t, func() bool { return len(fn.deliveries()) == 1 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, "after", fn.deliveries()[0].Body)
	// Give the loop a beat: "before" must never arrive.
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, fn.deliveries(), 1)
}

func TestSubscriptionPoisonToErrorTopicAndContinues(t *testing.T) {
	t.Parallel()
	fn := &fnEndpoint{failN: 1 << 30} // every delivery fails
	srv := httptest.NewServer(http.HandlerFunc(fn.handler))
	defer srv.Close()
	s := newTestProvider(t, srv.URL)

	sub := startSub(t, s, testTrigger("t1", "orders", func(tr *fv1.MessageQueueTrigger) {
		tr.Spec.MaxRetries = 1
		tr.Spec.ErrorTopic = "orders-errors"
	}))

	publish(t, s, "orders", "application/json", "poison")

	// The poison event lands on the error topic (E5) and the cursor advances.
	errStream := mqpub.StreamForTopic("ns", "orders-errors")
	require.Eventually(t, func() bool {
		evs, err := s.el.Read(t.Context(), errStream, 0, 10)
		return err == nil && len(evs) == 1
	}, 5*time.Second, 10*time.Millisecond)
	evs, err := s.el.Read(t.Context(), errStream, 0, 10)
	require.NoError(t, err)
	assert.Equal(t, []byte("poison"), evs[0].Payload, "the ORIGINAL payload is routed to the error topic")
	require.Eventually(t, func() bool { return sub.committed.Load() == 1 }, 5*time.Second, 10*time.Millisecond,
		"the cursor advances past the poison event — one bad event cannot wedge the topic")

	// MaxRetries=1 → exactly 2 attempts were made.
	assert.Len(t, fn.deliveries(), 2)
}

func TestSubscriptionResponseTopic(t *testing.T) {
	t.Parallel()
	fn := &fnEndpoint{body: "fn-response"}
	srv := httptest.NewServer(http.HandlerFunc(fn.handler))
	defer srv.Close()
	s := newTestProvider(t, srv.URL)

	startSub(t, s, testTrigger("t1", "orders", func(tr *fv1.MessageQueueTrigger) {
		tr.Spec.ResponseTopic = "orders-replies"
	}))
	publish(t, s, "orders", "", "req")

	respStream := mqpub.StreamForTopic("ns", "orders-replies")
	require.Eventually(t, func() bool {
		evs, err := s.el.Read(t.Context(), respStream, 0, 10)
		return err == nil && len(evs) == 1
	}, 5*time.Second, 10*time.Millisecond)
	evs, err := s.el.Read(t.Context(), respStream, 0, 10)
	require.NoError(t, err)
	assert.Equal(t, []byte("fn-response"), evs[0].Payload)
	assert.Equal(t, "text/plain", evs[0].Type, "the function's response Content-Type travels")
}

func TestSubscriptionResumesFromDurableCursor(t *testing.T) {
	t.Parallel()
	fn := &fnEndpoint{}
	srv := httptest.NewServer(http.HandlerFunc(fn.handler))
	defer srv.Close()
	s := newTestProvider(t, srv.URL)
	trigger := testTrigger("t1", "orders", nil)

	sub := startSub(t, s, trigger)
	publish(t, s, "orders", "", "one")
	require.Eventually(t, func() bool { return sub.committed.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, sub.Stop())

	// Published while no consumer runs; the restart must resume from the durable
	// cursor — deliver "two", never redeliver "one".
	publish(t, s, "orders", "", "two")
	startSub(t, s, trigger)

	require.Eventually(t, func() bool { return len(fn.deliveries()) == 2 }, 5*time.Second, 10*time.Millisecond)
	got := fn.deliveries()
	assert.Equal(t, "one", got[0].Body)
	assert.Equal(t, "two", got[1].Body)
	time.Sleep(50 * time.Millisecond)
	assert.Len(t, fn.deliveries(), 2, "no redelivery of already-committed events")
}

func TestReapStreamMinCursorAndBackstops(t *testing.T) {
	t.Parallel()
	s := newTestProvider(t, "http://unused")

	// 5 events on the stream; a subscriber committed through 3.
	for range 5 {
		publish(t, s, "orders", "", "x")
	}
	stream := mqpub.StreamForTopic("ns", "orders")

	// Min-cursor trim: events 1..3 go, 4..5 stay.
	s.reapStream(t.Context(), stream, 3)
	evs, err := s.el.Read(t.Context(), stream, 0, 10)
	require.NoError(t, err)
	require.Len(t, evs, 2)
	assert.EqualValues(t, 4, evs[0].Seq)

	// Size backstop: cap of 1 retained event overrides a stalled cursor (0).
	s.reaperMaxEvents = 1
	s.reapStream(t.Context(), stream, 0)
	evs, err = s.el.Read(t.Context(), stream, 0, 10)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	assert.EqualValues(t, 5, evs[0].Seq)

	// Age backstop: everything is "old" with a zero max age.
	s.reaperMaxAge = -time.Hour
	s.reapStream(t.Context(), stream, 0)
	evs, err = s.el.Read(t.Context(), stream, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, evs, "age backstop trims events older than the cutoff")

	// Idempotent when nothing to trim.
	s.reapStream(t.Context(), stream, 0)
}

// TestByStreamBlocksUnstartedSubscriptions: a subscription that has not
// established its cursor yet has an unknown durable floor that may lie below
// every started sibling's — its stream must lose the loss-free min-cursor trim
// candidate entirely (invariant E3), regardless of map iteration order.
func TestByStreamBlocksUnstartedSubscriptions(t *testing.T) {
	t.Parallel()
	started := func(stream string, committed int64) *subscription {
		s := &subscription{stream: stream}
		s.committed.Store(committed)
		s.started.Store(true)
		return s
	}
	unstarted := func(stream string) *subscription { return &subscription{stream: stream} }

	ss := newSubscriptionSet()
	ss.add(started("topic/ns/a", 100))
	ss.add(unstarted("topic/ns/a"))
	ss.add(started("topic/ns/b", 7))

	got := ss.byStream(nil, nil)
	assert.EqualValues(t, noMinCursor, got["topic/ns/a"],
		"an unstarted subscription must block min-cursor trimming for its stream")
	assert.EqualValues(t, 7, got["topic/ns/b"], "unrelated streams keep their floor")

	// noMinCursor disables candidate 1 in reapStream: nothing may be trimmed.
	s := newTestProvider(t, "http://unused")
	for range 3 {
		publish(t, s, "orders", "", "x")
	}
	stream := mqpub.StreamForTopic("ns", "orders")
	s.reapStream(t.Context(), stream, noMinCursor)
	evs, err := s.el.Read(t.Context(), stream, 0, 10)
	require.NoError(t, err)
	assert.Len(t, evs, 3, "no loss-free trim while any floor is unknown")
}

type failCursorOnce struct {
	statestore.KVStore
	afterWrite bool
	onCreate   bool
	failed     atomic.Bool
}

func (kv *failCursorOnce) Set(ctx context.Context, sc statestore.Scope, key string, value []byte, opts statestore.SetOptions) error {
	if opts.IfVersion != nil && (*opts.IfVersion == 0) == kv.onCreate && kv.failed.CompareAndSwap(false, true) {
		if kv.afterWrite {
			if err := kv.KVStore.Set(ctx, sc, key, value, opts); err != nil {
				return err
			}
		}
		return errors.New("cursor write interrupted")
	}
	return kv.KVStore.Set(ctx, sc, key, value, opts)
}

func TestBindingRequiresDurableCursor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		afterWrite bool
	}{
		{"create failed", false},
		{"create response lost", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fn := &fnEndpoint{}
			server := httptest.NewServer(http.HandlerFunc(fn.handler))
			defer server.Close()
			s := newTestProvider(t, server.URL)
			tr := testTrigger("orders-consumer", "orders", nil)
			s.kv = &failCursorOnce{KVStore: s.kv, onCreate: true, afterWrite: tc.afterWrite}
			sub, err := s.Subscribe(t.Context(), tr)
			if sub != nil {
				require.NoError(t, sub.Stop())
			}
			require.ErrorContains(t, err, "cursor write interrupted")
			require.Nil(t, sub)
			assert.Empty(t, s.subs.forStream(mqpub.StreamForTopic("ns", "orders")))

			// A lost create response must preserve the original position.
			if tc.afterWrite {
				publish(t, s, "orders", "", "during retry")
			}
			live := startSub(t, s, tr)
			defer func() { assert.NoError(t, live.Stop()) }()
			publish(t, s, "orders", "", "first after binding")
			want := []string{"first after binding"}
			if tc.afterWrite {
				want = []string{"during retry", "first after binding"}
			}
			require.Eventually(t, func() bool { return live.committed.Load() == int64(len(want)) }, 5*time.Second, 5*time.Millisecond)
			got := fn.deliveries()
			require.Len(t, got, len(want))
			for i, body := range want {
				assert.Equal(t, body, got[i].Body)
			}
		})
	}
}

func TestBindingCancelled(t *testing.T) {
	t.Parallel()
	s := newTestProvider(t, "http://unused")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	sub, err := s.Subscribe(ctx, testTrigger("t", "orders", nil))
	if sub != nil {
		require.NoError(t, sub.Stop())
	}
	assert.ErrorIs(t, err, context.Canceled)
	assert.Nil(t, sub)
}

func TestIdleCursorRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		afterWrite bool
	}{
		{"write failed", false},
		{"response lost", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fn := &fnEndpoint{}
			srv := httptest.NewServer(http.HandlerFunc(fn.handler))
			t.Cleanup(srv.Close)
			s := newTestProvider(t, srv.URL)
			kv := &failCursorOnce{KVStore: s.kv, afterWrite: tc.afterWrite}
			s.kv = kv
			tr := testTrigger("idle", "orders", nil)
			sub := startSub(t, s, tr)
			publish(t, s, "orders", "", "one")
			require.Eventually(t, kv.failed.Load, 5*time.Second, 5*time.Millisecond)
			require.Eventually(t, func() bool { return sub.committed.Load() == 1 },
				time.Second, 5*time.Millisecond, "idle topic must recover without another publish")
			require.NoError(t, sub.Stop())
			v, err := kv.Get(t.Context(), cursorScope(tr), cursorKey(tr))
			require.NoError(t, err)
			assert.Equal(t, "1", string(v.Data))
			assert.Equal(t, int64(2), v.Version)
			resumed := startSub(t, s, tr)
			publish(t, s, "orders", "", "two")
			require.Eventually(t, func() bool { return resumed.committed.Load() == 2 }, 5*time.Second, 5*time.Millisecond)
			got := fn.deliveries()
			require.Len(t, got, 2)
			assert.Equal(t, "one", got[0].Body)
			assert.Equal(t, "two", got[1].Body)
		})
	}
}

func TestCursorIdentity(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"topic", "uid"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			s := newTestProvider(t, "")
			ctx := t.Context()
			tr := testTrigger("consumer", "orders", nil)
			tr.UID = "first"
			old := newSubscription(s, tr)
			publish(t, s, "orders", "", "before")
			c, v, err := old.loadOrInitCursor(ctx)
			require.NoError(t, err)
			require.Equal(t, int64(1), c)
			next := tr.DeepCopy()
			if change == "topic" {
				next.Spec.Topic = "payments"
			} else {
				next.UID = "second"
				publish(t, s, "orders", "", "pending")
			}
			current := newSubscription(s, next)
			head, err := s.el.Head(ctx, current.stream)
			require.NoError(t, err)
			start, ver, err := current.loadOrInitCursor(ctx)
			require.NoError(t, err)
			require.Equal(t, head, start, "a different subscription starts at its own head")
			publish(t, s, next.Spec.Topic, "", "new")
			current.commit(ctx, start+1, ver)
			publish(t, s, tr.Spec.Topic, "", "late")
			// A delayed commit by the original consumer cannot change the new record.
			old.commit(ctx, c+1, v)
			resumed, _, err := newSubscription(s, next).loadOrInitCursor(ctx)
			require.NoError(t, err)
			assert.Equal(t, start+1, resumed)
			previous, _, err := newSubscription(s, tr).loadOrInitCursor(ctx)
			require.NoError(t, err)
			assert.Equal(t, c+1, previous)
		})
	}
}

func TestLegacyCursorClaim(t *testing.T) {
	t.Parallel()
	s := newTestProvider(t, "")
	ctx := t.Context()
	tr := testTrigger("consumer", "orders", nil)
	tr.UID = "first"
	for _, topic := range []string{"orders", "payments"} {
		publish(t, s, topic, "", "one")
		publish(t, s, topic, "", "two")
	}
	require.NoError(t, s.kv.Set(ctx, cursorScope(tr), "cursor", []byte("1"), statestore.SetOptions{}))
	c, _, err := newSubscription(s, tr).loadOrInitCursor(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(1), c, "the upgrade must retain the pending event")
	next := tr.DeepCopy()
	next.Spec.Topic = "payments"
	c, _, err = newSubscription(s, next).loadOrInitCursor(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(2), c, "a legacy cursor can seed only one subscription")
}

func TestLegacyCursorRace(t *testing.T) {
	t.Parallel()
	s := newTestProvider(t, "")
	ctx := t.Context()
	tr := testTrigger("consumer", "orders", nil)
	tr.UID = "first"
	other := tr.DeepCopy()
	other.UID = "second"
	publish(t, s, "orders", "", "pending")
	require.NoError(t, s.kv.Set(ctx, cursorScope(tr), legacyCursorKey, []byte("0"), statestore.SetOptions{}))
	var positions [2]int64
	var errs [2]error
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, trigger := range []*fv1.MessageQueueTrigger{tr, other} {
		wg.Go(func() {
			<-start
			positions[i], _, errs[i] = newSubscription(s, trigger).loadOrInitCursor(ctx)
		})
	}
	close(start)
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.ElementsMatch(t, []int64{0, 1}, positions[:])
}

func TestLegacyCursorAheadOfHead(t *testing.T) {
	t.Parallel()
	s := newTestProvider(t, "")
	ctx := t.Context()
	tr := testTrigger("consumer", "orders", nil)
	tr.UID = "first"
	require.NoError(t, s.kv.Set(ctx, cursorScope(tr), legacyCursorKey, []byte("9"), statestore.SetOptions{}))
	// Simulate restart between claiming the legacy value and creating the new key.
	require.NoError(t, s.kv.Set(ctx, cursorScope(tr), legacyOwnerKey, []byte(cursorKey(tr)), statestore.SetOptions{}))
	sub := newSubscription(s, tr)
	c, _, err := sub.loadOrInitCursor(ctx)
	require.NoError(t, err)
	require.Zero(t, c)
	publish(t, s, "orders", "", "first")
	events, err := s.el.Read(ctx, sub.stream, c, 1)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, int64(1), events[0].Seq)
}

func TestResponseTopicIntegrity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		size  int
		short bool
		want  int64
	}{
		{"exact limit", 1 << 20, false, 1},
		{"chunked overflow", 1<<20 + 1, false, 0},
		{"short read", 3, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.short {
					w.Header().Set("Content-Length", "10")
				}
				w.WriteHeader(http.StatusOK)
				_ = http.NewResponseController(w).Flush()
				_, _ = io.WriteString(w, strings.Repeat("v", tc.size))
			}))
			defer srv.Close()
			s := newTestProvider(t, srv.URL)
			tr := testTrigger("t", "orders", nil)
			tr.Spec.ResponseTopic = "replies"
			sub := newSubscription(s, tr)
			require.True(t, sub.handle(t.Context(), statestore.Event{Seq: 1, Payload: []byte("input")}))
			assert.EqualValues(t, 1, calls.Load(), "best-effort reply failures must not replay a successful function")
			evs, err := s.el.Read(t.Context(), mqpub.StreamForTopic("ns", "replies"), 0, 2)
			require.NoError(t, err)
			require.EqualValues(t, tc.want, len(evs), "never publish a partial reply")
			if tc.want == 1 {
				assert.Len(t, evs[0].Payload, tc.size)
			}
		})
	}
}

func TestStatestoreDirectDelivery(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			followed.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer srv.Close()
	s := newTestProvider(t, srv.URL)
	s.client = newSignedHTTPClient()
	tr := testTrigger("t", "orders", nil)
	tr.Spec.MaxRetries = 0
	tr.Spec.ResponseTopic = "replies"
	tr.Spec.ErrorTopic = "errors"
	sub := newSubscription(s, tr)
	require.True(t, sub.handle(t.Context(), statestore.Event{Seq: 1, Payload: []byte("event")}))
	assert.Zero(t, followed.Load())
	replies, err := s.el.Read(t.Context(), mqpub.StreamForTopic("ns", "replies"), 0, 2)
	require.NoError(t, err)
	assert.Empty(t, replies)
	failures, err := s.el.Read(t.Context(), mqpub.StreamForTopic("ns", "errors"), 0, 2)
	require.NoError(t, err)
	require.Len(t, failures, 1)
	assert.Equal(t, "event", string(failures[0].Payload))
}
