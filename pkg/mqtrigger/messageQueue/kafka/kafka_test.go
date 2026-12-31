// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kafka

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/IBM/sarama"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/mqtrigger/messageQueue"
)

func TestIsTopicValid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		topic string
		want  bool
	}{
		{name: "simple", topic: "orders", want: true},
		{name: "two chars", topic: "ab", want: true},
		{name: "dash dot underscore", topic: "a.b-c_d", want: true},
		{name: "single char (no end class match)", topic: "a", want: false},
		{name: "empty", topic: "", want: false},
		{name: "dot", topic: ".", want: false},
		{name: "double dot", topic: "..", want: false},
		{name: "leading dash", topic: "-abc", want: false},
		{name: "trailing dash", topic: "abc-", want: false},
		{name: "illegal char", topic: "a@b", want: false},
		{name: "too long", topic: strings.Repeat("a", 250), want: false},
		{name: "max length", topic: strings.Repeat("a", 249), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, IsTopicValid(tt.topic))
		})
	}
}

func TestNew(t *testing.T) {
	logger := logr.Discard()

	t.Run("empty router url", func(t *testing.T) {
		_, err := New(logger, messageQueue.Config{Url: "broker:9092"}, "")
		require.Error(t, err)
	})

	t.Run("empty mq url", func(t *testing.T) {
		_, err := New(logger, messageQueue.Config{Url: ""}, "http://router")
		require.Error(t, err)
	})

	t.Run("splits brokers and defaults to no TLS", func(t *testing.T) {
		t.Setenv("TLS_ENABLED", "false")
		mq, err := New(logger, messageQueue.Config{Url: "b1:9092,b2:9092"}, "http://router")
		require.NoError(t, err)
		k, ok := mq.(Kafka)
		require.True(t, ok)
		assert.Equal(t, []string{"b1:9092", "b2:9092"}, k.brokers)
		assert.False(t, k.tls)
	})

	t.Run("invalid kafka version falls back without error", func(t *testing.T) {
		t.Setenv("MESSAGE_QUEUE_KAFKA_VERSION", "not-a-version")
		_, err := New(logger, messageQueue.Config{Url: "b:9092"}, "http://router")
		require.NoError(t, err)
	})

	t.Run("TLS enabled without secrets errors", func(t *testing.T) {
		t.Setenv("TLS_ENABLED", "true")
		_, err := New(logger, messageQueue.Config{Url: "b:9092", Secrets: nil}, "http://router")
		require.Error(t, err)
	})

	t.Run("TLS enabled with secrets populates authKeys", func(t *testing.T) {
		t.Setenv("TLS_ENABLED", "true")
		mq, err := New(logger, messageQueue.Config{
			Url: "b:9092",
			Secrets: map[string][]byte{
				"caCert":   []byte("ca"),
				"userCert": []byte("cert"),
				"userKey":  []byte("key"),
			},
		}, "http://router")
		require.NoError(t, err)
		k, ok := mq.(Kafka)
		require.True(t, ok)
		assert.True(t, k.tls)
		assert.Equal(t, []byte("cert"), k.authKeys["userCert"])
	})
}

func TestFactoryCreate(t *testing.T) {
	mq, err := (&Factory{}).Create(logr.Discard(), messageQueue.Config{Url: "b:9092"}, "http://router")
	require.NoError(t, err)
	_, ok := mq.(Kafka)
	assert.True(t, ok)
}

// genCertKeyPEM returns a self-signed cert and its private key, both PEM-encoded.
func genCertKeyPEM(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})

	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}

func TestGetTLSConfig(t *testing.T) {
	certPEM, keyPEM := genCertKeyPEM(t)

	t.Run("invalid keypair errors", func(t *testing.T) {
		k := Kafka{logger: logr.Discard(), authKeys: map[string][]byte{
			"userCert": []byte("bogus"),
			"userKey":  []byte("bogus"),
		}}
		_, err := k.getTLSConfig()
		require.Error(t, err)
	})

	t.Run("valid keypair builds config", func(t *testing.T) {
		k := Kafka{logger: logr.Discard(), authKeys: map[string][]byte{
			"userCert": certPEM,
			"userKey":  keyPEM,
			"caCert":   certPEM,
		}}
		cfg, err := k.getTLSConfig()
		require.NoError(t, err)
		assert.Len(t, cfg.Certificates, 1)
		assert.NotNil(t, cfg.RootCAs)
		assert.False(t, cfg.InsecureSkipVerify)
	})

	t.Run("INSECURE_SKIP_VERIFY=true is honoured", func(t *testing.T) {
		t.Setenv("INSECURE_SKIP_VERIFY", "true")
		k := Kafka{logger: logr.Discard(), authKeys: map[string][]byte{
			"userCert": certPEM,
			"userKey":  keyPEM,
			"caCert":   certPEM,
		}}
		cfg, err := k.getTLSConfig()
		require.NoError(t, err)
		assert.True(t, cfg.InsecureSkipVerify)
	})

	t.Run("invalid INSECURE_SKIP_VERIFY errors", func(t *testing.T) {
		t.Setenv("INSECURE_SKIP_VERIFY", "not-a-bool")
		k := Kafka{logger: logr.Discard(), authKeys: map[string][]byte{
			"userCert": certPEM,
			"userKey":  keyPEM,
			"caCert":   certPEM,
		}}
		_, err := k.getTLSConfig()
		require.Error(t, err)
	})
}

type lifecycleGroup struct {
	sarama.ConsumerGroup
	consume func(context.Context, sarama.ConsumerGroupHandler) error
	closed  atomic.Int32
}

func (g *lifecycleGroup) Errors() <-chan error { return nil }
func (g *lifecycleGroup) Close() error         { g.closed.Add(1); return nil }
func (g *lifecycleGroup) Consume(ctx context.Context, _ []string, ch sarama.ConsumerGroupHandler) error {
	return g.consume(ctx, ch)
}

type lifecycleProducer struct {
	sarama.SyncProducer
	closed atomic.Int32
}

func (p *lifecycleProducer) Close() error { p.closed.Add(1); return nil }

type lifecycleSession struct{ sarama.ConsumerGroupSession }

func (lifecycleSession) MemberID() string           { return "test" }
func (lifecycleSession) GenerationID() int32        { return 1 }
func (lifecycleSession) Claims() map[string][]int32 { return nil }

func TestKafkaSubscription(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"startup cancellation", "setup error", "rebalance", "leader loss"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			producer := &lifecycleProducer{}
			group := &lifecycleGroup{}
			setupErr := errors.New("setup failed")
			group.consume = func(ctx context.Context, handler sarama.ConsumerGroupHandler) error {
				switch scenario {
				case "startup cancellation":
					cancel()
					return ctx.Err()
				case "setup error":
					return setupErr
				}
				session := lifecycleSession{}
				for range 2 {
					if err := handler.Setup(session); err != nil {
						return err
					}
					if err := handler.Cleanup(session); err != nil {
						return err
					}
				}
				<-ctx.Done()
				return ctx.Err()
			}
			k := Kafka{logger: logr.Discard(), routerUrl: "http://router"}
			sub, err := k.startSubscription(ctx, nameRefTrigger(), subscriptionGroup{ConsumerGroup: group}, producer, time.Minute)
			switch scenario {
			case "startup cancellation":
				require.ErrorIs(t, err, context.Canceled)
				require.Nil(t, sub)
			case "setup error":
				require.ErrorIs(t, err, setupErr)
				require.Nil(t, sub)
			default:
				require.NoError(t, err)
				require.NotNil(t, sub)
				if scenario == "leader loss" {
					cancel()
					<-sub.Done()
				}
				var wg sync.WaitGroup
				for range 4 {
					wg.Go(func() { assert.NoError(t, k.Unsubscribe(sub)) })
				}
				wg.Wait()
				<-sub.Done()
			}
			assert.Equal(t, int32(1), group.closed.Load())
			assert.Equal(t, int32(1), producer.closed.Load())
		})
	}
}

func TestKafkaSubscriptionInvalidReference(t *testing.T) {
	t.Parallel()
	tr := nameRefTrigger()
	tr.Spec.FunctionReference.Type = "invalid"
	_, err := (Kafka{}).Subscribe(t.Context(), tr)
	require.ErrorContains(t, err, "unsupported function reference")
}

type assignedSession struct {
	lifecycleSession
	ctx context.Context
}

func (s assignedSession) Context() context.Context { return s.ctx }
func (assignedSession) Claims() map[string][]int32 { return map[string][]int32{"in": {10, 11}} }

type assignedClaim struct {
	deliveryClaim
	partition int32
}

func (c assignedClaim) Partition() int32 { return c.partition }

func TestKafkaReadyAfterAllClaims(t *testing.T) {
	t.Parallel()
	ch := NewMqtConsumerGroupHandler(sarama.V3_6_0_0, logr.Discard(), nameRefTrigger(), nil, "http://router")
	session := assignedSession{ctx: t.Context()}
	require.NoError(t, ch.Setup(session))
	defer func() { assert.NoError(t, ch.Cleanup(session)) }()
	messages := make(chan *sarama.ConsumerMessage)
	close(messages)
	for _, partition := range session.Claims()["in"] {
		select {
		case <-ch.ready:
			t.Fatalf("ready before partition %d opened", partition)
		default:
		}
		require.NoError(t, ch.ConsumeClaim(session, assignedClaim{deliveryClaim{messages: messages}, partition}))
	}
	select {
	case <-ch.ready:
	default:
		t.Fatal("subscription still waiting after both claims opened")
	}
}

func TestKafkaSubscriptionUnreadablePartition(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// The manager remains active even if one partition never becomes readable.
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		producer := &lifecycleProducer{}
		group := &lifecycleGroup{}
		group.consume = func(ctx context.Context, handler sarama.ConsumerGroupHandler) error {
			session := assignedSession{ctx: ctx}
			if err := handler.Setup(session); err != nil {
				return err
			}
			<-ctx.Done()
			return handler.Cleanup(session)
		}
		k := Kafka{logger: logr.Discard(), routerUrl: "http://router"}
		start := time.Now()
		sub, err := k.startSubscription(ctx, nameRefTrigger(), subscriptionGroup{ConsumerGroup: group}, producer, time.Minute)
		assert.Equal(t, time.Minute, time.Since(start))
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Nil(t, sub)
		assert.NoError(t, ctx.Err(), "startup must fail before manager shutdown")
		assert.Equal(t, int32(1), group.closed.Load())
		assert.Equal(t, int32(1), producer.closed.Load())
	})
}

func TestKafkaSubscriptionOutlivesStartupTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		group := &lifecycleGroup{}
		group.consume = func(ctx context.Context, handler sarama.ConsumerGroupHandler) error {
			session := lifecycleSession{}
			if err := handler.Setup(session); err != nil {
				return err
			}
			<-ctx.Done()
			return handler.Cleanup(session)
		}
		k := Kafka{logger: logr.Discard(), routerUrl: "http://router"}
		sub, err := k.startSubscription(t.Context(), nameRefTrigger(), subscriptionGroup{ConsumerGroup: group}, &lifecycleProducer{}, time.Minute)
		require.NoError(t, err)
		<-time.After(2 * time.Minute)
		synctest.Wait()
		assert.Zero(t, group.closed.Load())
		require.NoError(t, sub.Stop())
	})
}
