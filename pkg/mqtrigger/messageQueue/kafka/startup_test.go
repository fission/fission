// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kafka

import (
	"context"
	"testing"

	"github.com/IBM/sarama"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type startupSession struct {
	assignedSession
	marked  map[int32]int64
	commits int
}

func (s *startupSession) MarkOffset(_ string, partition int32, offset int64, _ string) {
	s.marked[partition] = offset
}

func (s *startupSession) Commit() { s.commits++ }

type startupSource struct {
	before, after *sarama.OffsetFetchResponse
	fetches       int
	lookups       []int32
}

func (s *startupSource) fetch(map[string][]int32) (*sarama.OffsetFetchResponse, error) {
	s.fetches++
	if s.fetches == 1 {
		return s.before, nil
	}
	if s.after == nil {
		return nil, sarama.ErrOffsetNotAvailable
	}
	return s.after, nil
}

func (s *startupSource) newest(_ string, partition int32) (int64, error) {
	s.lookups = append(s.lookups, partition)
	return int64(partition) - 10, nil
}

func startupResponse(offsets ...int64) *sarama.OffsetFetchResponse {
	r := &sarama.OffsetFetchResponse{}
	for i, offset := range offsets {
		r.AddBlock("in", int32(10+i), &sarama.OffsetFetchResponseBlock{Offset: offset})
	}
	return r
}

func TestKafkaPinStartingOffsets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		before, after *sarama.OffsetFetchResponse
		lookups       []int32
		marked        map[int32]int64
		fail          bool
	}{
		{"preserve backlog", startupResponse(0, 7), nil, nil, nil, false},
		{"new partition", startupResponse(0, -1), startupResponse(0, 1), []int32{11}, map[int32]int64{11: 1}, false},
		{"empty partition", startupResponse(-1, 2), startupResponse(0, 2), []int32{10}, map[int32]int64{10: 0}, false},
		{"partial commit", startupResponse(-1, -1), startupResponse(0, -1), []int32{10, 11}, map[int32]int64{10: 0, 11: 1}, true},
		{"missing result", startupResponse(-1), nil, []int32{10}, nil, true},
		{"failed readback", startupResponse(0, -1), nil, []int32{11}, map[int32]int64{11: 1}, true},
		{"wrong offset", startupResponse(0, -1), startupResponse(0, 2), []int32{11}, map[int32]int64{11: 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := &startupSource{before: tc.before, after: tc.after}
			session := &startupSession{assignedSession: assignedSession{ctx: t.Context()}, marked: make(map[int32]int64)}
			ch := NewMqtConsumerGroupHandler(sarama.V3_6_0_0, logr.Discard(), nameRefTrigger(), nil, "http://router")
			ch.offsets = source
			err := ch.Setup(session)
			defer func() { assert.NoError(t, ch.Cleanup(session)) }()
			if tc.fail {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.lookups, source.lookups)
			if tc.marked == nil {
				assert.Empty(t, session.marked)
				assert.Zero(t, session.commits)
				assert.Equal(t, 1, source.fetches)
			} else {
				assert.Equal(t, tc.marked, session.marked)
				assert.Equal(t, 1, session.commits)
				assert.Equal(t, 2, source.fetches)
			}
			select {
			case <-ch.ready:
				t.Fatal("setup alone must not signal readiness with assigned partitions")
			default:
			}
		})
	}
}

func TestKafkaPinCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	session := &startupSession{assignedSession: assignedSession{ctx: ctx}}
	source := &startupSource{before: startupResponse(-1, -1)}
	require.ErrorIs(t, pinStartingOffsets(session, source), context.Canceled)
	assert.Empty(t, source.lookups)
	assert.Zero(t, session.commits)
}
