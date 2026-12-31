// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package statestore

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/statestore"
)

type deliveryReads struct {
	statestore.EventLog
	from []int64
}

func (r *deliveryReads) Read(ctx context.Context, stream string, from int64, limit int) ([]statestore.Event, error) {
	r.from = append(r.from, from)
	return r.EventLog.Read(ctx, stream, from, limit)
}

func (r *deliveryReads) ReadBounded(ctx context.Context, stream string, from int64, limit int, budget int64) ([]statestore.Event, error) {
	r.from = append(r.from, from)
	return statestore.ReadBounded(ctx, r.EventLog, stream, from, limit, budget)
}

type deliveryCommits struct {
	statestore.KVStore
	last      string
	positions []string
	raceTo    string
	cancel    context.CancelFunc
}

func (c *deliveryCommits) Set(ctx context.Context, scope statestore.Scope, key string, value []byte, opts statestore.SetOptions) error {
	c.positions = append(c.positions, string(value))
	if len(c.positions) == 1 && c.raceTo != "" {
		// Another consumer commits while this consumer is delivering the first batch.
		if err := c.KVStore.Set(ctx, scope, key, []byte(c.raceTo), opts); err != nil {
			return err
		}
	}
	err := c.KVStore.Set(ctx, scope, key, value, opts)
	if err == nil && string(value) == c.last {
		c.cancel()
	}
	return err
}

func TestDeliveryPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		raceTo  string
		resume  int
		reads   []int64
		commits []string
	}{
		{"one read and four commits", "", 32, []int64{0}, []string{"32", "64", "96", "97"}},
		{"reload earlier cursor", "16", 16, []int64{0, 16}, []string{"32", "48", "80", "97"}},
		{"reload later cursor", "64", 64, []int64{0, 64}, []string{"32", "96", "97"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fn := &fnEndpoint{}
			srv := httptest.NewServer(http.HandlerFunc(fn.handler))
			defer srv.Close()
			s := newTestProvider(t, srv.URL)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			sub, version := retentionSubscriber(t, s, "reader")
			events := make([]statestore.Event, 97)
			for i := range events {
				events[i].Payload = []byte(strconv.Itoa(i + 1))
			}
			_, err := s.el.Append(ctx, sub.stream, statestore.AppendAny, events)
			require.NoError(t, err)
			reads := &deliveryReads{EventLog: s.el}
			commits := &deliveryCommits{KVStore: s.kv, last: "97", raceTo: tc.raceTo, cancel: cancel}
			s.el, s.kv = reads, commits
			sub.run(ctx, 0, version)
			require.EqualValues(t, 97, sub.committed.Load())
			assert.Equal(t, tc.reads, reads.from)
			assert.Equal(t, tc.commits, commits.positions)
			got := fn.deliveries()
			require.Len(t, got, 32+97-tc.resume)
			for i, delivery := range got {
				want := i + 1
				if i >= 32 {
					want += tc.resume - 32
				}
				assert.Equal(t, strconv.Itoa(want), delivery.Body)
			}
		})
	}
}

type failFirstErrorTopic struct {
	attempts int
}

func (p *failFirstErrorTopic) Publish(context.Context, string, string, string, string, []byte) error {
	p.attempts++
	if p.attempts == 1 {
		return errors.New("error topic temporarily unavailable")
	}
	return nil
}

func TestDeliveryPageBlockedEvent(t *testing.T) {
	t.Parallel()
	fn := &fnEndpoint{failN: 2}
	srv := httptest.NewServer(http.HandlerFunc(fn.handler))
	defer srv.Close()
	s := newTestProvider(t, srv.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sub, version := retentionSubscriber(t, s, "reader")
	sub.trigger.Spec.MaxRetries = 0
	sub.trigger.Spec.ErrorTopic = "errors"
	pub := &failFirstErrorTopic{}
	s.pub = pub
	events := make([]statestore.Event, 33)
	for i := range events {
		events[i].Payload = []byte(strconv.Itoa(i + 1))
	}
	_, err := s.el.Append(ctx, sub.stream, statestore.AppendAny, events)
	require.NoError(t, err)
	commits := &deliveryCommits{KVStore: s.kv, last: "33", cancel: cancel}
	s.kv = commits
	sub.run(ctx, 0, version)
	assert.Equal(t, 2, pub.attempts)
	assert.Equal(t, []string{"32", "33"}, commits.positions)
	got := fn.deliveries()
	require.Len(t, got, 34)
	assert.Equal(t, "1", got[0].Body)
	for i, d := range got[1:] {
		assert.Equal(t, strconv.Itoa(i+1), d.Body)
	}
}

func TestDeliveryPageByteBudget(t *testing.T) {
	t.Parallel()
	fn := &fnEndpoint{}
	srv := httptest.NewServer(http.HandlerFunc(fn.handler))
	defer srv.Close()
	s := newTestProvider(t, srv.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sub, version := retentionSubscriber(t, s, "reader")
	events := []statestore.Event{
		{Payload: make([]byte, deliveryPageBytes/2+1)},
		{Payload: make([]byte, deliveryPageBytes/2)},
		{Payload: make([]byte, deliveryPageBytes+1)},
		{Payload: []byte("last")},
	}
	_, err := s.el.Append(ctx, sub.stream, statestore.AppendAny, events)
	require.NoError(t, err)
	commits := &deliveryCommits{KVStore: s.kv, last: "4", cancel: cancel}
	s.kv = commits
	sub.run(ctx, 0, version)
	assert.Equal(t, []string{"1", "2", "3", "4"}, commits.positions)
	got := fn.deliveries()
	require.Len(t, got, 4)
	for i, d := range got {
		assert.Equal(t, len(events[i].Payload), len(d.Body))
	}
}
