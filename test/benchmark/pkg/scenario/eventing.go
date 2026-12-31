// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/test/benchmark/pkg/harness"
	"github.com/fission/fission/test/benchmark/pkg/loadgen"
	"github.com/fission/fission/test/benchmark/pkg/report"
)

// eventingTopic measures durable publication under load. The final peek
// includes consumer processing, cursor commits and retention scheduling.
// A run-specific error topic captures exhausted deliveries.
type eventingTopic struct {
	duration    time.Duration
	warmup      time.Duration
	concurrency int
	poolsize    int
}

func (e *eventingTopic) Name() string   { return "eventing-topic" }
func (e *eventingTopic) Tags() []string { return []string{"eventing", "throughput", "queue"} }

func (e *eventingTopic) Run(ctx context.Context, sc *harness.Scope) (report.ScenarioResult, error) {
	var res report.ScenarioResult
	env := sc.Env()

	// The consuming head must be deployed, or the trigger below never binds.
	if _, err := env.Clients.Kube.AppsV1().Deployments(env.FissionNamespace()).
		Get(ctx, "mqtrigger-statestore", metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return res, skip("statestore eventing head is not deployed (mqtrigger-statestore absent)")
		}
		return res, fmt.Errorf("checking statestore eventing deployment: %w", err)
	}

	// Consumer function: node multi-request-per-pod, pre-warmed so delivery is
	// never a cold start.
	_, fnName, err := provisionWarmFunction(ctx, sc, fv1.ExecutorTypePoolmgr, runtimeNode, e.poolsize, e.concurrency+10, []string{http.MethodPost})
	if err != nil {
		return res, err
	}
	res.SetMeta("function", fnName)

	topic := "bench-evt-" + fnName // fnName already carries the run-unique suffix
	mqtName := "bench-evt-" + fnName
	mqt := &fv1.MessageQueueTrigger{
		ObjectMeta: metav1.ObjectMeta{Name: mqtName, Namespace: env.Namespace},
		Spec: fv1.MessageQueueTriggerSpec{
			FunctionReference: fv1.FunctionReference{Type: fv1.FunctionReferenceTypeFunctionName, Name: fnName},
			MessageQueueType:  fv1.MessageQueueTypeStatestore,
			MqtKind:           "fission",
			Topic:             topic,
			ErrorTopic:        topic + "-errors",
			MaxRetries:        1,
			ContentType:       "application/json",
		},
	}
	if _, err := env.Clients.Fission.CoreV1().MessageQueueTriggers(env.Namespace).Create(ctx, mqt, metav1.CreateOptions{}); err != nil {
		return res, fmt.Errorf("creating messagequeuetrigger: %w", err)
	}
	sc.Defer("messagequeuetrigger "+mqtName, func(c context.Context) error {
		err := env.Clients.Fission.CoreV1().MessageQueueTriggers(env.Namespace).Delete(c, mqtName, metav1.DeleteOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	})

	// The head marks BindingReady once its consumer loop subscribed; publishes
	// before that are legitimately unseen (start-at-head).
	if err := waitMQTriggerBound(ctx, env, mqtName, 2*time.Minute); err != nil {
		return res, err
	}

	q := url.Values{"namespace": {env.Namespace}, "topic": {topic}, "mqtype": {fv1.MessageQueueTypeStatestore}}
	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	target := env.InternalAPITarget("/v1/eventing/topic/publish?"+q.Encode(), http.MethodPost,
		[]byte(`{"bench":true}`), headers, e.concurrency)
	var counts publishCounts
	started := time.Now()
	r := loadgen.RunClosedLoop(ctx, loadgen.ClosedLoopConfig{
		Observe:     counts.observe,
		Doer:        target.Do,
		Concurrency: e.concurrency,
		WarmUp:      e.warmup,
		Duration:    e.duration,
	})
	// publish_* is the durable-append latency: the 200 returns after the event
	// is appended (E1), so this is the caller-visible publish overhead.
	latencyMetrics(&res, "publish_", r)

	if r.Total == 0 || r.Total == r.Errors {
		return res, fmt.Errorf("no successful publishes in the measured window (%d attempts)", r.Total)
	}
	rejected := counts.rejected.Load()
	res.Add("publish_429_rate", "ratio", report.Lower, float64(rejected)/float64(r.Total))
	res.Add("publish_other_error_rate", "ratio", report.Lower, float64(r.Errors-rejected)/float64(r.Total))

	// The topic starts empty and includes warm-up. Wait for the confirmed
	// tail, including any appends whose HTTP response was lost.
	drainStart := time.Now()
	accepted := counts.accepted.Load()
	drained, err := waitTopicDrain(ctx, env.PeekTopic, topic, mqt.Spec.ErrorTopic, accepted)
	if err != nil {
		return res, err
	}
	res.Add("retention_drain_seconds", "s", report.Lower, drained.Sub(drainStart).Seconds())
	res.Add("settled_throughput", "rps", report.Higher, float64(accepted)/drained.Sub(started).Seconds())
	return res, nil
}

func waitTopicDrain(ctx context.Context, peek func(context.Context, string) (int64, bool, error), topic, errorTopic string, accepted int64) (time.Time, error) {
	err := harness.Poll(ctx, 5*time.Minute, 2*time.Second, func(ctx context.Context) (bool, error) {
		head, retained, err := peek(ctx, topic)
		if err != nil {
			return false, fmt.Errorf("checking topic retention: %w", err)
		}
		return head >= accepted && !retained, nil
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("waiting for topic drain: %w", err)
	}
	drained := time.Now()
	failures, _, err := peek(ctx, errorTopic)
	if err != nil {
		return time.Time{}, fmt.Errorf("checking exhausted deliveries: %w", err)
	}
	if failures != 0 {
		return time.Time{}, fmt.Errorf("%d events reached the error topic", failures)
	}
	return drained, nil
}

// Include warm-up successes in the drain target but classify errors
// over exactly the window used by publish_error_rate.
type publishCounts struct {
	accepted atomic.Int64
	rejected atomic.Int64
}

func (p *publishCounts) observe(err error, measured bool) {
	if err == nil {
		p.accepted.Add(1)
	} else if measured && errors.Is(err, loadgen.HTTPStatusError(http.StatusTooManyRequests)) {
		p.rejected.Add(1)
	}
}

// waitMQTriggerBound polls the trigger's BindingReady condition.
func waitMQTriggerBound(ctx context.Context, env *harness.Env, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		mqt, err := env.Clients.Fission.CoreV1().MessageQueueTriggers(env.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err == nil && meta.IsStatusConditionTrue(mqt.Status.Conditions, fv1.MessageQueueTriggerConditionBindingReady) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("messagequeuetrigger %s never reached BindingReady within %s", name, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
