// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package kafka

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
)

// TestKafkaLiveLifecycle uses a disposable broker that permits topic creation.
// Publish immediately after Subscribe. Waiting or resending would hide a
// partition that starts at OffsetNewest after the caller sees readiness.
func TestKafkaLiveLifecycle(t *testing.T) {
	broker := os.Getenv("FISSION_KAFKA_TEST_BROKER")
	if broker == "" {
		t.Skip("set FISSION_KAFKA_TEST_BROKER to a disposable Kafka broker")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	tr := nameRefTrigger()
	tr.Spec.Topic = fmt.Sprintf("fission-lifecycle-%d", time.Now().UnixNano())
	tr.UID = types.UID(tr.Spec.Topic)
	tr.Spec.ResponseTopic, tr.Spec.ErrorTopic = "", ""
	var mu sync.Mutex
	received := make(map[string]bool)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		received[string(body)] = true
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	k := Kafka{brokers: []string{broker}, version: sarama.V3_6_0_0, logger: logr.Discard(), routerUrl: server.URL}
	cfg, err := k.producerConfig()
	require.NoError(t, err)
	cfg.Producer.Partitioner = sarama.NewManualPartitioner
	admin, err := sarama.NewClusterAdmin(k.brokers, cfg)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close()) }()
	const partitions = 4
	require.NoError(t, admin.CreateTopic(tr.Spec.Topic, &sarama.TopicDetail{
		NumPartitions: partitions, ReplicationFactor: 1,
	}, false))
	defer func() { assert.NoError(t, admin.DeleteTopic(tr.Spec.Topic)) }()
	producer, err := sarama.NewSyncProducer(k.brokers, cfg)
	require.NoError(t, err)
	defer func() { assert.NoError(t, producer.Close()) }()
	send := func(stage string) {
		t.Helper()
		msgs := make([]*sarama.ProducerMessage, partitions)
		for i := range msgs {
			msgs[i] = &sarama.ProducerMessage{Topic: tr.Spec.Topic, Partition: int32(i),
				Value: sarama.StringEncoder(fmt.Sprintf("%s-%d", stage, i))}
		}
		require.NoError(t, producer.SendMessages(msgs))
	}
	check := func(stage string) {
		t.Helper()
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			for i := range partitions {
				if !received[fmt.Sprintf("%s-%d", stage, i)] {
					return false
				}
			}
			return true
		}, 8*time.Second, 20*time.Millisecond, "all partitions must deliver after %s", stage)
	}
	send("before")
	first, err := k.Subscribe(ctx, tr)
	require.NoError(t, err)
	defer func() { assert.NoError(t, first.Stop()) }()
	// No post-subscription record has arrived. A process failure here
	// must leave a durable position on every partition.
	offsets, err := admin.ListConsumerGroupOffsets(string(tr.UID), map[string][]int32{tr.Spec.Topic: {0, 1, 2, 3}})
	require.NoError(t, err)
	for i := range partitions {
		block := offsets.GetBlock(tr.Spec.Topic, int32(i))
		require.NotNil(t, block)
		require.Equal(t, sarama.ErrNoError, block.Err)
		assert.EqualValues(t, 1, block.Offset, "partition %d at readiness", i)
	}
	require.NoError(t, first.Stop())
	send("offline")
	restarted, err := k.Subscribe(ctx, tr)
	require.NoError(t, err)
	defer func() { assert.NoError(t, restarted.Stop()) }()
	check("offline")
	mu.Lock()
	for i := range partitions {
		assert.False(t, received[fmt.Sprintf("before-%d", i)], "historical event on partition %d", i)
	}
	mu.Unlock()
	send("startup")
	check("startup")
	second, err := k.Subscribe(ctx, tr)
	require.NoError(t, err)
	defer func() { assert.NoError(t, second.Stop()) }()
	send("joined")
	check("joined")
	require.NoError(t, second.Stop())
	send("left")
	check("left")
	cancel()
	select {
	case <-restarted.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("subscription did not stop on leadership loss")
	}
	require.NoError(t, restarted.Stop())

	// Cancel after assignment but before Sarama starts any claims.
	startup, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	consumerCfg, err := k.consumerConfig()
	require.NoError(t, err)
	client, err := sarama.NewClient(k.brokers, consumerCfg)
	require.NoError(t, err)
	tr.UID += "-startup"
	raw, err := sarama.NewConsumerGroupFromClient(string(tr.UID), client)
	if err != nil {
		assert.NoError(t, client.Close())
		t.Fatal(err)
	}
	group := subscriptionGroup{ConsumerGroup: cancelOnSetupGroup{raw, stop}, client: client}
	startupProducer, err := sarama.NewSyncProducer(k.brokers, cfg)
	if err != nil {
		assert.NoError(t, group.Close())
		t.Fatal(err)
	}
	sub, err := k.startSubscription(startup, tr, group, startupProducer, consumerCfg.Consumer.Group.Rebalance.Timeout)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, sub)
}

type cancelOnSetupGroup struct {
	sarama.ConsumerGroup
	cancel context.CancelFunc
}

func (g cancelOnSetupGroup) Consume(ctx context.Context, topics []string, handler sarama.ConsumerGroupHandler) error {
	return g.ConsumerGroup.Consume(ctx, topics, cancelOnSetupHandler{handler, g.cancel})
}

type cancelOnSetupHandler struct {
	sarama.ConsumerGroupHandler
	cancel context.CancelFunc
}

func (h cancelOnSetupHandler) Setup(session sarama.ConsumerGroupSession) error {
	err := h.ConsumerGroupHandler.Setup(session)
	h.cancel()
	return err
}

// Hold an invocation on partition 1 open while partition 0 receives a
// short response. Retrying that record must not cancel the other invocation.
func TestKafkaLiveFirstReply(t *testing.T) {
	broker := os.Getenv("FISSION_KAFKA_TEST_BROKER")
	if broker == "" {
		t.Skip("set FISSION_KAFKA_TEST_BROKER to a disposable Kafka broker")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	tr := nameRefTrigger()
	tr.Spec.Topic = fmt.Sprintf("fission-replay-%d", time.Now().UnixNano())
	tr.UID = types.UID(tr.Spec.Topic)
	tr.Spec.ResponseTopic = tr.Spec.Topic + "-reply"
	tr.Spec.ErrorTopic = tr.Spec.Topic + "-error"
	var calls, healthyCalls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		if r.URL.Path == "/other" {
			t.Error("followed redirect")
			return
		}
		if string(body) == "healthy" {
			if healthyCalls.Add(1) == 1 {
				close(entered)
			}
			select {
			case <-release:
				_, _ = io.WriteString(w, "healthy")
			case <-r.Context().Done():
				t.Error("failed reply interrupted the healthy partition")
			}
			return
		}
		if string(body) == "second" {
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			return
		}
		assert.Equal(t, "first", string(body))
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", "12")
			_, _ = io.WriteString(w, "short")
			return
		}
		_, _ = io.WriteString(w, "complete")
	}))
	defer server.Close()
	k := Kafka{brokers: []string{broker}, version: sarama.V3_6_0_0, logger: logr.Discard(), routerUrl: server.URL}
	cfg, err := k.producerConfig()
	require.NoError(t, err)
	cfg.Producer.Partitioner = sarama.NewManualPartitioner
	admin, err := sarama.NewClusterAdmin(k.brokers, cfg)
	require.NoError(t, err)
	defer func() { assert.NoError(t, admin.Close()) }()
	for _, topic := range []string{tr.Spec.Topic, tr.Spec.ResponseTopic, tr.Spec.ErrorTopic} {
		partitions := int32(1)
		if topic == tr.Spec.Topic {
			partitions = 2
		}
		require.NoError(t, admin.CreateTopic(topic, &sarama.TopicDetail{NumPartitions: partitions, ReplicationFactor: 1}, false))
		defer func() { assert.NoError(t, admin.DeleteTopic(topic)) }()
	}
	producer, err := sarama.NewSyncProducer(k.brokers, cfg)
	require.NoError(t, err)
	defer func() { assert.NoError(t, producer.Close()) }()
	send := func(partition int32, value string) {
		t.Helper()
		_, _, err := producer.SendMessage(&sarama.ProducerMessage{Topic: tr.Spec.Topic, Partition: partition, Value: sarama.StringEncoder(value)})
		require.NoError(t, err)
	}
	send(0, "historical")
	sub, err := k.Subscribe(ctx, tr)
	require.NoError(t, err)
	defer func() { assert.NoError(t, sub.Stop()) }()
	send(1, "healthy")
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("healthy partition did not start")
	}
	send(0, "first")
	require.Eventually(t, func() bool { return calls.Load() >= 2 }, 15*time.Second, 50*time.Millisecond, "first message must replay after a short reply")
	consumer, err := sarama.NewConsumer(k.brokers, cfg)
	require.NoError(t, err)
	defer func() { assert.NoError(t, consumer.Close()) }()
	read := func(topic string) string {
		t.Helper()
		replies, err := consumer.ConsumePartition(topic, 0, sarama.OffsetOldest)
		require.NoError(t, err)
		defer func() { assert.NoError(t, replies.Close()) }()
		select {
		case reply := <-replies.Messages():
			require.NotNil(t, reply)
			return string(reply.Value)
		case <-ctx.Done():
			t.Fatalf("no reply on %s", topic)
			return ""
		}
	}
	assert.Equal(t, "complete", read(tr.Spec.ResponseTopic))
	close(release)
	send(0, "second")
	assert.Contains(t, read(tr.Spec.ErrorTopic), "307")
	// Offset zero predates the subscription. Both subsequent records
	// must settle through their respective output topics.
	require.Eventually(t, func() bool {
		offsets, err := admin.ListConsumerGroupOffsets(string(tr.UID), map[string][]int32{tr.Spec.Topic: {0, 1}})
		if err != nil {
			return false
		}
		block := offsets.GetBlock(tr.Spec.Topic, 0)
		other := offsets.GetBlock(tr.Spec.Topic, 1)
		return block != nil && block.Err == sarama.ErrNoError && block.Offset == 3 &&
			other != nil && other.Err == sarama.ErrNoError && other.Offset == 1
	}, 10*time.Second, 200*time.Millisecond, "expected committed next offsets 3 and 1")
	assert.EqualValues(t, 1, healthyCalls.Load())
}
