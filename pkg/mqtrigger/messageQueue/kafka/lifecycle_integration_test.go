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
	case <-first.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("subscription did not stop on leadership loss")
	}
	require.NoError(t, first.Stop())

	// Cancel after assignment but before Sarama starts any claims.
	startup, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	consumerCfg, err := k.consumerConfig()
	require.NoError(t, err)
	group, err := sarama.NewConsumerGroup(k.brokers, string(tr.UID)+"-startup", consumerCfg)
	require.NoError(t, err)
	startupProducer, err := sarama.NewSyncProducer(k.brokers, cfg)
	if err != nil {
		assert.NoError(t, group.Close())
		t.Fatal(err)
	}
	sub, err := k.startSubscription(startup, tr, cancelOnSetupGroup{group, stop}, startupProducer, consumerCfg.Consumer.Group.Rebalance.Timeout)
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
