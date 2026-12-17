// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kafka

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/IBM/sarama"
	"github.com/go-logr/logr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/mqtrigger/egress"
	"github.com/fission/fission/pkg/mqtrigger/factory"
	"github.com/fission/fission/pkg/mqtrigger/messageQueue"
	"github.com/fission/fission/pkg/mqtrigger/mqpub"
	"github.com/fission/fission/pkg/mqtrigger/validator"
)

func init() {
	factory.Register(fv1.MessageQueueTypeKafka, &Factory{})
	validator.Register(fv1.MessageQueueTypeKafka, IsTopicValid)
}

var validKafkaTopicName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9\-\._]*[a-zA-Z0-9]$`)

type (
	Kafka struct {
		logger    logr.Logger
		routerUrl string
		brokers   []string
		version   sarama.KafkaVersion
		authKeys  map[string][]byte
		tls       bool
	}

	Factory struct{}
)

// KafkaSubscription implements messageQueue.Subscription for Kafka consumers.
type KafkaSubscription struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error // published by closing done
}

// Stop gracefully stops the Kafka subscription.
func (s *KafkaSubscription) Stop() error {
	s.cancel()
	<-s.done
	return s.err
}

// Done returns a channel that is closed when the subscription is stopped.
func (s *KafkaSubscription) Done() <-chan struct{} {
	return s.done
}

func (factory *Factory) Create(logger logr.Logger, mqCfg messageQueue.Config, routerUrl string) (messageQueue.MessageQueue, error) {
	return New(logger, mqCfg, routerUrl)
}

func New(logger logr.Logger, mqCfg messageQueue.Config, routerUrl string) (messageQueue.MessageQueue, error) {
	if len(routerUrl) == 0 || len(mqCfg.Url) == 0 {
		return nil, errors.New("the router URL or MQ URL is empty")
	}
	mqKafkaVersion := os.Getenv("MESSAGE_QUEUE_KAFKA_VERSION")

	// Parse version string
	kafkaVersion, err := sarama.ParseKafkaVersion(mqKafkaVersion)
	if err != nil {
		logger.Error(err, "error parsing kafka version string - falling back to default", "failed_version", mqKafkaVersion,
			"default_version", kafkaVersion)
	}

	kafka := Kafka{
		logger:    logger.WithName("kafka"),
		routerUrl: routerUrl,
		brokers:   strings.Split(mqCfg.Url, ","),
		version:   kafkaVersion,
	}

	if tls, _ := strconv.ParseBool(os.Getenv("TLS_ENABLED")); tls {
		kafka.tls = true

		authKeys := make(map[string][]byte)

		if mqCfg.Secrets == nil {
			return nil, errors.New("no secrets were loaded")
		}

		authKeys["caCert"] = mqCfg.Secrets["caCert"]
		authKeys["userCert"] = mqCfg.Secrets["userCert"]
		authKeys["userKey"] = mqCfg.Secrets["userKey"]
		kafka.authKeys = authKeys
	}

	logger.Info("created kafka queue", "kafka brokers", kafka.brokers,
		"kafka version", kafka.version)
	return kafka, nil
}

// consumerConfig builds the sarama consumer config (TLS included when enabled).
func (kafka Kafka) consumerConfig() (*sarama.Config, error) {
	cfg := sarama.NewConfig()
	cfg.Consumer.Return.Errors = true
	cfg.Version = kafka.version
	if kafka.tls {
		tlsConfig, err := kafka.getTLSConfig()
		if err != nil {
			return nil, err
		}
		cfg.Net.TLS.Enable = true
		cfg.Net.TLS.Config = tlsConfig
	}
	return cfg, nil
}

// producerConfig builds the sarama producer config — shared by the
// per-subscription response/error-topic producer and the RFC-0027 egress
// publisher, so broker/TLS settings cannot drift between the two paths.
func (kafka Kafka) producerConfig() (*sarama.Config, error) {
	cfg := sarama.NewConfig()
	cfg.Producer.RequiredAcks = sarama.WaitForAll
	cfg.Producer.Retry.Max = 10
	cfg.Producer.Return.Successes = true
	cfg.Version = kafka.version
	if kafka.tls {
		tlsConfig, err := kafka.getTLSConfig()
		if err != nil {
			return nil, err
		}
		cfg.Net.TLS.Enable = true
		cfg.Net.TLS.Config = tlsConfig
	}
	return cfg, nil
}

// NewEgressPublisher implements egress.BrokerPublisherProvider: it opens one
// shared SyncProducer and returns the publish function the egress consumer
// loop executes jobs with, plus a closer for the head's shutdown path.
// RequiredAcks=WaitForAll means a nil error is a broker ack (E4 — the settle
// that follows is honest).
func (kafka Kafka) NewEgressPublisher() (egress.PublishFunc, io.Closer, error) {
	cfg, err := kafka.producerConfig()
	if err != nil {
		return nil, nil, err
	}
	producer, err := sarama.NewSyncProducer(kafka.brokers, cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("kafka egress: creating producer: %w", err)
	}
	publish := func(ctx context.Context, job mqpub.EgressJob) error {
		// sarama's SyncProducer has no context plumbing, but the consumer's
		// publishTimeout < lease coupling (A7 shape) must hold — a SendMessage
		// stuck on a flapping broker (Retry.Max=10 × dial/read timeouts) would
		// otherwise outlive the lease and turn healthy-but-slow publishes into
		// redeliveries and false dead-letters. Run it in a goroutine and abandon
		// it on ctx expiry: the orphaned send may still complete (counted as a
		// failed attempt here → possible duplicate), which at-least-once already
		// tolerates and settle_failed/retry meters make visible.
		errCh := make(chan error, 1)
		go func() {
			// Kafka topics are flat: the fission topic name is used as-is. The
			// headers are provenance/metadata only — fission-namespace is caller-
			// supplied and NOT an authenticated tenant identity; a downstream
			// consumer must not authorize on it.
			_, _, err := producer.SendMessage(&sarama.ProducerMessage{
				Topic: job.Topic,
				Value: sarama.ByteEncoder(job.Payload),
				Headers: []sarama.RecordHeader{
					{Key: []byte("content-type"), Value: []byte(job.ContentType)},
					{Key: []byte("fission-namespace"), Value: []byte(job.Namespace)},
				},
			})
			errCh <- err
		}()
		select {
		case err := <-errCh:
			return err
		case <-ctx.Done():
			return fmt.Errorf("kafka egress: publish abandoned: %w", ctx.Err())
		}
	}
	return publish, producer, nil
}

func (kafka Kafka) Subscribe(ctx context.Context, trigger *fv1.MessageQueueTrigger) (messageQueue.Subscription, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if trigger.Spec.FunctionReference.Type != fv1.FunctionReferenceTypeFunctionName {
		return nil, fmt.Errorf("unsupported function reference type %q for trigger %s", trigger.Spec.FunctionReference.Type, trigger.Name)
	}
	kafka.logger.V(1).Info("inside kafka subscribe", "trigger", trigger)
	kafka.logger.V(1).Info("brokers set", "brokers", kafka.brokers)

	consumerConfig, err := kafka.consumerConfig()
	if err != nil {
		return nil, err
	}
	producerConfig, err := kafka.producerConfig()
	if err != nil {
		return nil, err
	}

	consumer, err := sarama.NewConsumerGroup(kafka.brokers, string(trigger.UID), consumerConfig)
	if err != nil {
		return nil, err
	}

	producer, err := sarama.NewSyncProducer(kafka.brokers, producerConfig)
	if err != nil {
		return nil, errors.Join(err, consumer.Close())
	}

	kafka.logger.Info("created a new producer and a new consumer", "brokers", kafka.brokers,
		"topic", trigger.Spec.Topic,
		"response topic", trigger.Spec.ResponseTopic,
		"error topic", trigger.Spec.ErrorTopic,
		"trigger", trigger.Name,
		"function namespace", trigger.Namespace,
		"function name", trigger.Spec.FunctionReference.Name)

	return kafka.startSubscription(ctx, trigger, consumer, producer, consumerConfig.Consumer.Group.Rebalance.Timeout)
}

func (kafka Kafka) startSubscription(ctx context.Context, trigger *fv1.MessageQueueTrigger, consumer sarama.ConsumerGroup, producer sarama.SyncProducer, startupTimeout time.Duration) (messageQueue.Subscription, error) {
	subCtx, cancel := context.WithCancel(ctx)
	sub := &KafkaSubscription{cancel: cancel, done: make(chan struct{})}
	ch := NewMqtConsumerGroupHandler(kafka.version, kafka.logger, trigger, producer, kafka.routerUrl)

	go func() {
		for {
			select {
			case <-sub.done:
				return
			case err, ok := <-consumer.Errors():
				if !ok {
					return
				}
				kafka.logger.Error(err, "consumer error received", "trigger", trigger.Name)
			}
		}
	}()

	go func() {
		// Consume joins all claims before it returns. Only this goroutine
		// closes the clients, so cancellation and concurrent Stops are safe.
		defer close(sub.done)
		defer cancel()
		defer func() {
			sub.err = errors.Join(sub.err, consumer.Close(), producer.Close())
		}()
		topic := []string{trigger.Spec.Topic}
		for subCtx.Err() == nil {
			if err := consumer.Consume(subCtx, topic, ch); err != nil && subCtx.Err() == nil {
				select {
				case <-ch.ready:
					kafka.logger.Error(err, "consumer error", "trigger", trigger.Name)
				default:
					// Return setup failures to the reconciler for backoff.
					sub.err = err
					return
				}
			}
		}
	}()

	// Sarama can wait indefinitely for a partition to become readable.
	// Limit the initial wait to one rebalance window. The subscription
	// itself must survive this timer once all claims have opened.
	timer := time.NewTimer(startupTimeout)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil, errors.Join(fmt.Errorf("Kafka subscription startup: %w", context.DeadlineExceeded), ctx.Err(), sub.Stop())
	case <-ch.ready:
		if ctx.Err() == nil {
			return sub, nil
		}
	case <-ctx.Done():
	case <-sub.done:
	}
	return nil, errors.Join(ctx.Err(), sub.Stop())
}

func (kafka Kafka) getTLSConfig() (*tls.Config, error) {
	tlsConfig := tls.Config{}
	cert, err := tls.X509KeyPair(kafka.authKeys["userCert"], kafka.authKeys["userKey"])
	if err != nil {
		return nil, err
	}

	tlsConfig.Certificates = []tls.Certificate{cert}

	if v := os.Getenv("INSECURE_SKIP_VERIFY"); v != "" {
		skipVerify, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid INSECURE_SKIP_VERIFY=%q: %w", v, err)
		}
		if skipVerify {
			kafka.logger.Info("WARNING: TLS certificate verification disabled for Kafka (INSECURE_SKIP_VERIFY=true); use only for self-signed dev clusters")
		}
		tlsConfig.InsecureSkipVerify = skipVerify
	}

	caCertPool := x509.NewCertPool()
	caCertPool.AppendCertsFromPEM(kafka.authKeys["caCert"])
	tlsConfig.RootCAs = caCertPool

	return &tlsConfig, nil
}

func (kafka Kafka) Unsubscribe(subscription messageQueue.Subscription) error {
	return subscription.Stop()
}

// The validation is based on Kafka's internal implementation:
// https://github.com/apache/kafka/blob/cde6d18983b5d58199f8857d8d61d7efcbe6e54a/clients/src/main/java/org/apache/kafka/common/internals/Topic.java#L36-L47
func IsTopicValid(topic string) bool {
	if len(topic) == 0 {
		return false
	}
	if topic == "." || topic == ".." {
		return false
	}
	if len(topic) > 249 {
		return false
	}
	if !validKafkaTopicName.MatchString(topic) {
		return false
	}
	return true
}
