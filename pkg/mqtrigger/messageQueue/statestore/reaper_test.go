// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package statestore

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/mqtrigger/mqpub"
	"github.com/fission/fission/pkg/statestore"
)

func retentionSubscriber(t *testing.T, s *Statestore, name string) (*subscription, int64) {
	t.Helper()
	tr := testTrigger(name, "orders", nil)
	tr.UID = types.UID(name)
	sub := newSubscription(s, tr)
	cursor, version, err := sub.loadOrInitCursor(t.Context())
	require.NoError(t, err)
	sub.committed.Store(cursor)
	sub.started.Store(true)
	s.subs.add(sub)
	return sub, version
}

func TestProgressReleasesCapacity(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newTestProvider(t, "http://unused")
		fast, vf := retentionSubscriber(t, s, "fast")
		slow, vs := retentionSubscriber(t, s, "slow")
		const cap = mqpub.DefaultMaxTopicBacklog
		_, err := s.el.Append(t.Context(), fast.stream, statestore.AppendAny, make([]statestore.Event, cap))
		require.NoError(t, err)
		publishOne := func() error {
			return s.pub.Publish(t.Context(), "ns", fv1.MessageQueueTypeStatestore, "orders", "text/plain", []byte("x"))
		}
		require.ErrorIs(t, publishOne(), mqpub.ErrTopicBacklogCap)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := 0
		done := make(chan error, 1)
		go func() {
			done <- s.RunRetention(ctx, func(context.Context) ([]fv1.MessageQueueTrigger, error) {
				calls++
				return []fv1.MessageQueueTrigger{*fast.trigger, *slow.trigger}, nil
			})
		}()
		synctest.Wait()
		// Even with an aggressive size backstop, a progress sweep must
		// respect the idle sibling that did not request a sweep.
		s.reaperMaxEvents = 1
		fast.commit(ctx, cap, vf)
		synctest.Sleep(5 * time.Second)
		require.ErrorIs(t, publishOne(), mqpub.ErrTopicBacklogCap)
		slow.commit(ctx, 1, vs)
		synctest.Sleep(5 * time.Second)
		require.NoError(t, publishOne())
		require.ErrorIs(t, publishOne(), mqpub.ErrTopicBacklogCap)
		synctest.Sleep(5 * time.Second)
		assert.Equal(t, 2, calls, "idle ticks need no cache list")
		cancel()
		require.NoError(t, <-done)
	})
}

func TestRetentionRequiresRegisteredCursor(t *testing.T) {
	t.Parallel()
	s := newTestProvider(t, "http://unused")
	sub, version := retentionSubscriber(t, s, "old")
	publish(t, s, "orders", "", "one")
	sub.commit(t.Context(), 1, version)
	next := sub.trigger.DeepCopy()
	next.UID = "replacement"
	registered := []fv1.MessageQueueTrigger{*next}
	s.reapTick(t.Context(), registered, s.subs.changedStreams())
	s.reapTick(t.Context(), registered, nil)
	events, err := s.el.Read(t.Context(), sub.stream, 0, 1)
	require.NoError(t, err)
	require.Len(t, events, 1, "a predecessor cannot establish its replacement's cursor")
}

func TestRetentionRetriesFailedList(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newTestProvider(t, "http://unused")
		sub, version := retentionSubscriber(t, s, "one")
		publish(t, s, "orders", "", "one")
		sub.commit(t.Context(), 1, version)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first := true
		go func() {
			_ = s.RunRetention(ctx, func(context.Context) ([]fv1.MessageQueueTrigger, error) {
				if first {
					first = false
					return nil, errors.New("cache unavailable")
				}
				return []fv1.MessageQueueTrigger{*sub.trigger}, nil
			})
		}()
		synctest.Wait()
		synctest.Sleep(progressInterval)
		events, err := s.el.Read(t.Context(), sub.stream, 0, 1)
		require.NoError(t, err)
		require.Len(t, events, 1)
		synctest.Sleep(reaperInterval)
		events, err = s.el.Read(t.Context(), sub.stream, 0, 1)
		require.NoError(t, err)
		assert.Empty(t, events)
	})
}
