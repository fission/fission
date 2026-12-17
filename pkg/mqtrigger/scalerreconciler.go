// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mqtrigger

import (
	"context"
	"reflect"
	"sync"
	"time"

	"github.com/go-logr/logr"
	kedaClient "github.com/kedacore/keda/v2/pkg/generated/clientset/versioned"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils"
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

// Only the trigger has a watch. Check its children periodically without
// adding cluster-wide watches for Deployments and KEDA objects.
const scalerCheckInterval = 5 * time.Minute

func checkScalerChild[T metav1.Object](ctx context.Context, api scalerResource[T], tr *fv1.MessageQueueTrigger, name string) (bool, error) {
	obj, err := api.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return ownedByTrigger(obj, tr) && obj.GetDeletionTimestamp() == nil, nil
}

// Avoid fetching secret data or writing resources on a healthy check.
func (r *scalerReconciler) childrenPresent(ctx context.Context, tr *fv1.MessageQueueTrigger) (bool, error) {
	if ok, err := checkScalerChild(ctx, r.kubeClient.AppsV1().Deployments(tr.Namespace), tr, tr.Name); err != nil || !ok {
		return ok, err
	}
	api := r.kedaClient.KedaV1alpha1()
	if ok, err := checkScalerChild(ctx, api.ScaledObjects(tr.Namespace), tr, tr.Name); err != nil || !ok {
		return ok, err
	}
	if tr.Spec.Secret != "" {
		return checkScalerChild(ctx, api.TriggerAuthentications(tr.Namespace), tr, authTriggerName(tr.Name))
	}
	return true, nil
}

func (r *scalerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	// A scheduled check bypasses the watch predicate. Stop after offboarding.
	if utils.CrdWatchClusterWide() && !utils.DefaultNSResolver().IsTenant(req.Namespace) {
		r.forgetLastSeen(req.NamespacedName)
		return ctrl.Result{}, nil
	}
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
	var next ctrl.Result
	if mqt.Spec.MqtKind == MqtKindKeda {
		next.RequeueAfter = scalerCheckInterval
	}
	if old != nil && old.UID == mqt.UID && reflect.DeepEqual(old.Spec, mqt.Spec) {
		if mqt.Spec.MqtKind != MqtKindKeda {
			return ctrl.Result{}, nil
		}
		ok, err := r.childrenPresent(ctx, mqt)
		if err != nil {
			return ctrl.Result{}, err
		}
		if ok {
			return next, nil
		}
	}
	if err := reconcileKedaObjects(ctx, r.logger, r.kedaClient, r.kubeClient, mqt, r.routerURL); err != nil {
		// A partial write must be repaired even if the spec reverts before retry.
		r.forgetLastSeen(req.NamespacedName)
		return ctrl.Result{}, err
	}
	r.setLastSeen(req.NamespacedName, mqt.DeepCopy())
	return next, nil
}
