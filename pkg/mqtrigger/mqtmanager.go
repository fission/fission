// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mqtrigger

import (
	"context"
	"errors"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	k8sCache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"

	"github.com/go-logr/logr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/mqtrigger/messageQueue"
)

const (
	ADD_TRIGGER requestType = iota
	DELETE_TRIGGER
	GET_TRIGGER_SUBSCRIPTION
	UPDATE_TRIGGER_SUBSCRIPTION
)

type (
	requestType int

	// MessageQueueTriggerManager owns the live message-queue subscriptions. The
	// subscription map is mutated only from the single service() goroutine
	// (serialized via reqChan), so the MessageQueueTriggerReconciler can drive
	// add/update/delete from multiple concurrent reconciles without locking.
	MessageQueueTriggerManager struct {
		logger           logr.Logger
		reqChan          chan request
		triggers         map[string]*triggerSubscription
		fissionClient    versioned.Interface
		messageQueueType fv1.MessageQueueType
		messageQueue     messageQueue.MessageQueue

		// ctx is the leader-scoped parent context for all subscriptions, set by
		// Start (a leader-only Runnable). It outlives any single reconcile so a
		// subscription's consumer goroutine isn't torn down when Reconcile
		// returns, and it is cancelled when this replica loses leadership (or
		// the Manager stops) so a promoted standby doesn't double-consume.
		ctx context.Context
		// ready is closed once ctx is bound and the actor is serving, so a
		// reconcile that races ahead of Start blocks instead of subscribing
		// with a nil context.
		ready   chan struct{}
		stopped chan struct{}
	}

	triggerSubscription struct {
		trigger      fv1.MessageQueueTrigger
		subscription messageQueue.Subscription
	}

	request struct {
		requestType
		triggerSub *triggerSubscription
		respChan   chan response
	}
	response struct {
		err        error
		triggerSub *triggerSubscription
	}
)

// MakeMessageQueueTriggerManager creates the subscription manager. The
// leader-scoped context that bounds subscription lifetime is supplied later by
// Start; reconciles wait (waitReady) until that context is bound.
func MakeMessageQueueTriggerManager(logger logr.Logger,
	fissionClient versioned.Interface,
	mqType fv1.MessageQueueType,
	messageQueue messageQueue.MessageQueue) *MessageQueueTriggerManager {
	return &MessageQueueTriggerManager{
		logger:           logger.WithName("message_queue_trigger_manager"),
		reqChan:          make(chan request),
		triggers:         make(map[string]*triggerSubscription),
		fissionClient:    fissionClient,
		messageQueueType: mqType,
		messageQueue:     messageQueue,
		ready:            make(chan struct{}),
		stopped:          make(chan struct{}),
	}
}

// Start runs the subscription actor as a leader-only Runnable. It binds ctx as
// the subscription parent (so subscriptions are cancelled on leadership loss)
// and returns when ctx is cancelled.
func (mqt *MessageQueueTriggerManager) Start(ctx context.Context) error {
	mqt.logger.Info("starting message queue trigger manager")
	mqt.bind(ctx)
	<-mqt.stopped
	mqt.logger.Info("shutting down message queue trigger manager")
	return nil
}

// bind records the leader-scoped subscription context and starts the request
// actor, then signals readiness. Separated from Start so tests can drive it
// without Start's blocking wait.
func (mqt *MessageQueueTriggerManager) bind(ctx context.Context) {
	mqt.ctx = ctx
	go mqt.service()
	close(mqt.ready)
}

// waitReady blocks until bind has run (leader-scoped ctx set, actor serving) or
// the caller's ctx is cancelled. The reconciler calls this before driving any
// subscribe so it never calls Subscribe with a nil context.
func (mqt *MessageQueueTriggerManager) waitReady(ctx context.Context) error {
	select {
	case <-mqt.ready:
		return mqt.ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (mqt *MessageQueueTriggerManager) service() {
	defer close(mqt.stopped)
	defer func() {
		for key, entry := range mqt.triggers {
			if err := mqt.messageQueue.Unsubscribe(entry.subscription); err != nil {
				mqt.logger.Error(err, "releasing subscription on shutdown", "key", key)
			}
			delete(mqt.triggers, key)
			DecreaseSubscriptionCount()
		}
	}()
	for {
		var req request
		select {
		case <-mqt.ctx.Done():
			return
		case req = <-mqt.reqChan:
		}
		// Cancellation may race the receive. Every accepted request gets
		// exactly one reply, including requests rejected during shutdown.
		if err := mqt.ctx.Err(); err != nil {
			req.respChan <- response{err: err}
			return
		}
		resp := response{triggerSub: nil, err: nil}
		k, err := k8sCache.MetaNamespaceKeyFunc(&req.triggerSub.trigger)
		if err != nil {
			resp.err = err
			req.respChan <- resp
			continue
		}

		switch req.requestType {
		case ADD_TRIGGER:
			if _, ok := mqt.triggers[k]; ok {
				resp.err = ErrTriggerAlreadyExists
			} else {
				mqt.triggers[k] = req.triggerSub
				mqt.logger.V(1).Info("set trigger subscription", "key", k)
				IncreaseSubscriptionCount()
			}
			req.respChan <- resp
		case UPDATE_TRIGGER_SUBSCRIPTION:
			if _, ok := mqt.triggers[k]; ok {
				mqt.triggers[k] = req.triggerSub
				mqt.logger.V(1).Info("updated trigger subscription", "key", k)
			} else {
				resp.err = ErrTriggerSubscriptionNotFound
			}
			req.respChan <- resp
		case GET_TRIGGER_SUBSCRIPTION:
			if _, ok := mqt.triggers[k]; !ok {
				resp.err = ErrTriggerNotFound
			} else {
				resp.triggerSub = mqt.triggers[k]
			}
			req.respChan <- resp
		case DELETE_TRIGGER:
			if _, ok := mqt.triggers[k]; ok {
				delete(mqt.triggers, k)
				mqt.logger.V(1).Info("delete trigger", "key", k)
				DecreaseSubscriptionCount()
			}
			req.respChan <- resp
		}
	}
}

func (mqt *MessageQueueTriggerManager) makeRequest(requestType requestType, triggerSub *triggerSubscription) response {
	respChan := make(chan response)
	select {
	case <-mqt.ctx.Done():
		return response{err: mqt.ctx.Err()}
	case mqt.reqChan <- request{requestType, triggerSub, respChan}:
		// Once accepted, observe the result even if leadership ends.
		// Otherwise both sides might try to release the same subscription.
		return <-respChan
	}
}

func (mqt *MessageQueueTriggerManager) addTrigger(triggerSub *triggerSubscription) error {
	resp := mqt.makeRequest(ADD_TRIGGER, triggerSub)
	return resp.err
}

func (mqt *MessageQueueTriggerManager) getTriggerSubscription(trigger *fv1.MessageQueueTrigger) *triggerSubscription {
	resp := mqt.makeRequest(GET_TRIGGER_SUBSCRIPTION, &triggerSubscription{trigger: *trigger})
	return resp.triggerSub
}

func (mqt *MessageQueueTriggerManager) updateTriggerSubscription(triggerSub *triggerSubscription) error {
	resp := mqt.makeRequest(UPDATE_TRIGGER_SUBSCRIPTION, triggerSub)
	return resp.err
}

func (mqt *MessageQueueTriggerManager) checkTriggerSubscription(trigger *fv1.MessageQueueTrigger) bool {
	return mqt.getTriggerSubscription(trigger) != nil
}

func (mqt *MessageQueueTriggerManager) delTriggerSubscription(trigger *fv1.MessageQueueTrigger) error {
	resp := mqt.makeRequest(DELETE_TRIGGER, &triggerSubscription{trigger: *trigger})
	return resp.err
}

// Owns reports whether this head's manager consumes trigger: a classic
// (non-KEDA) trigger of this head's MESSAGE_QUEUE_TYPE. One classic head runs
// per MQ type (mqtrigger-kafka, mqtrigger-statestore, ...) and all of them
// watch the same CRD, so each must claim only its own type — and never a
// KEDA-kind trigger, which the --mqt_keda scaler manager owns.
func (mqt *MessageQueueTriggerManager) Owns(trigger *fv1.MessageQueueTrigger) bool {
	return trigger.Spec.MqtKind != MqtKindKeda &&
		trigger.Spec.MessageQueueType == mqt.messageQueueType
}

// RegisterTrigger subscribes to (or re-subscribes, on a spec change) the message
// queue for trigger and records the subscription. It is the create/update path
// the reconciler calls; the delete path is unsubscribe. Subscriptions use the
// manager-wide ctx so they survive the reconcile that created them.
func (mqt *MessageQueueTriggerManager) RegisterTrigger(trigger *fv1.MessageQueueTrigger) error {
	previous := mqt.getTriggerSubscription(trigger)
	if err := mqt.ctx.Err(); err != nil {
		return err
	}
	// A delayed retry can arrive after a newer reconcile has succeeded.
	// Keep its live consumer and retry any missed status update. A name
	// and generation can be reused after deletion, so require the UID.
	if previous != nil && trigger.UID != "" && previous.trigger.UID == trigger.UID &&
		previous.trigger.Generation == trigger.Generation {
		select {
		case <-previous.subscription.Done():
			// Replace a stopped consumer even if the spec is unchanged.
		default:
			mqt.markMessageQueueTriggerBound(mqt.ctx, trigger)
			return nil
		}
	}
	if previous != nil {
		if err := mqt.stopSubscription(previous.subscription); err != nil {
			return err
		}
	}

	sub, err := mqt.messageQueue.Subscribe(mqt.ctx, trigger)
	if err == nil && sub == nil {
		err = ErrSubscriptionNil
	}
	if err != nil {
		if previous != nil {
			// The old consumer has stopped. A retry must not close it again.
			err = errors.Join(err, mqt.delTriggerSubscription(trigger))
		}
		mqt.setSubscriptionStatus(mqt.ctx, trigger, fv1.MessageQueueTriggerReasonSubscribeFailed,
			"could not subscribe to topic "+trigger.Spec.Topic, "subscription failed")
		return err
	}
	entry := &triggerSubscription{trigger: *trigger, subscription: sub}
	if previous != nil {
		err = mqt.updateTriggerSubscription(entry)
	} else {
		err = mqt.addTrigger(entry)
	}
	if err != nil {
		// Do not leak a consumer that the manager cannot track.
		return errors.Join(err, mqt.messageQueue.Unsubscribe(sub))
	}
	mqt.markMessageQueueTriggerBound(mqt.ctx, trigger)
	return nil
}

// A client close can report an error after the consumer has fully stopped.
// Retrying that same close cannot restore it and would block its replacement.
func (mqt *MessageQueueTriggerManager) stopSubscription(sub messageQueue.Subscription) error {
	err := mqt.messageQueue.Unsubscribe(sub)
	if err != nil {
		select {
		case <-sub.Done():
			mqt.logger.Error(err, "subscription stopped with a cleanup error")
			return nil
		default:
		}
	}
	return err
}

// unsubscribe tears down the subscription for a deleted (or no-longer-owned)
// MessageQueueTrigger, identified by name (a delete reconcile only has the
// NamespacedName). It reports whether a subscription was actually removed —
// false with a nil error is the no-op case (this head never held one).
func (mqt *MessageQueueTriggerManager) unsubscribe(key types.NamespacedName) (bool, error) {
	stub := &fv1.MessageQueueTrigger{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}
	sub := mqt.getTriggerSubscription(stub)
	if sub == nil {
		return false, nil
	}
	if err := mqt.stopSubscription(sub.subscription); err != nil {
		mqt.logger.Error(err, "failed to unsubscribe from message queue trigger", "trigger_name", key.Name)
		return false, err
	}
	if err := mqt.delTriggerSubscription(stub); err != nil {
		mqt.logger.Error(err, "error deleting message queue trigger subscription", "trigger_name", key.Name)
		return false, err
	}
	mqt.logger.Info("message queue trigger deleted", "trigger_name", key.Name)
	return true, nil
}

// markMessageQueueTriggerNotOwned clears the previous generation's status
// when this head releases a trigger that moved to a different provider.
func (mqt *MessageQueueTriggerManager) markMessageQueueTriggerNotOwned(ctx context.Context, trigger *fv1.MessageQueueTrigger) {
	mqt.setSubscriptionStatus(ctx, trigger, fv1.MessageQueueTriggerReasonNotOwned,
		"subscription released: trigger moved to MQ type "+string(trigger.Spec.MessageQueueType)+"/"+trigger.Spec.MqtKind,
		"not dispatching: waiting for the owning head to subscribe")
}

func (mqt *MessageQueueTriggerManager) markMessageQueueTriggerBound(ctx context.Context, trigger *fv1.MessageQueueTrigger) {
	mqt.setSubscriptionStatus(ctx, trigger, fv1.MessageQueueTriggerReasonSubscribed,
		"subscribed to topic "+trigger.Spec.Topic, "trigger is dispatching messages")
}

// Status is best-effort. Recheck ownership on every conflict so a stale
// reconcile cannot report success for a different object or specification.
func (mqt *MessageQueueTriggerManager) setSubscriptionStatus(ctx context.Context, trigger *fv1.MessageQueueTrigger, reason, binding, ready string) {
	if mqt.fissionClient == nil {
		return
	}
	status := metav1.ConditionFalse
	if reason == fv1.MessageQueueTriggerReasonSubscribed {
		status = metav1.ConditionTrue
	}
	wantBind := metav1.Condition{
		Type: fv1.MessageQueueTriggerConditionBindingReady, Status: status,
		ObservedGeneration: trigger.Generation, Reason: reason, Message: binding,
	}
	wantReady := metav1.Condition{
		Type: fv1.MessageQueueTriggerConditionReady, Status: status,
		ObservedGeneration: trigger.Generation, Reason: reason, Message: ready,
	}
	api := mqt.fissionClient.CoreV1().MessageQueueTriggers(trigger.Namespace)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur, err := api.Get(ctx, trigger.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if cur.UID != trigger.UID || cur.Generation != trigger.Generation || cur.DeletionTimestamp != nil {
			return nil
		}
		if reason == fv1.MessageQueueTriggerReasonNotOwned {
			// The new owner may already have reported this generation.
			for _, typ := range []string{wantBind.Type, wantReady.Type} {
				if c := conditions.Find(cur.Status.Conditions, typ); c != nil && c.ObservedGeneration == cur.Generation {
					return nil
				}
			}
		}
		if conditions.IsAt(cur.Status.Conditions, wantBind) && conditions.IsAt(cur.Status.Conditions, wantReady) {
			return nil
		}
		conditions.Set(&cur.Status.Conditions, wantBind)
		conditions.Set(&cur.Status.Conditions, wantReady)
		_, err = api.UpdateStatus(ctx, cur, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		mqt.logger.V(1).Info("mqtrigger status: update failed", "name", trigger.Name, "namespace", trigger.Namespace, "error", err)
	}
}
