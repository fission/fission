// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"fmt"
	"maps"
	"os"
	"reflect"

	"github.com/go-logr/logr"
	networkingv1 "k8s.io/api/networking/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/source"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/router/util"
	"github.com/fission/fission/pkg/utils"
)

var podNamespace string

func init() {
	podNamespace = os.Getenv("POD_NAMESPACE")
	if podNamespace == "" {
		podNamespace = "fission"
	}
}

// ingressRouteProvider exposes HTTPTriggers through networking.k8s.io Ingress
// objects. It is the RouteProvider implementation for the deprecated Ingress
// path and also serves RouteConfig.Provider == "ingress". Ingresses live in
// podNamespace (which must equal the router's namespace) and are named after
// the trigger.
type ingressRouteProvider struct {
	logger     logr.Logger
	kubeClient kubernetes.Interface
	namespace  string
	cache      client.Reader
}

func newIngressRouteProvider(logger logr.Logger, kubeClient kubernetes.Interface) *ingressRouteProvider {
	return &ingressRouteProvider{
		logger:     logger.WithName("ingress_provider"),
		kubeClient: kubeClient,
		namespace:  podNamespace,
	}
}

func (p *ingressRouteProvider) Name() string { return string(fv1.RouteProviderIngress) }

// Reconcile brings the Ingress for a trigger to its desired state (level-based):
// create it when the trigger requests the ingress provider and it is missing,
// update it when its spec drifts, and delete it when the trigger requests a
// different provider or no external route.
func (p *ingressRouteProvider) Reconcile(ctx context.Context, trigger *fv1.HTTPTrigger) error {
	if desiredRouteProvider(trigger) != fv1.RouteProviderIngress {
		return p.DeleteForTrigger(ctx, client.ObjectKeyFromObject(trigger))
	}

	desired := util.GetIngressSpec(p.namespace, trigger)
	existing, err := p.kubeClient.NetworkingV1().Ingresses(p.namespace).Get(ctx, trigger.Name, v1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		_, err := p.kubeClient.NetworkingV1().Ingresses(p.namespace).Create(ctx, desired, v1.CreateOptions{})
		if err != nil {
			return err
		}
		p.logger.V(1).Info("created ingress successfully for trigger", "trigger", trigger.Name)
		return nil
	}
	if err != nil {
		return err
	}

	if !ownsRoute(existing, client.ObjectKeyFromObject(trigger)) {
		return fmt.Errorf("ingress %s/%s does not belong to HTTPTrigger %s/%s", p.namespace, trigger.Name, trigger.Namespace, trigger.Name)
	}

	changes := false
	if !reflect.DeepEqual(existing.Annotations, desired.Annotations) {
		if existing.Annotations == nil || desired.Annotations == nil {
			existing.Annotations = desired.Annotations
		} else {
			maps.Copy(existing.Annotations, desired.Annotations)
		}
		changes = true
	}
	if !reflect.DeepEqual(existing.Spec, desired.Spec) {
		existing.Spec = desired.Spec
		changes = true
	}
	if changes {
		if _, err := p.kubeClient.NetworkingV1().Ingresses(p.namespace).Update(ctx, existing, v1.UpdateOptions{}); err != nil {
			return err
		}
		p.logger.V(1).Info("updated ingress successfully for trigger", "trigger", trigger.Name)
	}
	return nil
}

// A delayed create can arrive after the trigger switched providers or
// disappeared. Recheck the owner when the object enters the filtered cache.
func ingressSource(mgr ctrl.Manager) source.Source {
	return source.Kind(mgr.GetCache(), &networkingv1.Ingress{}, handler.TypedFuncs[*networkingv1.Ingress, ctrl.Request]{CreateFunc: enqueueIngressOwner})
}

func enqueueIngressOwner(_ context.Context, e event.TypedCreateEvent[*networkingv1.Ingress], q workqueue.TypedRateLimitingInterface[ctrl.Request]) {
	enqueueRouteOwner(e.Object, q)
}

func enqueueRouteOwner(obj v1.Object, q workqueue.TypedRateLimitingInterface[ctrl.Request]) {
	key := types.NamespacedName{Namespace: obj.GetLabels()["triggerNamespace"], Name: obj.GetName()}
	if ownsRoute(obj, key) && (utils.ClusterTenancyEnabled() || utils.DefaultNSResolver().IsTenant(key.Namespace)) {
		q.Add(ctrl.Request{NamespacedName: key})
	}
}

func (p *ingressRouteProvider) DeleteForTrigger(ctx context.Context, key types.NamespacedName) error {
	ingresses := p.kubeClient.NetworkingV1().Ingresses(p.namespace)
	obj := &networkingv1.Ingress{}
	var err error
	if p.cache != nil {
		err = p.cache.Get(ctx, client.ObjectKey{Namespace: p.namespace, Name: key.Name}, obj)
	} else {
		obj, err = ingresses.Get(ctx, key.Name, v1.GetOptions{})
	}
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	if !ownsRoute(obj, key) {
		return nil
	}
	return client.IgnoreNotFound(ingresses.Delete(ctx, key.Name, v1.DeleteOptions{
		Preconditions: &v1.Preconditions{UID: &obj.UID, ResourceVersion: &obj.ResourceVersion},
	}))
}
