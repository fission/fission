// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

const routeLabelSelector = "triggerName,triggerNamespace,functionName"

// RouteProvider reconciles the external route object (Ingress, Gateway API
// HTTPRoute, …) that exposes an HTTPTrigger outside the cluster. Providers are
// level-based and idempotent: the router registers all enabled providers and
// calls Reconcile on each for every trigger. A provider creates/updates its
// object only when the trigger requests that provider, and otherwise deletes
// any object it owns for the trigger — so toggling exposure off or switching
// providers self-cleans without the reconciler tracking prior state.
type RouteProvider interface {
	// Name is the provider's RouteConfig.Provider value ("ingress"|"gateway").
	Name() string
	// Reconcile brings this provider's route object for the trigger to its
	// desired state: created/updated when the trigger requests this provider,
	// deleted otherwise.
	Reconcile(ctx context.Context, trigger *fv1.HTTPTrigger) error
	// DeleteForTrigger removes the route only if it belongs to this
	// namespaced trigger. The trigger itself may already be gone.
	DeleteForTrigger(context.Context, types.NamespacedName) error
}

// The router namespace is shared by tenants. Match the labels installed by
// util.GetDeployLabels, including on pre-upgrade routes. The function may
// change during an update, so require the label but not its previous value.
func ownsRoute(obj metav1.Object, key types.NamespacedName) bool {
	labels := obj.GetLabels()
	_, hasFunction := labels["functionName"]
	return hasFunction && key.Namespace != "" && obj.GetName() == key.Name &&
		labels["triggerName"] == key.Name && labels["triggerNamespace"] == key.Namespace &&
		metav1.GetControllerOf(obj) == nil
}

// desiredRouteProvider returns the provider that should own this trigger's
// external route, or "" when the trigger requests none. RouteConfig (the
// forward API) takes precedence over the deprecated CreateIngress flag.
func desiredRouteProvider(trigger *fv1.HTTPTrigger) fv1.RouteProviderType {
	if trigger.Spec.RouteConfig != nil {
		return trigger.Spec.RouteConfig.Provider
	}
	if trigger.Spec.CreateIngress {
		return fv1.RouteProviderIngress
	}
	return ""
}
