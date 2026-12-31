// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mqpub

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/statestore"
)

type admissionLog struct {
	statestore.EventLog
	heads, appends     int
	failProbe, loseAck bool
}

func (l *admissionLog) Head(ctx context.Context, stream string) (int64, error) {
	l.heads++
	if l.heads == 2 && l.failProbe {
		return 0, errors.New("probe failed")
	}
	return l.EventLog.Head(ctx, stream)
}

func (l *admissionLog) Append(ctx context.Context, stream string, seq int64, events []statestore.Event) (int64, error) {
	l.appends++
	head, err := l.EventLog.Append(ctx, stream, seq, events)
	if err == nil && l.loseAck {
		return 0, errors.New("lost append response")
	}
	return head, err
}

func TestTopicAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                             string
		trim, cancel, failProbe, loseAck bool
		wantErr                          string
		heads, appends                   int
	}{
		{name: "capacity released", trim: true, heads: 2, appends: 1},
		{name: "still full", wantErr: "backlog cap", heads: 2},
		{name: "caller gone", cancel: true, wantErr: "context canceled", heads: 1},
		{name: "store unavailable", failProbe: true, wantErr: "probe failed", heads: 2},
		{name: "lost acknowledgment", trim: true, loseAck: true, wantErr: "lost append response", heads: 2, appends: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				stream := StreamForTopic("ns", "orders")
				el := memEventLog(t)
				_, err := el.Append(ctx, stream, statestore.AppendAny, []statestore.Event{{Payload: []byte("prior")}})
				require.NoError(t, err)
				log := &admissionLog{EventLog: el, failProbe: tc.failProbe, loseAck: tc.loseAck}
				p := &statestorePublisher{el: log, maxBacklog: 1, rechecks: make(chan struct{}, 1)}
				start := time.Now()
				done := make(chan error, 1)
				go func() { done <- p.Publish(ctx, "ns", fv1.MessageQueueTypeStatestore, "orders", "", []byte("new")) }()
				synctest.Wait()
				require.Len(t, p.rechecks, 1)
				if tc.trim {
					require.NoError(t, el.Trim(ctx, stream, 2))
				}
				if tc.cancel {
					cancel()
				}
				err = <-done
				if tc.wantErr != "" {
					require.ErrorContains(t, err, tc.wantErr)
				} else {
					require.NoError(t, err)
				}
				if tc.cancel {
					assert.Zero(t, time.Since(start))
				} else {
					assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
					assert.LessOrEqual(t, time.Since(start), 125*time.Millisecond)
				}
				assert.Empty(t, p.rechecks)
				assert.Equal(t, tc.heads, log.heads)
				assert.Equal(t, tc.appends, log.appends)
				head, err := el.Head(t.Context(), stream)
				require.NoError(t, err)
				assert.EqualValues(t, 1+tc.appends, head)
			})
		})
	}
}

func TestAdmissionWaitLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		el := memEventLog(t)
		stream := StreamForTopic("ns", "orders")
		_, err := el.Append(t.Context(), stream, statestore.AppendAny, make([]statestore.Event, DefaultMaxTopicBacklog))
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		api := NewHTTPStatestorePublisher(el)
		publish := func(p TopicPublisher, ns string) error {
			return p.Publish(ctx, ns, fv1.MessageQueueTypeStatestore, "orders", "", []byte("x"))
		}
		done := make(chan error, 64)
		for range 64 {
			go func() { done <- publish(api, "ns") }()
		}
		synctest.Wait()
		start := time.Now()
		assert.ErrorIs(t, publish(api, "ns"), ErrTopicBacklogCap)
		assert.NoError(t, publish(api, "other"))
		assert.ErrorIs(t, publish(NewStatestorePublisher(el), "ns"), ErrTopicBacklogCap)
		assert.Zero(t, time.Since(start))
		cancel()
		for range 64 {
			assert.ErrorIs(t, <-done, context.Canceled)
		}
	})
}
