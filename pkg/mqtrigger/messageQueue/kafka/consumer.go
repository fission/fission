// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kafka

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IBM/sarama"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/util/wait"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/mqtrigger"
	"github.com/fission/fission/pkg/mqtrigger/messageQueue"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/httpx"
)

// kafkaIdleConnsPerHost sizes the idle connection pool to the single
// router-internal host. ConsumeClaim runs one invocation goroutine per partition,
// so the pool must exceed http.DefaultTransport's 2 idle conns/host; 64 covers
// typical partition counts (the pool only retains what concurrency actually uses).
const kafkaIdleConnsPerHost = 64

// kafkaTransport is the process-wide pooled transport shared by every Kafka
// trigger's HTTP client — ONE connection pool to the single router-internal
// host. Built once (not per trigger) so an mqtrigger pod hosting many triggers
// keeps a bounded idle-conn footprint and reuses connections across triggers;
// the per-trigger HMAC signer wraps it without forking the pool.
var kafkaTransport = httpx.PooledTransport(kafkaIdleConnsPerHost)

func newKafkaHTTPClient() *http.Client {
	return messageQueue.NewDeliveryClient(kafkaTransport)
}

type MqtConsumerGroupHandler struct {
	version        sarama.KafkaVersion
	logger         logr.Logger
	trigger        *fv1.MessageQueueTrigger
	fissionHeaders map[string]string
	producer       sarama.SyncProducer
	fnUrl          string
	ready          chan struct{}
	signalReady    func()
	pendingClaims  *atomic.Int64
	offsets        offsetSource
	// httpClient invokes the function via the router. It signs each
	// request when FISSION_INTERNAL_AUTH_SECRET is set, so the
	// router's internal-listener HMAC verifier accepts it.
	httpClient *http.Client
}

func NewMqtConsumerGroupHandler(version sarama.KafkaVersion,
	logger logr.Logger,
	trigger *fv1.MessageQueueTrigger,
	producer sarama.SyncProducer,
	routerUrl string) MqtConsumerGroupHandler {
	ready := make(chan struct{})
	ch := MqtConsumerGroupHandler{
		version:       version,
		logger:        logger,
		trigger:       trigger,
		producer:      producer,
		ready:         ready,
		pendingClaims: new(atomic.Int64),
		signalReady:   sync.OnceFunc(func() { close(ready) }),
		httpClient:    newKafkaHTTPClient(),
	}
	// Generate the Headers
	ch.fissionHeaders = map[string]string{
		"X-Fission-MQTrigger-Topic":      ch.trigger.Spec.Topic,
		"X-Fission-MQTrigger-RespTopic":  ch.trigger.Spec.ResponseTopic,
		"X-Fission-MQTrigger-ErrorTopic": ch.trigger.Spec.ErrorTopic,
		"Content-Type":                   ch.trigger.Spec.ContentType,
	}
	// RFC-0025: append the alias/version suffix when the reference carries
	// one; resolution stays entirely router-side. Precomputed once here (not
	// per-delivery) since resolution happens per-request on the router side
	// regardless of when the publisher built the URL string.
	ch.fnUrl = routerUrl + "/" + strings.TrimPrefix(utils.UrlForFunctionReference(ch.trigger.Spec.FunctionReference, ch.trigger.Namespace), "/")
	ch.logger.V(1).Info("function HTTP URL", "url", ch.fnUrl)
	return ch
}

// Setup implemented to satisfy the sarama.ConsumerGroupHandler interface
func (ch MqtConsumerGroupHandler) Setup(session sarama.ConsumerGroupSession) error {
	mqtrigger.SetTriggerStatus(ch.trigger.Name, ch.trigger.Namespace)
	mqtrigger.IncreaseInprocessCount()
	ch.logger.WithValues(
		"trigger", ch.trigger.ObjectMeta.Name,
		"topic", ch.trigger.Spec.Topic,
		"memberID", session.MemberID(),
		"generationID", session.GenerationID(),
		"claims", fmt.Sprintf("%v", session.Claims()),
	).Info("consumer group session setup")
	// Pin missing offsets before Sarama starts reading. Continue to
	// wait for every assigned partition to open before readiness. Sarama
	// starts one ConsumeClaim per assignment and joins them before the
	// next session. An idle group member has no claims to wait for.
	var pending int64
	for _, partitions := range session.Claims() {
		pending += int64(len(partitions))
	}
	ch.pendingClaims.Store(pending)
	if pending == 0 {
		ch.signalReady()
		return nil
	}
	if ch.offsets != nil {
		return pinStartingOffsets(session, ch.offsets)
	}
	return nil
}

// Cleanup implemented to satisfy the sarama.ConsumerGroupHandler interface
func (ch MqtConsumerGroupHandler) Cleanup(session sarama.ConsumerGroupSession) error {
	mqtrigger.ResetTriggerStatus(ch.trigger.Name, ch.trigger.Namespace)
	mqtrigger.DecreaseInprocessCount()
	ch.logger.WithValues(
		"trigger", ch.trigger.ObjectMeta.Name,
		"topic", ch.trigger.Spec.Topic,
		"memberID", session.MemberID(),
		"generationID", session.GenerationID(),
		"claims", fmt.Sprintf("%v", session.Claims()),
	).Info("consumer group session cleanup")
	return nil
}

// ConsumeClaims implemented to satisfy the sarama.ConsumerGroupHandler interface
func (ch MqtConsumerGroupHandler) ConsumeClaim(session sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {

	trigger := ch.trigger.Name
	triggerNamespace := ch.trigger.Namespace
	topic := claim.Topic()
	partition := strconv.FormatInt(int64(claim.Partition()), 10)
	// The value receiver keeps these log fields local to this claim.
	ch.logger = ch.logger.WithValues("trigger", trigger, "namespace", triggerNamespace, "topic", topic, "partition", partition)
	ctx := session.Context()
	if ch.pendingClaims.Add(-1) == 0 {
		ch.signalReady()
	}

	// A fresh claim reports OffsetNewest (-1), not the resolved start.
	// Its current high-water mark may already include new messages.
	start := claim.InitialOffset()
	fresh := start == sarama.OffsetNewest
	if fresh {
		mqtrigger.SetMessageLagCount(trigger, triggerNamespace, topic, partition, 0)
	} else {
		mqtrigger.SetMessageLagCount(trigger, triggerNamespace, topic, partition, claim.HighWaterMarkOffset()-start)
	}

	// Do not move the code below to a goroutine.
	// The `ConsumeClaim` itself is called within a goroutine
	for {
		select {
		case msg, ok := <-claim.Messages():
			if !ok || ctx.Err() != nil {
				return nil
			}
			if msg == nil {
				continue
			}
			if fresh {
				// Give session release a concrete next offset even if the
				// first invocation fails. Marking the record itself keeps it
				// pending. Only MarkMessage below advances past it.
				session.MarkOffset(topic, claim.Partition(), msg.Offset, "")
				mqtrigger.SetMessageLagCount(trigger, triggerNamespace, topic, partition, claim.HighWaterMarkOffset()-msg.Offset)
				fresh = false
			}
			// Returning an error ends the entire Sarama session, including
			// unrelated partitions. Keep this claim on the same record until
			// its required output is complete or the session is canceled.
			err := retryDelivery(ctx, ch.logger, func() error {
				return ch.kafkaMsgHandler(ctx, msg)
			})
			if err != nil || ctx.Err() != nil {
				return nil
			}
			session.MarkMessage(msg, "")
			mqtrigger.IncreaseMessageCount(trigger, triggerNamespace)
			mqtrigger.SetMessageLagCount(trigger, triggerNamespace, topic, partition,
				claim.HighWaterMarkOffset()-msg.Offset-1)

		// Should return when `session.Context()` is done.
		case <-ctx.Done():
			return nil
		}
	}
}

// RecycleCounter belongs to the record. Unrelated failures on other
// partitions must not share a counter or retain response bodies as keys.
func (ch *MqtConsumerGroupHandler) errorHeaders(msg *sarama.ConsumerMessage) []sarama.RecordHeader {
	if !ch.version.IsAtLeast(sarama.V0_11_0_0) {
		return nil
	}
	count := uint64(0)
	for _, h := range msg.Headers {
		if h != nil && string(h.Key) == "RecycleCounter" {
			if n, err := strconv.ParseUint(string(h.Value), 10, 63); err == nil {
				count = n
			}
		}
	}
	return []sarama.RecordHeader{
		{Key: []byte("MessageSource"), Value: []byte(ch.trigger.Spec.Topic)},
		{Key: []byte("RecycleCounter"), Value: []byte(strconv.FormatUint(count+1, 10))},
	}
}

func (ch *MqtConsumerGroupHandler) kafkaMsgHandler(ctx context.Context, msg *sarama.ConsumerMessage) error {
	report := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errorHandler(ctx, ch.logger, ch.trigger, ch.producer, ch.fnUrl, err, ch.errorHeaders(msg))
	}
	value := string(msg.Value)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ch.fnUrl, strings.NewReader(value))
	if err != nil {
		return report(err)
	}
	// Set the headers came from Kafka record
	// Using Header.Add() as msg.Headers may have keys with more than one value
	if ch.version.IsAtLeast(sarama.V0_11_0_0) {
		for _, h := range msg.Headers {
			if h != nil {
				req.Header.Add(string(h.Key), string(h.Value))
			}
		}
	} else {
		ch.logger.Error(nil, "headers are not supported by current Kafka version, needs v0.11+: no record headers to add in HTTP request",
			"current_version", ch.version)
	}

	for k, v := range ch.fissionHeaders {
		req.Header.Set(k, v)
	}

	// Clone the request per attempt. A transport can still be closing
	// the previous body when Do returns.
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		attemptReq := req.Clone(ctx)
		attemptReq.Body, err = req.GetBody()
		if err != nil {
			return report(err)
		}
		resp, err := ch.httpClient.Do(attemptReq)
		if err != nil {
			if attempt >= ch.trigger.Spec.MaxRetries {
				return report(fmt.Errorf("request exceed retries: %v", ch.trigger.Spec.MaxRetries))
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			if attempt >= ch.trigger.Spec.MaxRetries {
				return report(fmt.Errorf("request returned failure: %v", resp.StatusCode))
			}
			continue
		}
		if ch.trigger.Spec.ResponseTopic == "" {
			// Preserve read-error handling without buffering an unused reply.
			_, err := io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				return report(fmt.Errorf("reading function response: %w", err))
			}
			return ctx.Err()
		}
		body, err := messageQueue.ReadTopicResponse(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			// A function succeeded but its required output is incomplete.
			// Only a new invocation can supply the missing body.
			return fmt.Errorf("response for topic %s: %w", ch.trigger.Spec.ResponseTopic, err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ch.publishResponse(ctx, resp.Header, body)
	}
}

func (ch *MqtConsumerGroupHandler) publishResponse(ctx context.Context, headers http.Header, body []byte) error {
	// Generate Kafka record headers
	var kafkaRecordHeaders []sarama.RecordHeader
	if ch.version.IsAtLeast(sarama.V0_11_0_0) {
		for k, v := range headers {
			// One key may have multiple values
			for _, v := range v {
				kafkaRecordHeaders = append(kafkaRecordHeaders, sarama.RecordHeader{Key: []byte(k), Value: []byte(v)})
			}
		}
	} else {
		ch.logger.Error(nil, "headers are not supported by current Kafka version, needs v0.11+: no record headers to add in HTTP request",
			"current_version", ch.version)
	}

	return sendOutput(ctx, ch.logger, ch.producer, sarama.ProducerMessage{
		Topic:   ch.trigger.Spec.ResponseTopic,
		Value:   sarama.StringEncoder(body),
		Headers: kafkaRecordHeaders,
	})
}

func errorHandler(ctx context.Context, logger logr.Logger, trigger *fv1.MessageQueueTrigger, producer sarama.SyncProducer, funcUrl string, err error, errorTopicHeaders []sarama.RecordHeader) error {
	if len(trigger.Spec.ErrorTopic) > 0 {
		return sendOutput(ctx, logger, producer, sarama.ProducerMessage{
			Topic:   trigger.Spec.ErrorTopic,
			Value:   sarama.StringEncoder(err.Error()),
			Headers: errorTopicHeaders,
		})
	}
	// Preserve the terminal drop policy when no error topic is configured.
	logger.Error(err, "function failed and no error topic is configured", "trigger", trigger.Name, "function_url", funcUrl)
	return nil
}

// sendOutput retains a complete result across send failures. Each attempt
// needs a fresh message because Sarama sets producer state on the message.
func sendOutput(ctx context.Context, logger logr.Logger, producer sarama.SyncProducer, output sarama.ProducerMessage) error {
	return retryDelivery(ctx, logger, func() error {
		msg := output
		if err := sendMessage(ctx, producer, &msg); err != nil {
			return fmt.Errorf("publish to %s: %w", output.Topic, err)
		}
		return nil
	})
}

// retryDelivery applies only to unsettled outputs. MaxRetries still
// controls ordinary function failures before the error topic is used.
func retryDelivery(ctx context.Context, logger logr.Logger, attempt func() error) error {
	backoff := wait.Backoff{Duration: 500 * time.Millisecond, Factor: 2, Steps: 6, Cap: 30 * time.Second, Jitter: 0.2}
	for ctx.Err() == nil {
		err := attempt()
		if err == nil || ctx.Err() != nil {
			return err
		}
		delay := backoff.Step()
		logger.Error(err, "Kafka output incomplete, retrying this partition", "delay", delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return ctx.Err()
}
