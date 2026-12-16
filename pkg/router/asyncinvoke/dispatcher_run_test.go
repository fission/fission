// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package asyncinvoke

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/statestore"
)

// delivererFunc adapts a function to the Deliverer interface.
type delivererFunc func(context.Context, Envelope, string, int) DeliveryResult

func (f delivererFunc) Deliver(ctx context.Context, e Envelope, id string, attempt int) DeliveryResult {
	return f(ctx, e, id, attempt)
}

func enqueueEnvelope(t *testing.T, q statestore.Queue, env Envelope) string {
	t.Helper()
	body, err := env.Encode()
	require.NoError(t, err)
	id, err := q.Enqueue(t.Context(), DefaultQueue, statestore.Message{Body: body}, statestore.EnqueueOptions{})
	require.NoError(t, err)
	return id
}

func drained(t *testing.T, q statestore.Queue) bool {
	st, err := q.Stats(t.Context(), DefaultQueue)
	require.NoError(t, err)
	return st.Visible == 0 && st.Leased == 0 && st.Dead == 0
}

// TestRunDrainsQueue: the loop leases, delivers, and acks every message.
func TestRunDrainsQueue(t *testing.T) {
	t.Parallel()
	q := memQueue(t)
	for range 5 {
		enqueueEnvelope(t, q, Envelope{Version: EnvelopeVersion, Namespace: "ns", Function: "fn", EnqueueTime: time.Now()})
	}
	var delivered atomic.Int64
	d := New(Options{
		Queue:        q,
		PollInterval: time.Millisecond,
		Logger:       logr.Discard(),
		Deliverer: delivererFunc(func(context.Context, Envelope, string, int) DeliveryResult {
			delivered.Add(1)
			return DeliveryResult{StatusCode: 200}
		}),
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = d.Run(ctx) }()

	require.Eventually(t, func() bool { return drained(t, q) }, 2*time.Second, 5*time.Millisecond)
	assert.GreaterOrEqual(t, delivered.Load(), int64(5))
}

// TestRunDeadLettersRepeatedFailure: a message that always 5xxes is dead-lettered
// with the retries-exhausted reason once the attempt budget is spent.
func TestRunDeadLettersRepeatedFailure(t *testing.T) {
	t.Parallel()
	q := memQueue(t)
	id := enqueueEnvelope(t, q, Envelope{
		Version: EnvelopeVersion, Namespace: "ns", Function: "fn", EnqueueTime: time.Now(),
		Policy: Policy{NoJitter: true, BackoffBase: time.Millisecond, BackoffCap: time.Millisecond, MaxAge: time.Hour},
	})
	d := New(Options{
		Queue: q, PollInterval: time.Millisecond, Logger: logr.Discard(),
		Deliverer: scriptedDeliverer{DeliveryResult{StatusCode: 500}},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = d.Run(ctx) }()

	require.Eventually(t, func() bool {
		dead, err := q.DeadLetters(t.Context(), DefaultQueue, statestore.Page{})
		require.NoError(t, err)
		return len(dead) == 1
	}, 3*time.Second, 5*time.Millisecond)

	dead, err := q.DeadLetters(t.Context(), DefaultQueue, statestore.Page{})
	require.NoError(t, err)
	require.Len(t, dead, 1)
	assert.Equal(t, id, dead[0].ID)
	assert.Equal(t, statestore.ReasonRetriesExhausted, dead[0].Reason)
}

// TestRunRetryThenSucceed: a message that fails once then succeeds is delivered
// at least twice and ends acked (drained).
func TestRunRetryThenSucceed(t *testing.T) {
	t.Parallel()
	q := memQueue(t)
	enqueueEnvelope(t, q, Envelope{
		Version: EnvelopeVersion, Namespace: "ns", Function: "fn", EnqueueTime: time.Now(),
		Policy: Policy{NoJitter: true, BackoffBase: time.Millisecond, BackoffCap: time.Millisecond, MaxAge: time.Hour},
	})
	var attempts atomic.Int64
	d := New(Options{
		Queue: q, PollInterval: time.Millisecond, Logger: logr.Discard(),
		Deliverer: delivererFunc(func(context.Context, Envelope, string, int) DeliveryResult {
			if attempts.Add(1) == 1 {
				return DeliveryResult{StatusCode: 500}
			}
			return DeliveryResult{StatusCode: 200}
		}),
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = d.Run(ctx) }()

	// Wait for the retry to have happened AND the message to be fully drained
	// (acked). drained() alone is insufficient: between the failed delivery and its
	// retry the message is backoff-delayed — Queued but neither visible, leased,
	// nor dead — so a bare drained() check can observe that window and pass before
	// the retry delivery occurs.
	require.Eventually(t, func() bool {
		return attempts.Load() >= 2 && drained(t, q)
	}, 3*time.Second, 5*time.Millisecond)
	assert.GreaterOrEqual(t, attempts.Load(), int64(2), "delivered at least twice (retry then success)")
}

// TestBackoffDelaysRedelivery runs the loop under virtual time and asserts a
// nacked message is not re-delivered before its backoff elapses (the RFC-0024
// timing property, checked in a testing/synctest bubble).
func TestBackoffDelaysRedelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := memQueue(t)
		enqueueEnvelope(t, q, Envelope{
			Version: EnvelopeVersion, Namespace: "ns", Function: "fn", EnqueueTime: time.Now(),
			Policy: Policy{NoJitter: true, BackoffBase: time.Hour, BackoffCap: time.Hour, MaxAge: 24 * time.Hour},
		})
		var attempts atomic.Int64
		d := New(Options{
			Queue: q, PollInterval: time.Second, Logger: logr.Discard(),
			Deliverer: delivererFunc(func(context.Context, Envelope, string, int) DeliveryResult {
				attempts.Add(1)
				return DeliveryResult{StatusCode: 500}
			}),
		})
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _ = d.Run(ctx) }()

		// First delivery happens, then the message is nacked with a 1h backoff.
		synctest.Wait()
		require.EqualValues(t, 1, attempts.Load(), "one delivery so far")

		// 30 minutes in — still within the backoff, no re-delivery.
		synctest.Sleep(30 * time.Minute)
		require.EqualValues(t, 1, attempts.Load(), "no re-delivery before backoff elapses")

		// Past the 1h backoff — re-delivered.
		synctest.Sleep(31 * time.Minute)
		require.GreaterOrEqual(t, attempts.Load(), int64(2), "re-delivered after backoff")

		cancel()
		synctest.Wait()
	})
}

// ctxCheckingQueue wraps recordingQueue but, like a real statestore backend
// (a DB call bound to its context), fails a settle call whose context has
// already expired instead of silently ignoring ctx like recordingQueue does.
// This is what makes TestSettleSurvivesSlowDelivery actually exercise the
// pre-delivery-vs-post-delivery sctx bug: recordingQueue's settle methods
// never look at ctx, so they can't distinguish a fresh settle context from an
// expired one.
type ctxCheckingQueue struct {
	*recordingQueue
}

func (q ctxCheckingQueue) Ack(ctx context.Context, receipt string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return q.recordingQueue.Ack(ctx, receipt)
}

func (q ctxCheckingQueue) Nack(ctx context.Context, receipt string, retryAfter time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return q.recordingQueue.Nack(ctx, receipt, retryAfter)
}

func (q ctxCheckingQueue) Kill(ctx context.Context, receipt, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return q.recordingQueue.Kill(ctx, receipt, reason)
}

// TestSettleSurvivesSlowDelivery proves the settle budget is refreshed after
// delivery returns (not consumed by delivery itself): a delivery slower than
// settleTimeout that ultimately fails must still settle (Nack) rather than
// finding its settle context already expired. Before the fix, sctx was created
// once before Deliver and never refreshed, so a delivery outliving
// settleTimeout left every settle call (Ack/Nack/Kill) racing an
// already-expired context, and the Nack below was silently dropped
// (logSettle logs it at V(1) as a store error and returns) — the message then
// sat leased until DefaultLeaseDuration instead of retrying promptly.
func TestSettleSurvivesSlowDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rq := ctxCheckingQueue{&recordingQueue{}}
		now := time.Now()
		d := newTestDispatcher(rq, delivererFunc(func(ctx context.Context, _ Envelope, _ string, _ int) DeliveryResult {
			// Sleep well past settleTimeout before the delivery "returns" — this
			// models a legitimate slow function (minutes-long timeouts), not a
			// delivery-context cancellation.
			time.Sleep(settleTimeout * 3)
			return DeliveryResult{StatusCode: 500}
		}), now)

		env := Envelope{
			EnqueueTime: now, Function: "fn", Namespace: "ns",
			FunctionTimeout: int((settleTimeout * 10).Seconds()),
			Policy:          Policy{NoJitter: true, BackoffBase: time.Millisecond, BackoffCap: time.Millisecond, MaxAge: time.Hour},
		}
		msg := leasedMsg(t, env, 1)

		done := make(chan struct{})
		go func() {
			defer close(done)
			d.process(t.Context(), msg)
		}()

		// Advance virtual time past the deliverer's sleep so it actually returns,
		// then let process() run to completion.
		synctest.Sleep(settleTimeout * 4)

		require.Empty(t, rq.acks)
		require.Empty(t, rq.kills)
		require.Len(t, rq.nacks, 1, "the post-delivery settle must land on a fresh, unexpired context")
		assert.Equal(t, "receipt-x", rq.nacks[0].receipt)
	})
}

// delayedLeaseQueue holds the reply after the store starts its lease clock.
type delayedLeaseQueue struct {
	statestore.Queue
	delay time.Duration
}

func (q delayedLeaseQueue) Lease(ctx context.Context, name string, n int, duration time.Duration) ([]statestore.LeasedMessage, error) {
	msgs, err := q.Queue.Lease(ctx, name, n, duration)
	synctest.Sleep(q.delay)
	return msgs, err
}

func TestLeaseReplyConsumesDeliveryBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		delay, duration, wantEnd time.Duration
		wantCalls                int32
	}{
		{"function limit", 2 * time.Second, DefaultLeaseDuration, 132 * time.Second, 1},
		{"slow reply", 20 * time.Second, time.Minute, 45 * time.Second, 1},
		{"short lease", 2 * time.Second, 8 * time.Second, 4 * time.Second, 1},
		{"no time left", 46 * time.Second, time.Minute, 46 * time.Second, 0},
		{"expired reply", 65 * time.Second, time.Minute, 65 * time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				q := memQueue(t)
				start := time.Now()
				enqueueEnvelope(t, q, Envelope{
					Version: EnvelopeVersion, Namespace: "ns", Function: "fn",
					EnqueueTime: start, FunctionTimeout: 120,
					Policy: Policy{NoJitter: true, BackoffBase: time.Hour, BackoffCap: time.Hour},
				})
				var calls atomic.Int32
				d := New(Options{
					Queue:  delayedLeaseQueue{Queue: q, delay: tc.delay},
					Logger: logr.Discard(), LeaseDuration: tc.duration,
					Deliverer: delivererFunc(func(ctx context.Context, _ Envelope, _ string, _ int) DeliveryResult {
						calls.Add(1)
						<-ctx.Done()
						return DeliveryResult{Err: ctx.Err()}
					}),
				})
				done := make(chan time.Duration, 1)
				go func() {
					d.pollOnce(t.Context())
					done <- time.Since(start)
				}()
				synctest.Wait()
				synctest.Sleep(tc.duration)
				second, err := q.Lease(t.Context(), DefaultQueue, 1, tc.duration)
				require.NoError(t, err)
				if tc.delay < tc.duration {
					assert.Empty(t, second, "the retry should already be in backoff")
				} else {
					require.Len(t, second, 1)
				}
				assert.Equal(t, tc.wantEnd, <-done)
				assert.Equal(t, tc.wantCalls, calls.Load())
				if tc.delay < tc.duration {
					synctest.Sleep(time.Hour)
					second, err = q.Lease(t.Context(), DefaultQueue, 1, tc.duration)
					require.NoError(t, err)
				}
				require.Len(t, second, 1)
				assert.Equal(t, 2, second[0].Attempts)
				require.NoError(t, q.Ack(t.Context(), second[0].Receipt))
				assert.True(t, drained(t, q))
			})
		})
	}
}

func TestFunctionAttemptLimitAfterLeaseExpiry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		limit, expired int
	}{
		{"one attempt spent", 1, 1},
		{"two attempts spent", 2, 2},
		{"last attempt available", 2, 1},
		{"platform default", 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				q := memQueue(t)
				id := enqueueEnvelope(t, q, Envelope{
					Version: EnvelopeVersion, Namespace: "ns", Function: "fn", EnqueueTime: time.Now(),
					Policy:    Policy{MaxAttempts: tc.limit},
					OnFailure: &Destination{FunctionNamespace: "ns", MQType: MQTypeStatestore, Topic: "failed"},
				})
				// Simulate workers that invoked the function and crashed before settlement.
				var stale string
				for range tc.expired {
					msgs, err := q.Lease(t.Context(), DefaultQueue, 1, time.Minute)
					require.NoError(t, err)
					require.Len(t, msgs, 1)
					stale = msgs[0].Receipt
					synctest.Sleep(time.Minute)
				}
				rec := &publishRecorder{}
				var attempts []int
				d := New(Options{
					Queue: q, Logger: logr.Discard(), PublishTopic: rec.publish,
					Deliverer: delivererFunc(func(_ context.Context, _ Envelope, _ string, attempt int) DeliveryResult {
						attempts = append(attempts, attempt)
						return DeliveryResult{StatusCode: 200}
					}),
				})
				require.Equal(t, 1, d.pollOnce(t.Context()))
				require.ErrorIs(t, q.Ack(t.Context(), stale), statestore.ErrInvalidReceipt)
				if tc.limit == 0 || tc.expired < tc.limit {
					assert.Equal(t, []int{tc.expired + 1}, attempts)
					assert.Empty(t, rec.recorded())
					assert.True(t, drained(t, q))
					return
				}
				require.Empty(t, attempts, "recovery must not invoke the function beyond its limit")
				dead, err := q.DeadLetters(t.Context(), DefaultQueue, statestore.Page{})
				require.NoError(t, err)
				require.Len(t, dead, 1)
				assert.Equal(t, id, dead[0].ID)
				assert.Equal(t, statestore.ReasonLeaseExpired, dead[0].Reason)
				calls := rec.recorded()
				require.Len(t, calls, 1)
				var result ResultEnvelope
				require.NoError(t, json.Unmarshal(calls[0].payload, &result))
				assert.Equal(t, ConditionRetriesExhausted, result.RequestContext.Condition)
				assert.Equal(t, tc.limit, result.RequestContext.Attempts)
				assert.Zero(t, result.ResponseContext.StatusCode)

				count, err := q.Redrive(t.Context(), DefaultQueue, []string{id})
				require.NoError(t, err)
				require.Equal(t, int64(1), count)
				require.Equal(t, 1, d.pollOnce(t.Context()))
				assert.Equal(t, []int{1}, attempts)
				assert.Len(t, rec.recorded(), 1)
				assert.True(t, drained(t, q))
			})
		})
	}
}

func TestRedrivePreservesMaxAge(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := memQueue(t)
		id := enqueueEnvelope(t, q, Envelope{
			Version: EnvelopeVersion, Namespace: "ns", Function: "fn",
			EnqueueTime: time.Now(), Policy: Policy{MaxAge: time.Minute},
		})
		var calls atomic.Int32
		d := New(Options{
			Queue: q, Logger: logr.Discard(),
			Deliverer: delivererFunc(func(context.Context, Envelope, string, int) DeliveryResult {
				calls.Add(1)
				return DeliveryResult{StatusCode: 200}
			}),
		})
		synctest.Sleep(2 * time.Minute)
		require.Equal(t, 1, d.pollOnce(t.Context()))
		count, err := q.Redrive(t.Context(), DefaultQueue, []string{id})
		require.NoError(t, err)
		require.Equal(t, int64(1), count)
		require.Equal(t, 1, d.pollOnce(t.Context()))
		dead, err := q.DeadLetters(t.Context(), DefaultQueue, statestore.Page{})
		require.NoError(t, err)
		require.Len(t, dead, 1)
		assert.Equal(t, ReasonExpired, dead[0].Reason)
		assert.Equal(t, id, dead[0].ID)
		assert.Zero(t, calls.Load())
	})
}
