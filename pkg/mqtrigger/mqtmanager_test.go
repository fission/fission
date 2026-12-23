// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mqtrigger

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ktesting "k8s.io/client-go/testing"
	ctrl "sigs.k8s.io/controller-runtime"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/mqtrigger/messageQueue"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

const (
	updatedTopicName = "new-topic"
)

// fakeSubscription implements messageQueue.Subscription for testing.
type fakeSubscription struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

func newFakeSubscription(ctx context.Context) *fakeSubscription {
	subCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		<-subCtx.Done()
		close(done)
	}()
	return &fakeSubscription{
		ctx:    subCtx,
		cancel: cancel,
		done:   done,
	}
}

func (s *fakeSubscription) Stop() error {
	s.cancel()
	return nil
}

func (s *fakeSubscription) Done() <-chan struct{} {
	return s.done
}

type fakeMessageQueue struct{}

func (f fakeMessageQueue) Subscribe(ctx context.Context, trigger *fv1.MessageQueueTrigger) (messageQueue.Subscription, error) {
	return newFakeSubscription(ctx), nil
}

func (f fakeMessageQueue) Unsubscribe(sub messageQueue.Subscription) error {
	return sub.Stop()
}

func TestMqtManager(t *testing.T) {
	logger := loggerfactory.GetLogger()
	msgQueue := fakeMessageQueue{}
	ctx := t.Context()
	mgr := MakeMessageQueueTriggerManager(logger, nil, fv1.MessageQueueTypeKafka, msgQueue)
	mgr.bind(ctx)

	trigger := fv1.MessageQueueTrigger{
		Name:      "test",
		Namespace: "default",
	}
	if mgr.checkTriggerSubscription(&trigger) {
		t.Errorf("checkTrigger should return false")
	}
	sub, err := msgQueue.Subscribe(ctx, &trigger)
	if err != nil {
		t.Errorf("Subscribe should not return error")
	}
	triggerSub := triggerSubscription{
		trigger:      trigger,
		subscription: sub,
	}
	err = mgr.addTrigger(&triggerSub)
	if err != nil {
		t.Errorf("addTrigger should not return error")
	}
	if !mgr.checkTriggerSubscription(&trigger) {
		t.Errorf("checkTrigger should return true")
	}
	getSub := mgr.getTriggerSubscription(&trigger)
	if getSub == nil {
		t.Fatal("getTriggerSubscription should return triggerSub")
		return
	}
	if getSub.trigger.Name != trigger.Name {
		t.Errorf("getTriggerSubscription should return triggerSub with trigger name %s", trigger.Name)
	}
	// Stop the subscription properly
	_ = getSub.subscription.Stop()
	trigger.Spec.Topic = updatedTopicName
	newSub, err := msgQueue.Subscribe(ctx, &trigger)
	if err != nil {
		t.Errorf("Subscribe should not return error")
	}
	newTriggerSub := triggerSubscription{
		trigger:      trigger,
		subscription: newSub,
	}
	err = mgr.updateTriggerSubscription(&newTriggerSub)
	if err != nil {
		t.Errorf("updateTriggerSubscription should not return error")
	}
	if !mgr.checkTriggerSubscription(&trigger) {
		t.Errorf("checkTrigger should return true")
	}
	getNewSub := mgr.getTriggerSubscription(&trigger)
	if getNewSub == nil {
		t.Fatal("getTriggerSubscription should return triggerSub")
		return
	}
	if getNewSub.trigger.Spec.Topic != updatedTopicName {
		t.Errorf("getTriggerSubscription returns trigger with incorrect topic-name, expected %s got %s", updatedTopicName, getNewSub.trigger.Spec.Topic)
	}
	// Stop the subscription properly
	_ = getNewSub.subscription.Stop()
	err = mgr.delTriggerSubscription(&trigger)
	if err != nil {
		t.Errorf("delTriggerSubscription should not return error")
	}
	if mgr.checkTriggerSubscription(&trigger) {
		t.Errorf("checkTrigger should return false")
	}
}

func TestMessageQueueTriggerReconciler(t *testing.T) {
	logger := loggerfactory.GetLogger()
	ctx := t.Context()
	mqt := &fv1.MessageQueueTrigger{
		Name: "mqt1", Namespace: metav1.NamespaceDefault, UID: "first", Generation: 1,
		Spec: fv1.MessageQueueTriggerSpec{Topic: "topic-a", MessageQueueType: fv1.MessageQueueTypeKafka},
	}
	c := crfake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(mqt).
		WithStatusSubresource(&fv1.MessageQueueTrigger{}).
		Build()

	// nil fissionClient → markMessageQueueTriggerBound is a no-op, keeping the
	// test focused on subscription state.
	mgr := MakeMessageQueueTriggerManager(logger, nil, fv1.MessageQueueTypeKafka, fakeMessageQueue{})
	mgr.bind(ctx)

	r := NewMessageQueueTriggerReconciler(logger, c, mgr)
	req := ctrl.Request{Namespace: metav1.NamespaceDefault, Name: "mqt1"}

	// Create: subscribes and records the trigger.
	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.True(t, mgr.checkTriggerSubscription(mqt), "subscription should exist after reconcile")

	// A delayed retry must preserve the consumer, including its in-flight work.
	first := mgr.getTriggerSubscription(mqt)
	require.NotNil(t, first)
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Same(t, first, mgr.getTriggerSubscription(mqt))

	// A stopped consumer must be replaced even at the same generation.
	require.NoError(t, first.subscription.Stop())
	<-first.subscription.Done()
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	second := mgr.getTriggerSubscription(mqt)
	require.NotNil(t, second)
	assert.NotSame(t, first, second)

	// The cache can coalesce a delete and recreate into one update.
	require.NoError(t, c.Delete(ctx, mqt))
	mqt.UID = "replacement"
	mqt.ResourceVersion = ""
	require.NoError(t, c.Create(ctx, mqt))
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	current := mgr.getTriggerSubscription(mqt)
	require.NotNil(t, current)
	assert.NotSame(t, second, current)
	assert.Equal(t, mqt.UID, current.trigger.UID)
	assert.Equal(t, second.trigger.Generation, current.trigger.Generation)

	// Delete: a NotFound get tears the subscription down.
	require.NoError(t, c.Delete(ctx, mqt))
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.False(t, mgr.checkTriggerSubscription(mqt), "subscription should be gone after delete")

	// Unsubscribing an unknown trigger is a no-op, not an error.
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
}

// TestReconcilerOwnership: every classic head watches the same CRD, so each
// must subscribe only its own MQ type and never a KEDA-kind trigger — and a
// spec update that moves a trigger away from this head must tear its
// subscription down.
func TestReconcilerOwnership(t *testing.T) {
	logger := loggerfactory.GetLogger()
	ctx := t.Context()
	kafkaMqt := &fv1.MessageQueueTrigger{
		Name: "kafka-mqt", Namespace: metav1.NamespaceDefault, Generation: 1,
		Spec: fv1.MessageQueueTriggerSpec{Topic: "topic-a", MessageQueueType: fv1.MessageQueueTypeKafka},
	}
	otherType := &fv1.MessageQueueTrigger{
		Name: "ss-mqt", Namespace: metav1.NamespaceDefault, Generation: 1,
		Spec: fv1.MessageQueueTriggerSpec{Topic: "topic-b", MessageQueueType: fv1.MessageQueueTypeStatestore},
	}
	kedaKind := &fv1.MessageQueueTrigger{
		Name: "keda-mqt", Namespace: metav1.NamespaceDefault, Generation: 1,
		Spec: fv1.MessageQueueTriggerSpec{Topic: "topic-c", MessageQueueType: fv1.MessageQueueTypeKafka, MqtKind: MqtKindKeda},
	}
	c := crfake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(kafkaMqt, otherType, kedaKind).
		WithStatusSubresource(&fv1.MessageQueueTrigger{}).
		Build()

	// A real (fake) fissionClient so the status writes (Subscribed on register,
	// NotOwned on release) are assertable.
	fissionClient := fissionfake.NewSimpleClientset(kafkaMqt.DeepCopy(), otherType.DeepCopy(), kedaKind.DeepCopy())
	mgr := MakeMessageQueueTriggerManager(logger, fissionClient, fv1.MessageQueueTypeKafka, fakeMessageQueue{})
	mgr.bind(ctx)
	r := NewMessageQueueTriggerReconciler(logger, c, mgr)

	reconcile := func(name string) {
		t.Helper()
		_, err := r.Reconcile(ctx, ctrl.Request{Namespace: metav1.NamespaceDefault, Name: name})
		require.NoError(t, err)
	}

	reconcile("kafka-mqt")
	reconcile("ss-mqt")
	reconcile("keda-mqt")
	assert.True(t, mgr.checkTriggerSubscription(kafkaMqt), "own type: subscribed")
	assert.False(t, mgr.checkTriggerSubscription(otherType), "another head's MQ type: not subscribed")
	assert.False(t, mgr.checkTriggerSubscription(kedaKind), "KEDA-kind: the scaler manager owns it")

	// A spec update that changes the MQ type moves the trigger to another head:
	// this head must drop its subscription AND flip the Subscribed conditions it
	// wrote — a released trigger keeping Ready=True would claim delivery while
	// nothing consumes its topic.
	require.NoError(t, c.Get(ctx, types.NamespacedName{Namespace: metav1.NamespaceDefault, Name: "kafka-mqt"}, kafkaMqt))
	kafkaMqt.Spec.MessageQueueType = fv1.MessageQueueTypeStatestore
	kafkaMqt.Generation = 2
	require.NoError(t, c.Update(ctx, kafkaMqt))
	// The cached and live clients must observe the same updated spec.
	live, err := fissionClient.CoreV1().MessageQueueTriggers(kafkaMqt.Namespace).Get(ctx, kafkaMqt.Name, metav1.GetOptions{})
	require.NoError(t, err)
	live.Spec, live.Generation = kafkaMqt.Spec, kafkaMqt.Generation
	_, err = fissionClient.CoreV1().MessageQueueTriggers(kafkaMqt.Namespace).Update(ctx, live, metav1.UpdateOptions{})
	require.NoError(t, err)
	reconcile("kafka-mqt")
	assert.False(t, mgr.checkTriggerSubscription(kafkaMqt), "type change away from this head unsubscribes")

	cur, err := fissionClient.CoreV1().MessageQueueTriggers(metav1.NamespaceDefault).Get(ctx, "kafka-mqt", metav1.GetOptions{})
	require.NoError(t, err)
	bind := meta.FindStatusCondition(cur.Status.Conditions, fv1.MessageQueueTriggerConditionBindingReady)
	require.NotNil(t, bind, "released trigger carries a BindingReady condition")
	assert.Equal(t, metav1.ConditionFalse, bind.Status)
	assert.Equal(t, fv1.MessageQueueTriggerReasonNotOwned, bind.Reason)
	ready := meta.FindStatusCondition(cur.Status.Conditions, fv1.MessageQueueTriggerConditionReady)
	require.NotNil(t, ready)
	assert.Equal(t, metav1.ConditionFalse, ready.Status)
}

type switchingQueue struct {
	fakeMessageQueue
	fail bool
}

func (q *switchingQueue) Subscribe(ctx context.Context, trigger *fv1.MessageQueueTrigger) (messageQueue.Subscription, error) {
	if q.fail {
		return nil, ErrSubscriptionNil
	}
	return q.fakeMessageQueue.Subscribe(ctx, trigger)
}

func TestTriggerStatusUpdate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tr := &fv1.MessageQueueTrigger{
		Name: "orders", Namespace: "default", UID: "a", Generation: 1,
		Spec: fv1.MessageQueueTriggerSpec{Topic: "old", MessageQueueType: fv1.MessageQueueTypeKafka},
	}
	client := fissionfake.NewSimpleClientset(tr.DeepCopy())
	api := client.CoreV1().MessageQueueTriggers(tr.Namespace)
	queue := &switchingQueue{}
	mgr := MakeMessageQueueTriggerManager(loggerfactory.GetLogger(), client, fv1.MessageQueueTypeKafka, queue)
	mgr.bind(ctx)
	require.NoError(t, mgr.RegisterTrigger(tr))
	check := func(status metav1.ConditionStatus, reason string) {
		t.Helper()
		cur, err := api.Get(ctx, tr.Name, metav1.GetOptions{})
		require.NoError(t, err)
		for _, typ := range []string{fv1.MessageQueueTriggerConditionBindingReady, fv1.MessageQueueTriggerConditionReady} {
			c := meta.FindStatusCondition(cur.Status.Conditions, typ)
			require.NotNil(t, c)
			assert.Equal(t, tr.Generation, c.ObservedGeneration)
			assert.Equal(t, status, c.Status)
			assert.Equal(t, reason, c.Reason)
		}
	}
	change := func(topic string) {
		t.Helper()
		cur, err := api.Get(ctx, tr.Name, metav1.GetOptions{})
		require.NoError(t, err)
		cur.Spec.Topic = topic
		cur.Generation++
		tr, err = api.Update(ctx, cur, metav1.UpdateOptions{})
		require.NoError(t, err)
	}
	change("new")
	require.NoError(t, mgr.RegisterTrigger(tr))
	check(metav1.ConditionTrue, fv1.MessageQueueTriggerReasonSubscribed)
	change("broken")
	queue.fail = true
	require.ErrorIs(t, mgr.RegisterTrigger(tr), ErrSubscriptionNil)
	assert.False(t, mgr.checkTriggerSubscription(tr), "a stopped consumer must not remain registered")
	check(metav1.ConditionFalse, "SubscribeFailed")
	queue.fail = false
	require.NoError(t, mgr.RegisterTrigger(tr))
	check(metav1.ConditionTrue, fv1.MessageQueueTriggerReasonSubscribed)
}

func TestTriggerStatusOwnership(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"replacement", "generation", "handoff"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			tr := &fv1.MessageQueueTrigger{
				Name: "orders", Namespace: "default", UID: "a", Generation: 2,
				Spec: fv1.MessageQueueTriggerSpec{Topic: "orders", MessageQueueType: fv1.MessageQueueTypeKafka},
			}
			live := tr.DeepCopy()
			switch scenario {
			case "replacement":
				live.UID = "b"
			case "generation":
				live.Generation++
				live.Spec.Topic = "other"
			case "handoff":
				tr.Spec.MessageQueueType = fv1.MessageQueueTypeStatestore
				live.Spec = tr.Spec
			}
			client := fissionfake.NewSimpleClientset(live)
			mgr := MakeMessageQueueTriggerManager(loggerfactory.GetLogger(), client, fv1.MessageQueueTypeKafka, fakeMessageQueue{})
			if scenario == "handoff" {
				owner := MakeMessageQueueTriggerManager(loggerfactory.GetLogger(), client, fv1.MessageQueueTypeStatestore, fakeMessageQueue{})
				owner.markMessageQueueTriggerBound(ctx, live)
				mgr.markMessageQueueTriggerNotOwned(ctx, tr)
			} else {
				mgr.markMessageQueueTriggerBound(ctx, tr)
			}
			cur, err := client.CoreV1().MessageQueueTriggers(tr.Namespace).Get(ctx, tr.Name, metav1.GetOptions{})
			require.NoError(t, err)
			if scenario == "handoff" {
				assert.True(t, meta.IsStatusConditionTrue(cur.Status.Conditions, fv1.MessageQueueTriggerConditionReady))
			} else {
				assert.Empty(t, cur.Status.Conditions)
			}
		})
	}
}

func TestTriggerStatusConflict(t *testing.T) {
	t.Parallel()
	for _, handoff := range []bool{false, true} {
		name := "retry binding"
		if handoff {
			name = "preserve incoming owner"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			tr := &fv1.MessageQueueTrigger{
				Name: "orders", Namespace: "default", UID: "a", Generation: 2,
				Spec: fv1.MessageQueueTriggerSpec{Topic: "orders", MessageQueueType: fv1.MessageQueueTypeStatestore},
			}
			client := fissionfake.NewSimpleClientset(tr.DeepCopy())
			writes := 0
			client.PrependReactor("update", "messagequeuetriggers", func(a ktesting.Action) (bool, runtime.Object, error) {
				writes++
				if writes > 1 {
					return false, nil, nil
				}
				if handoff {
					current := tr.DeepCopy()
					current.Status.Conditions = []metav1.Condition{{
						Type: fv1.MessageQueueTriggerConditionReady, Status: metav1.ConditionTrue,
						Reason: fv1.MessageQueueTriggerReasonSubscribed, ObservedGeneration: tr.Generation,
					}}
					require.NoError(t, client.Tracker().Update(a.GetResource(), current, tr.Namespace))
				}
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), tr.Name, errors.New("concurrent status update"))
			})
			if handoff {
				mgr := MakeMessageQueueTriggerManager(loggerfactory.GetLogger(), client, fv1.MessageQueueTypeKafka, fakeMessageQueue{})
				mgr.markMessageQueueTriggerNotOwned(ctx, tr)
				assert.Equal(t, 1, writes)
			} else {
				mgr := MakeMessageQueueTriggerManager(loggerfactory.GetLogger(), client, fv1.MessageQueueTypeStatestore, fakeMessageQueue{})
				mgr.markMessageQueueTriggerBound(ctx, tr)
				assert.Equal(t, 2, writes)
			}
			cur, err := client.CoreV1().MessageQueueTriggers(tr.Namespace).Get(ctx, tr.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.True(t, meta.IsStatusConditionTrue(cur.Status.Conditions, fv1.MessageQueueTriggerConditionReady))
		})
	}
}

type shutdownQueue struct {
	fakeMessageQueue
	stopped atomic.Int32
}

func (q *shutdownQueue) Unsubscribe(sub messageQueue.Subscription) error {
	q.stopped.Add(1)
	return sub.Stop()
}

func TestManagerLeadershipLoss(t *testing.T) {
	t.Parallel()
	queue := &shutdownQueue{}
	mgr := MakeMessageQueueTriggerManager(loggerfactory.GetLogger(), nil, fv1.MessageQueueTypeKafka, queue)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	require.NoError(t, mgr.waitReady(ctx))
	tr := &fv1.MessageQueueTrigger{Name: "orders", Namespace: "ns"}
	require.NoError(t, mgr.RegisterTrigger(tr))
	cancel()
	require.NoError(t, <-done)
	assert.Equal(t, int32(1), queue.stopped.Load(), "shutdown must release the registered consumer")
	assert.ErrorIs(t, mgr.waitReady(t.Context()), context.Canceled)
	assert.ErrorIs(t, mgr.RegisterTrigger(tr), context.Canceled, "a stopped manager cannot subscribe")
	assert.False(t, mgr.checkTriggerSubscription(tr))
}

type delayedQueue struct {
	shutdownQueue
	entered chan struct{}
}

func (q *delayedQueue) Subscribe(ctx context.Context, tr *fv1.MessageQueueTrigger) (messageQueue.Subscription, error) {
	close(q.entered)
	<-ctx.Done()
	return newFakeSubscription(ctx), nil
}

func TestManagerLateSubscription(t *testing.T) {
	t.Parallel()
	q := &delayedQueue{entered: make(chan struct{})}
	mgr := MakeMessageQueueTriggerManager(loggerfactory.GetLogger(), nil, fv1.MessageQueueTypeKafka, q)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	require.NoError(t, mgr.waitReady(ctx))
	result := make(chan error, 1)
	go func() {
		result <- mgr.RegisterTrigger(&fv1.MessageQueueTrigger{Name: "orders", Namespace: "ns"})
	}()
	<-q.entered
	cancel()
	require.NoError(t, <-done)
	require.ErrorIs(t, <-result, context.Canceled)
	assert.Equal(t, int32(1), q.stopped.Load())
}

type cleanupErrorQueue struct{ fakeMessageQueue }

func (q cleanupErrorQueue) Unsubscribe(sub messageQueue.Subscription) error {
	if err := sub.Stop(); err != nil {
		return err
	}
	<-sub.Done()
	return errors.New("client closed with a cleanup error")
}

func TestManagerCompletedCloseError(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	mgr := MakeMessageQueueTriggerManager(loggerfactory.GetLogger(), nil, fv1.MessageQueueTypeKafka, cleanupErrorQueue{})
	mgr.bind(ctx)
	tr := &fv1.MessageQueueTrigger{Name: "orders", Namespace: "ns"}
	require.NoError(t, mgr.RegisterTrigger(tr))
	tr.Spec.Topic = "replacement"
	require.NoError(t, mgr.RegisterTrigger(tr))
	current := mgr.getTriggerSubscription(tr)
	require.NotNil(t, current)
	assert.Equal(t, tr.Spec.Topic, current.trigger.Spec.Topic)
	cancel()
	<-mgr.stopped
}
