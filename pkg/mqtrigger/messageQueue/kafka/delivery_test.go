// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kafka

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/IBM/sarama"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type deliverySession struct {
	sarama.ConsumerGroupSession
	ctx   context.Context
	marks []int64
}

func (s *deliverySession) Context() context.Context { return s.ctx }
func (s *deliverySession) MarkMessage(m *sarama.ConsumerMessage, _ string) {
	s.marks = append(s.marks, m.Offset)
}

type deliveryClaim struct {
	sarama.ConsumerGroupClaim
	messages chan *sarama.ConsumerMessage
}

func (c deliveryClaim) Topic() string                            { return "in" }
func (c deliveryClaim) Partition() int32                         { return 10 }
func (c deliveryClaim) HighWaterMarkOffset() int64               { return 2 }
func (c deliveryClaim) InitialOffset() int64                     { return 0 }
func (c deliveryClaim) Messages() <-chan *sarama.ConsumerMessage { return c.messages }

type deliveryTransport func(*http.Request) (*http.Response, error)

func (f deliveryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type deliveryProducer struct {
	sarama.SyncProducer
	sent      []*sarama.ProducerMessage
	failFirst bool
}

func (p *deliveryProducer) SendMessage(m *sarama.ProducerMessage) (int32, int64, error) {
	p.sent = append(p.sent, m)
	if p.failFirst && len(p.sent) == 1 {
		return 0, 0, assert.AnError
	}
	return 0, 0, nil
}

func TestDeliveryPrefix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		fail   bool
		topic  string
	}{
		{"response", 200, false, "resp"}, {"error", 500, false, "err"}, {"response failure", 200, true, "resp"}, {"error failure", 500, true, "err"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			session := &deliverySession{ctx: t.Context()}
			claim := deliveryClaim{messages: make(chan *sarama.ConsumerMessage, 2)}
			claim.messages <- &sarama.ConsumerMessage{Offset: 0}
			claim.messages <- &sarama.ConsumerMessage{Offset: 1}
			close(claim.messages)
			producer := &deliveryProducer{failFirst: tc.fail}
			ch := NewMqtConsumerGroupHandler(sarama.V2_0_0_0, logr.Discard(), nameRefTrigger(), producer, "http://router")
			calls := 0
			ch.httpClient = &http.Client{Transport: deliveryTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader("result"))}, nil
			})}
			synctest.Test(t, func(t *testing.T) {
				session.ctx = t.Context()
				require.NoError(t, ch.ConsumeClaim(session, claim))
			})
			assert.Equal(t, []int64{0, 1}, session.marks)
			assert.Equal(t, 2, calls, "retrying the output must not repeat the invocation")
			if tc.fail {
				require.Len(t, producer.sent, 3)
				assert.NotSame(t, producer.sent[0], producer.sent[1])
				assert.Equal(t, producer.sent[0].Value, producer.sent[1].Value)
				assert.Equal(t, producer.sent[0].Headers, producer.sent[1].Headers)
			} else {
				require.Len(t, producer.sent, 2)
			}
			for _, m := range producer.sent {
				assert.Equal(t, tc.topic, m.Topic)
			}
		})
	}
}

func TestDeliveryCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	session := &deliverySession{ctx: ctx}
	claim := deliveryClaim{messages: make(chan *sarama.ConsumerMessage, 1)}
	claim.messages <- &sarama.ConsumerMessage{Offset: 0}
	producer := &deliveryProducer{}
	ch := NewMqtConsumerGroupHandler(sarama.V2_0_0_0, logr.Discard(), nameRefTrigger(), producer, "http://router")
	ch.trigger.Spec.MaxRetries = 3
	attempts := 0
	ch.httpClient = &http.Client{Transport: deliveryTransport(func(r *http.Request) (*http.Response, error) {
		attempts++
		cancel()
		assert.ErrorIs(t, r.Context().Err(), context.Canceled)
		return nil, context.Canceled
	})}
	require.NoError(t, ch.ConsumeClaim(session, claim))
	assert.Empty(t, producer.sent)
	assert.Empty(t, session.marks)
	assert.Equal(t, 1, attempts)
}

func TestRecycleCounterPerRecord(t *testing.T) {
	t.Parallel()
	ch := NewMqtConsumerGroupHandler(sarama.V2_0_0_0, logr.Discard(), nameRefTrigger(), nil, "http://router")
	recycled := &sarama.ConsumerMessage{Headers: []*sarama.RecordHeader{{Key: []byte("RecycleCounter"), Value: []byte("7")}}}
	assert.Equal(t, "8", string(ch.errorHeaders(recycled)[1].Value))
	assert.Equal(t, "1", string(ch.errorHeaders(&sarama.ConsumerMessage{})[1].Value))
}

type stalledProducer struct {
	sarama.SyncProducerContext
	cancel context.CancelFunc
}

func (p stalledProducer) SendMessageContext(ctx context.Context, _ *sarama.ProducerMessage) (int32, int64, error) {
	p.cancel()
	return -1, -1, ctx.Err()
}

func TestRebalanceDuringPublish(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
	}{{"response", 200}, {"error", 500}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			session := &deliverySession{ctx: ctx}
			claim := deliveryClaim{messages: make(chan *sarama.ConsumerMessage, 2)}
			claim.messages <- &sarama.ConsumerMessage{Offset: 1}
			claim.messages <- &sarama.ConsumerMessage{Offset: 2}
			close(claim.messages)
			calls := 0
			ch := NewMqtConsumerGroupHandler(sarama.V2_0_0_0, logr.Discard(), nameRefTrigger(), stalledProducer{cancel: cancel}, "http://router")
			ch.httpClient = &http.Client{Transport: deliveryTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader("result"))}, nil
			})}
			require.NoError(t, ch.ConsumeClaim(session, claim))
			assert.ErrorIs(t, ctx.Err(), context.Canceled)
			assert.Empty(t, session.marks)
			assert.Equal(t, 1, calls)
		})
	}
}

func TestSendMessageCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	require.ErrorIs(t, sendMessage(ctx, stalledProducer{cancel: cancel}, &sarama.ProducerMessage{}), context.Canceled)
}

func TestIncompleteKafkaReply(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body func() io.Reader
	}{
		{"short read", func() io.Reader {
			return io.MultiReader(strings.NewReader("prefix"), iotest.ErrReader(io.ErrUnexpectedEOF))
		}},
		{"overflow", func() io.Reader { return strings.NewReader(strings.Repeat("r", 1<<20+1)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			session := &deliverySession{ctx: t.Context()}
			claim := deliveryClaim{messages: make(chan *sarama.ConsumerMessage, 2)}
			claim.messages <- &sarama.ConsumerMessage{Offset: 0}
			claim.messages <- &sarama.ConsumerMessage{Offset: 1}
			close(claim.messages)
			producer := &deliveryProducer{}
			ch := NewMqtConsumerGroupHandler(sarama.V2_0_0_0, logr.Discard(), nameRefTrigger(), producer, "http://router")
			calls := 0
			ch.httpClient = &http.Client{Transport: deliveryTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(tc.body())}, nil
			})}
			cancelDuringRetry(t, session, func() error { return ch.ConsumeClaim(session, claim) })
			assert.Equal(t, 1, calls)
			assert.Empty(t, session.marks)
			assert.Zero(t, len(producer.sent), "neither a truncated reply nor a function failure should be published")
		})
	}
}

func TestKafkaDrainsUnusedReply(t *testing.T) {
	t.Parallel()
	trigger := nameRefTrigger()
	trigger.Spec.ResponseTopic = ""
	producer := &deliveryProducer{}
	ch := NewMqtConsumerGroupHandler(sarama.V2_0_0_0, logr.Discard(), trigger, producer, "http://router")
	body := strings.NewReader(strings.Repeat("r", (1<<20)+10))
	ch.httpClient = &http.Client{Transport: deliveryTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
	})}
	require.NoError(t, ch.kafkaMsgHandler(t.Context(), &sarama.ConsumerMessage{Value: []byte("hello")}))
	assert.Zero(t, body.Len())
	assert.Empty(t, producer.sent)
}

type freshClaim struct{ deliveryClaim }

func (freshClaim) InitialOffset() int64       { return sarama.OffsetNewest }
func (freshClaim) HighWaterMarkOffset() int64 { return 9 }

type firstSession struct {
	deliverySession
	starts []int64
}

func (s *firstSession) MarkOffset(_ string, _ int32, offset int64, _ string) {
	s.starts = append(s.starts, offset)
}

func TestKafkaFirstOffset(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{true, false} {
		name := "success"
		if fail {
			name = "output failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			session := &firstSession{deliverySession: deliverySession{ctx: t.Context()}}
			claim := freshClaim{deliveryClaim{messages: make(chan *sarama.ConsumerMessage, 2)}}
			claim.messages <- &sarama.ConsumerMessage{Offset: 7}
			claim.messages <- &sarama.ConsumerMessage{Offset: 8}
			close(claim.messages)
			producer := &deliveryProducer{failFirst: fail}
			ch := NewMqtConsumerGroupHandler(sarama.V2_0_0_0, logr.Discard(), nameRefTrigger(), producer, "http://router")
			ch.httpClient = &http.Client{Transport: deliveryTransport(func(*http.Request) (*http.Response, error) {
				assert.Equal(t, []int64{7}, session.starts, "retain the first observed offset before invoking")
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})}
			if fail {
				cancelDuringRetry(t, &session.deliverySession, func() error { return ch.ConsumeClaim(session, claim) })
				assert.Empty(t, session.marks)
				assert.Len(t, producer.sent, 1)
			} else {
				require.NoError(t, ch.ConsumeClaim(session, claim))
				assert.Equal(t, []int64{7, 8}, session.marks)
			}
			assert.Equal(t, []int64{7}, session.starts)
		})
	}
}

func cancelDuringRetry(t *testing.T, session *deliverySession, consume func() error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		session.ctx = ctx
		done := make(chan error, 1)
		go func() { done <- consume() }()
		synctest.Wait()
		assert.Empty(t, done, "failure must keep this claim open")
		cancel()
		require.NoError(t, <-done)
	})
}

func TestKafkaRetryBackoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var delays []time.Duration
		last := time.Now()
		err := retryDelivery(t.Context(), logr.Discard(), func() error {
			delays = append(delays, time.Since(last))
			last = time.Now()
			if len(delays) == 9 {
				return nil
			}
			return assert.AnError
		})
		require.NoError(t, err)
		require.Len(t, delays, 9)
		assert.Zero(t, delays[0])
		for i, delay := range delays[1:] {
			base := min((500*time.Millisecond)<<i, 30*time.Second)
			assert.GreaterOrEqual(t, delay, base)
			assert.LessOrEqual(t, delay, base+base/5)
		}
	})
}
