// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mqtrigger

import (
	"context"
	"reflect"
	"sync"

	"github.com/go-logr/logr"
	kedaClient "github.com/kedacore/keda/v2/pkg/generated/clientset/versioned"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// scalerReconciler keeps the KEDA objects (ScaledObject, Deployment,
// TriggerAuthentication) that back a keda-kind MessageQueueTrigger in sync with
// the MessageQueueTrigger CRDs. The watch admits UID and generation changes.
// Cache only successful reconciles, so partial failures remain retryable.
type scalerReconciler struct {
	logger     logr.Logger
	client     client.Client
	kedaClient kedaClient.Interface
	kubeClient kubernetes.Interface
	routerURL  string

	// mu protects the last successful reconcile per name across workers.
	// Controller-runtime serializes reconciles for each individual name.
	mu       sync.Mutex
	lastSeen map[types.NamespacedName]*fv1.MessageQueueTrigger
}

// newScalerReconciler builds the reconciler. client is the Manager's
// cache-backed client; kedaClient/kubeClient drive the actual KEDA object
// create/update side effects; routerURL is the connector deployments'
// HTTP_ENDPOINT target.
func newScalerReconciler(logger logr.Logger, client client.Client, kedaClient kedaClient.Interface, kubeClient kubernetes.Interface, routerURL string) *scalerReconciler {
	return &scalerReconciler{
		logger:     logger.WithName("mqt_keda_scaler_reconciler"),
		client:     client,
		kedaClient: kedaClient,
		kubeClient: kubeClient,
		routerURL:  routerURL,
		lastSeen:   make(map[types.NamespacedName]*fv1.MessageQueueTrigger),
	}
}

func (r *scalerReconciler) getLastSeen(key types.NamespacedName) *fv1.MessageQueueTrigger {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastSeen[key]
}

func (r *scalerReconciler) setLastSeen(key types.NamespacedName, mqt *fv1.MessageQueueTrigger) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastSeen[key] = mqt
}

func (r *scalerReconciler) forgetLastSeen(key types.NamespacedName) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.lastSeen, key)
}

func (r *scalerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	mqt := &fv1.MessageQueueTrigger{}
	if err := r.client.Get(ctx, req.NamespacedName, mqt); err != nil {
		if apierrors.IsNotFound(err) {
			// Deleted: the KEDA objects are garbage-collected via their
			// OwnerReferences to the MQT (the original handler had no
			// DeleteFunc). Just drop the last-seen entry.
			r.forgetLastSeen(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	old := r.getLastSeen(req.NamespacedName)

	if mqt.DeletionTimestamp != nil {
		r.forgetLastSeen(req.NamespacedName)
		return ctrl.Result{}, nil
	}
	if old != nil && old.UID == mqt.UID && reflect.DeepEqual(old.Spec, mqt.Spec) {
		return ctrl.Result{}, nil
	}
	if err := reconcileKedaObjects(ctx, r.logger, r.kedaClient, r.kubeClient, mqt, r.routerURL); err != nil {
		// A partial write must be repaired even if the spec reverts before retry.
		r.forgetLastSeen(req.NamespacedName)
		return ctrl.Result{}, err
	}
	r.setLastSeen(req.NamespacedName, mqt.DeepCopy())
	return ctrl.Result{}, nil
}
