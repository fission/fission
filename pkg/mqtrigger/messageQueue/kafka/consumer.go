// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kafka

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IBM/sarama"
	"github.com/go-logr/logr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	hmacauth "github.com/fission/fission/pkg/auth/hmac"
	"github.com/fission/fission/pkg/mqtrigger"
	"github.com/fission/fission/pkg/mqtrigger/messageQueue"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/httpx"
)

// newKafkaHTTPClient builds the http.Client used to invoke functions
// through the router. When FISSION_INTERNAL_AUTH_SECRET is set the
// transport is wrapped with hmacauth.ServiceSigner for
// ServiceRouterInternal, so every /fission-function/<ns>/<name>
// request carries the X-Fission-Auth-* headers required by the
// router's internal-listener verifier. Using the per-service derived
// key keeps a leak of this consumer's runtime memory from forging
// requests on other Fission internal channels (storagesvc, fetcher,
// builder, executor). See docs/internal-auth/00-design.md.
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
	var rt http.RoundTripper = kafkaTransport
	if master := os.Getenv("FISSION_INTERNAL_AUTH_SECRET"); master != "" {
		return &http.Client{Transport: hmacauth.ServiceSigner([]byte(master), hmacauth.ServiceRouterInternal, rt, time.Now)}
	}
	return &http.Client{Transport: rt}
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
	// Sarama resolves OffsetNewest after Setup. Reporting readiness here
	// could skip records published before each partition opens. Sarama
	// starts one ConsumeClaim per assignment and joins them before the
	// next session. An idle group member has no claims to wait for.
	var pending int64
	for _, partitions := range session.Claims() {
		pending += int64(len(partitions))
	}
	ch.pendingClaims.Store(pending)
	if pending == 0 {
		ch.signalReady()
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
	ctx := session.Context()
	if ch.pendingClaims.Add(-1) == 0 {
		ch.signalReady()
	}

	// initially set message lag count
	mqtrigger.SetMessageLagCount(trigger, triggerNamespace, topic, partition, claim.HighWaterMarkOffset()-claim.InitialOffset())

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
			// A later mark would also commit this offset. End the claim on a
			// failed output so the next session can replay the unmarked record.
			err := ch.kafkaMsgHandler(ctx, msg)
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				return err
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
			// End the claim just as for a failed response-topic send. An
			// error-topic acknowledgment cannot settle this offset.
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

	err := sendMessage(ctx, ch.producer, &sarama.ProducerMessage{
		Topic:   ch.trigger.Spec.ResponseTopic,
		Value:   sarama.StringEncoder(body),
		Headers: kafkaRecordHeaders,
	})
	if err != nil {
		return fmt.Errorf("publish response to %s: %w", ch.trigger.Spec.ResponseTopic, err)
	}
	return nil
}

func errorHandler(ctx context.Context, logger logr.Logger, trigger *fv1.MessageQueueTrigger, producer sarama.SyncProducer, funcUrl string, err error, errorTopicHeaders []sarama.RecordHeader) error {
	if len(trigger.Spec.ErrorTopic) > 0 {
		e := sendMessage(ctx, producer, &sarama.ProducerMessage{
			Topic:   trigger.Spec.ErrorTopic,
			Value:   sarama.StringEncoder(err.Error()),
			Headers: errorTopicHeaders,
		})
		if e != nil {
			return fmt.Errorf("publish error to %s: %w", trigger.Spec.ErrorTopic, e)
		}
	} else {
		// Preserve the terminal drop policy when no error topic is configured.
		logger.Error(err, "function failed and no error topic is configured", "trigger", trigger.Name, "function_url", funcUrl)
	}
	return nil
}
