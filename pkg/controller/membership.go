// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"fmt"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	ctrlcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils"
)

// GenerationOrUIDChanged admits spec changes and delete/recreate pairs
// delivered as one update. Status writes leave both fields unchanged.
func GenerationOrUIDChanged() predicate.Predicate {
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		return e.ObjectOld != nil && e.ObjectNew != nil &&
			(e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() || e.ObjectOld.GetUID() != e.ObjectNew.GetUID())
	}}
}

// MembershipPredicate admits an object only when its namespace is in the
// resolver's live tenant set. It is composed onto a reconciler's watch so that,
// with a cluster-wide Fission-CRD cache (the Tier-A dynamic-watch model, where
// the cache holds CRs from every namespace), objects in non-tenant namespaces
// never reach the workqueue.
//
// It reads the live set on every event (a cheap locked map lookup), so a
// namespace onboarded at runtime starts admitting immediately without rebuilding
// the controller, and an offboarded one stops — the heart of zero-restart
// onboarding. It is for namespaced Fission CRDs only: a cluster-scoped object
// (empty namespace) is never in the tenant set and would always be dropped.
func MembershipPredicate(nsr *utils.NamespaceResolver) predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		return obj != nil && nsr.IsTenant(obj.GetNamespace())
	})
}

// RegisterTenantScoped is Register for a namespaced Fission CRD reconciler under
// the multi-namespace model. When the Fission-CRD cache is cluster-wide (dynamic
// OR cluster mode), it composes MembershipPredicate so CRs in non-tenant
// namespaces are dropped before the workqueue; otherwise it is exactly Register.
// Use it ONLY for namespaced Fission CRDs — never cluster-scoped types, whose
// empty namespace would always be dropped.
func RegisterTenantScoped(mgr ctrl.Manager, obj client.Object, reconciler reconcile.Reconciler, name string) error {
	return RegisterTenantScopedWithPredicates(mgr, obj, reconciler, name, 0, predicate.GenerationChangedPredicate{})
}

// RegisterTenantScopedWithConcurrency is RegisterWithConcurrency under the
// multi-namespace model: the default GenerationChangedPredicate plus
// MembershipPredicate when dynamic namespaces are on.
func RegisterTenantScopedWithConcurrency(mgr ctrl.Manager, obj client.Object, reconciler reconcile.Reconciler, name string, maxConcurrent int) error {
	return RegisterTenantScopedWithPredicates(mgr, obj, reconciler, name, maxConcurrent, predicate.GenerationChangedPredicate{})
}

// RegisterTenantScopedWithPredicates is RegisterWithPredicates plus, when dynamic
// namespaces are on, MembershipPredicate ANDed onto the supplied predicates AND a
// FissionTenant watch that re-converges a namespace on onboarding (see
// CompleteTenantScoped). The supplied predicates REPLACE the default
// GenerationChangedPredicate (pass it explicitly if wanted).
func RegisterTenantScopedWithPredicates(mgr ctrl.Manager, obj client.Object, reconciler reconcile.Reconciler, name string, maxConcurrent int, predicates ...predicate.Predicate) error {
	return RegisterTenantScopedWithRawSources(mgr, obj, reconciler, name, maxConcurrent, nil, predicates...)
}

// RegisterTenantScopedWithRawSources is RegisterTenantScopedWithPredicates
// plus raw event sources (e.g. a wake source.Channel whose pushers enqueue a
// reconcile without a CR change — the workflow engine's append-then-wake
// path). The supplied predicates REPLACE the default
// GenerationChangedPredicate, and raw sources bypass predicates entirely
// (their producers already decided the event matters).
func RegisterTenantScopedWithRawSources(mgr ctrl.Manager, obj client.Object, reconciler reconcile.Reconciler, name string, maxConcurrent int, srcs []source.TypedSource[reconcile.Request], predicates ...predicate.Predicate) error {
	b := builder.ControllerManagedBy(mgr).
		For(obj, builder.WithPredicates(tenantScopedPredicates(predicates)...)).
		Named(name)
	for _, src := range srcs {
		b = b.WatchesRawSource(src)
	}
	if maxConcurrent > 0 {
		b = b.WithOptions(ctrlcontroller.Options{MaxConcurrentReconciles: maxConcurrent})
	}
	return CompleteTenantScoped(mgr, b, obj, reconciler)
}

// CompleteTenantScoped adds retryable onboarding to a namespaced resource
// controller. Tenant requests have a name and no namespace. An empty key
// remains available to raw sources such as MCP's withdrawal notification.
func CompleteTenantScoped(mgr ctrl.Manager, b *builder.Builder, proto client.Object, next reconcile.Reconciler) error {
	if !utils.CrdWatchClusterWide() {
		return b.Complete(next)
	}
	r := &tenantReplay{
		cache: mgr.GetCache(), reader: mgr.GetAPIReader(), scheme: mgr.GetScheme(),
		proto: proto, resolver: utils.DefaultNSResolver(), next: next,
	}
	return b.Watches(&fv1.FissionTenant{}, &handler.EnqueueRequestForObject{}, builder.WithPredicates(TenantOnboardPredicate())).
		WatchesRawSource(source.Func(func(_ context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
			// Sources start before workers. Queue staged resources through the
			// same deduplicating queue as their own watch events.
			r.enqueue = q.Add
			return nil
		})).Complete(r)
}

type tenantReplay struct {
	cache, reader client.Reader
	scheme        *runtime.Scheme
	proto         client.Object
	resolver      *utils.NamespaceResolver
	next          reconcile.Reconciler
	enqueue       func(reconcile.Request)
}

func (r *tenantReplay) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	if req.Namespace != "" || req.Name == "" {
		return r.next.Reconcile(ctx, req)
	}
	ft := &fv1.FissionTenant{}
	if err := r.cache.Get(ctx, req.NamespacedName, ft); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	reqs, err := r.staged(ctx, ft)
	if err != nil {
		return reconcile.Result{}, err
	}
	for _, key := range reqs {
		r.enqueue(key)
	}
	return reconcile.Result{}, nil
}

// tenantScopedPredicates appends MembershipPredicate when the Fission-CRD cache is
// cluster-wide (dynamic OR cluster mode), copying rather than mutating the caller's
// slice. Extracted so the composition is unit-testable without a Manager.
func tenantScopedPredicates(predicates []predicate.Predicate) []predicate.Predicate {
	if !utils.CrdWatchClusterWide() {
		return predicates
	}
	out := make([]predicate.Predicate, 0, len(predicates)+1)
	out = append(out, predicates...)
	out = append(out, MembershipPredicate(utils.DefaultNSResolver()))
	return out
}

// TenantOnboardPredicate fires the FissionTenant re-enqueue watch on a tenant's
// creation and replacement. A late finalizer or status update must not
// restore membership after the resolver processes deletion. Offboarding
// just stops admitting new events (the resolver-sync controller drops the
// namespace from the live set), and there is nothing to re-converge. Exported so
// reconcilers that build their own controller (e.g. the executor funcreconciler)
// can wire the same FissionTenant watch as RegisterTenantScoped.
func TenantOnboardPredicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			return e.Object != nil && e.Object.GetDeletionTimestamp().IsZero()
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			// The target namespace is immutable. A coalesced replacement can
			// reuse both name and generation, but has a new UID.
			return e.ObjectNew != nil && e.ObjectNew.GetDeletionTimestamp().IsZero() && GenerationOrUIDChanged().Update(e)
		},
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

// TenantReenqueueHandler maps a current FissionTenant to staged resources.
// Supply an uncached reader for both reads. Manager-backed controllers
// should use CompleteTenantScoped so list failures are retried.
func TenantReenqueueHandler(reader client.Reader, scheme *runtime.Scheme, proto client.Object) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(tenantReenqueueMapFunc(reader, reader, scheme, proto, utils.DefaultNSResolver()))
}

// TenantReenqueueHandlerForManager maps a tenant once. Prefer
// CompleteTenantScoped for controllers that need retries.
// Use the same informer as resolver-sync for the tenant check. Read the
// staged resources directly from the API because their informer may lag.
func TenantReenqueueHandlerForManager(mgr ctrl.Manager, proto client.Object) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(tenantReenqueueMapFunc(mgr.GetCache(), mgr.GetAPIReader(), mgr.GetScheme(), proto, utils.DefaultNSResolver()))
}

func tenantReenqueueMapFunc(cache, reader client.Reader, scheme *runtime.Scheme, proto client.Object, resolver *utils.NamespaceResolver) handler.MapFunc {
	r := tenantReplay{cache: cache, reader: reader, scheme: scheme, proto: proto, resolver: resolver}
	return func(ctx context.Context, tenantObj client.Object) []reconcile.Request {
		ft, ok := tenantObj.(*fv1.FissionTenant)
		if !ok {
			return nil
		}
		reqs, err := r.staged(ctx, ft)
		if err != nil {
			log.FromContext(ctx).Error(err, "listing staged resources", "tenant", ft.Name)
			return nil
		}
		return reqs
	}
}

// Revalidate under the resolver's publication lock. The tenant might
// have been removed or replaced since the worker read its key.
func (r *tenantReplay) staged(ctx context.Context, ft *fv1.FissionTenant) ([]reconcile.Request, error) {
	if ft.Spec.Namespace == "" || !ft.DeletionTimestamp.IsZero() {
		return nil, nil
	}
	ns := ft.Spec.Namespace
	// An old add can be delivered after resolver-sync processed a delete
	// or replacement. Only the current live object may admit the namespace.
	current, err := r.resolver.AddTenantIfCurrent(ns, func() (bool, error) {
		live := &fv1.FissionTenant{}
		if err := r.cache.Get(ctx, client.ObjectKeyFromObject(ft), live); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		return live.UID == ft.UID && live.Spec.Namespace == ns && live.DeletionTimestamp.IsZero(), nil
	})
	if err != nil || !current {
		return nil, err
	}

	gvk, err := apiutil.GVKForObject(r.proto, r.scheme)
	if err != nil {
		return nil, err
	}
	gvk.Kind += "List"
	obj, err := r.scheme.New(gvk)
	if err != nil {
		return nil, err
	}
	list, ok := obj.(client.ObjectList)
	if !ok {
		return nil, fmt.Errorf("%s is not a resource list", gvk)
	}
	if err := r.reader.List(ctx, list, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("listing staged %s in %s: %w", gvk.Kind, ns, err)
	}
	if !r.resolver.IsTenant(ns) {
		return nil, nil
	}
	var reqs []reconcile.Request
	err = apimeta.EachListItem(list, func(o runtime.Object) error {
		m, err := apimeta.Accessor(o)
		if err != nil {
			return err
		}
		reqs = append(reqs, reconcile.Request{Namespace: m.GetNamespace(), Name: m.GetName()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	log.FromContext(ctx).Info("tenant onboarded: re-enqueueing namespace CRs", "namespace", ns, "kind", gvk.Kind, "count", len(reqs))
	return reqs, nil
}
