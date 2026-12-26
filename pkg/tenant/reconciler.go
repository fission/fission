// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package tenant implements the fission-bundle --tenantController subsystem: the
// lifecycle controller for multi-namespace tenancy (docs/multiple-namespace).
// It reconciles FissionTenant CRs (and Namespaces labelled fission.io/enabled)
// into the live resource-namespace set, provisions per-namespace RBAC, service
// accounts, and the derived HMAC auth-key Secret for the fetcher/builder (tearing
// them down on offboard via a finalizer), and reports readiness. In cluster mode
// it auto-onboards every namespace instead of requiring an explicit FissionTenant.
package tenant

import (
	"context"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	corev1 "k8s.io/api/core/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/controller"
	"github.com/fission/fission/pkg/utils"
)

const (
	// EnabledLabel on a Namespace is an explicit Fission-tenancy membership
	// override. In dynamic mode "true" opts a namespace IN (the controller
	// materializes it into a FissionTenant; one-way ignition — removing the label
	// never deletes the CR, see prd.md §6.2). In cluster mode, where every
	// namespace is auto-onboarded by default, "false" opts a namespace OUT: the
	// controller skips it and, if it was already auto-onboarded, offboards it.
	EnabledLabel = "fission.io/enabled"
	// EnabledLabelOptOut is the EnabledLabel value that excludes a namespace from
	// cluster-mode auto-onboarding.
	EnabledLabelOptOut = "false"

	// managedByAnnotation records how a FissionTenant came to exist: "label"
	// (materialized from EnabledLabel) vs a user/helm-authored CR. Only
	// label-managed CRs carry it. The key is the shared fission.io/managed-by
	// constant; the values here are provenance-specific (label/helm/user).
	managedByAnnotation = fv1.MANAGED_BY_LABEL
	managedByLabel      = "label"

	// tenantFinalizer guards teardown of the per-namespace RBAC the controller
	// provisions, so it is removed before the FissionTenant object disappears.
	tenantFinalizer = "fission.io/tenant-cleanup"

	// Condition reasons.
	ReasonOnboarded            = "Onboarded"
	ReasonNamespaceNotFound    = "NamespaceNotFound"
	ReasonRolesApplied         = "RolesApplied"
	ReasonServiceAccountsReady = "ServiceAccountsReady"
	ReasonProvisioningFailed   = "ProvisioningFailed"
	ReasonKeysDerived          = "KeysDerived"
)

// TenantReconciler reconciles FissionTenant CRs into the live resolver set and
// reports a Ready condition. It runs on the leader-elected --tenantController
// Manager (it writes status). The resolver drive is additive over the
// env-seeded set (utils.GetNamespaces) so an empty tenant list never wipes the
// env default.
type TenantReconciler struct {
	logger   logr.Logger
	client   client.Client
	resolver *utils.NamespaceResolver
	// master is the internal-auth master secret used to derive per-namespace
	// keys. Empty (internalAuth disabled) skips auth-key provisioning.
	master []byte
	// releaseNamespace is the install namespace where the executor/buildermgr SAs
	// live; it is the subject namespace for the workload RoleBindings provisioned
	// into each tenant namespace. Empty skips that binding (static Roles apply).
	releaseNamespace string
	policyNamespace  string
	policyReader     client.Reader
}

func (r *TenantReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ft := &fv1.FissionTenant{}
	if err := r.client.Get(ctx, req.NamespacedName, ft); err != nil {
		if apierrors.IsNotFound(err) {
			// Deleted: re-derive the live set without it.
			return ctrl.Result{}, r.syncResolver(ctx)
		}
		return ctrl.Result{}, err
	}

	// Offboard: tear down the per-namespace RBAC the controller provisioned, then
	// release the finalizer so the object can be removed. User Functions are left
	// in place (disabling onboarding is not deleting content).
	if !ft.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(ft, tenantFinalizer) {
			if err := DeleteNamespaceRBAC(ctx, r.client, ft.Spec.Namespace); err != nil {
				return ctrl.Result{}, err
			}
			controllerutil.RemoveFinalizer(ft, tenantFinalizer)
			if err := r.client.Update(ctx, ft); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, r.syncResolver(ctx)
	}
	// Add the cleanup finalizer before provisioning, so teardown always runs.
	if controllerutil.AddFinalizer(ft, tenantFinalizer) {
		if err := r.client.Update(ctx, ft); err != nil {
			return ctrl.Result{}, err
		}
	}
	ft.Status.ObservedGeneration = ft.Generation

	target := &corev1.Namespace{}
	err := r.client.Get(ctx, types.NamespacedName{Name: ft.Spec.Namespace}, target)
	switch {
	case apierrors.IsNotFound(err):
		controller.SetConditions(ctx, r.logger, r.client, ft, metav1.Condition{
			Type:    fv1.FissionTenantConditionReady,
			Status:  metav1.ConditionFalse,
			Reason:  ReasonNamespaceNotFound,
			Message: fmt.Sprintf("namespace %q does not exist", ft.Spec.Namespace),
		})
		// Still sync: the tenant is declared even if its namespace is absent, but
		// a missing namespace contributes nothing to watch.
		return ctrl.Result{}, r.syncResolver(ctx)
	case err != nil:
		return ctrl.Result{}, err
	}

	// Namespace exists: provision the per-namespace RBAC + service accounts the
	// fetcher/builder need (idempotent; the runtime equivalent of the chart's
	// _function-access-role.tpl). Ready gates on it. The provisioned objects are
	// owned by this FissionTenant (a GC backstop in case the finalizer is bypassed
	// by a force-delete).
	owner := metav1.OwnerReference{
		APIVersion: "fission.io/v1",
		Kind:       "FissionTenant",
		Name:       ft.Name,
		UID:        ft.UID,
	}
	if err := r.ensurePolicy(ctx, ft.Spec.Namespace, owner); err != nil {
		controller.SetConditions(ctx, r.logger, r.client, ft, metav1.Condition{
			Type: fv1.FissionTenantConditionReady, Status: metav1.ConditionFalse,
			Reason: ReasonProvisioningFailed, Message: err.Error(),
		})
		return ctrl.Result{}, fmt.Errorf("ensuring tenant specialization policy: %w", err)
	}
	if err := EnsureNamespaceRBAC(ctx, r.client, ft.Spec.Namespace, r.releaseNamespace, owner); err != nil {
		controller.SetConditions(ctx, r.logger, r.client, ft, metav1.Condition{
			Type:    fv1.FissionTenantConditionRBACProvisioned,
			Status:  metav1.ConditionFalse,
			Reason:  ReasonProvisioningFailed,
			Message: err.Error(),
		})
		return ctrl.Result{}, fmt.Errorf("provisioning RBAC for tenant %q: %w", ft.Spec.Namespace, err)
	}
	// Provision the per-namespace derived-key auth Secret (no-op when internalAuth
	// is disabled / master is empty).
	if err := EnsureNamespaceAuthSecret(ctx, r.client, r.master, ft.Spec.Namespace); err != nil {
		controller.SetConditions(ctx, r.logger, r.client, ft, metav1.Condition{
			Type:    fv1.FissionTenantConditionAuthKeyProvisioned,
			Status:  metav1.ConditionFalse,
			Reason:  ReasonProvisioningFailed,
			Message: err.Error(),
		})
		return ctrl.Result{}, fmt.Errorf("provisioning auth secret for tenant %q: %w", ft.Spec.Namespace, err)
	}

	conds := []metav1.Condition{
		{
			Type:    fv1.FissionTenantConditionRBACProvisioned,
			Status:  metav1.ConditionTrue,
			Reason:  ReasonRolesApplied,
			Message: "per-namespace RBAC provisioned",
		},
		{
			Type:    fv1.FissionTenantConditionServiceAccountsReady,
			Status:  metav1.ConditionTrue,
			Reason:  ReasonServiceAccountsReady,
			Message: "fetcher and builder service accounts present",
		},
	}
	if len(r.master) > 0 {
		conds = append(conds, metav1.Condition{
			Type:    fv1.FissionTenantConditionAuthKeyProvisioned,
			Status:  metav1.ConditionTrue,
			Reason:  ReasonKeysDerived,
			Message: "per-namespace internal-auth keys provisioned",
		})
	}
	conds = append(conds, metav1.Condition{
		Type:    fv1.FissionTenantConditionReady,
		Status:  metav1.ConditionTrue,
		Reason:  ReasonOnboarded,
		Message: fmt.Sprintf("namespace %q is onboarded", ft.Spec.Namespace),
	})
	controller.SetConditions(ctx, r.logger, r.client, ft, conds...)
	if r.policyReader != nil {
		// Check for deletion or drift without a cluster-wide policy informer.
		return ctrl.Result{RequeueAfter: time.Minute}, r.syncResolver(ctx)
	}
	return ctrl.Result{}, r.syncResolver(ctx)
}

// syncResolver sets the live resource-namespace set to the union of the
// env-seeded namespaces and every FissionTenant's spec.namespace. Listing on each
// reconcile is cheap (tenants number in the tens) and makes deletes
// self-correcting. It shares SyncResolverFromTenants with the data-plane
// resolver-sync so the controller and every other process compute the set
// identically.
func (r *TenantReconciler) syncResolver(ctx context.Context) error {
	return SyncResolverFromTenants(ctx, r.client, r.resolver)
}

// namespaceToRequests maps a Namespace event to reconcile requests for every
// FissionTenant whose spec.namespace matches, so a tenant's Ready condition and
// the resolver set re-converge when its namespace is created or deleted out of
// band (the Ready condition is a function of namespace existence, external state
// the FissionTenant watch alone cannot observe).
func (r *TenantReconciler) namespaceToRequests(ctx context.Context, obj client.Object) []ctrl.Request {
	list := &fv1.FissionTenantList{}
	if err := r.client.List(ctx, list); err != nil {
		// This mapper is the only path that re-converges a tenant's Ready condition
		// on namespace create/delete; a persistent List failure silently strands
		// tenants at NamespaceNotFound, so surface it at Error (not V(1)).
		r.logger.Error(err, "namespace-to-tenant mapping: list failed", "namespace", obj.GetName())
		return nil
	}
	var reqs []ctrl.Request
	for i := range list.Items {
		if list.Items[i].Spec.Namespace == obj.GetName() {
			reqs = append(reqs, ctrl.Request{NamespacedName: types.NamespacedName{Name: list.Items[i].Name}})
		}
	}
	return reqs
}

// NamespaceReconciler materializes a Namespace into a FissionTenant CR. In the
// default (dynamic) mode it is the "label is sugar" ignition path: it materializes
// only Namespaces labelled fission.io/enabled=true. In cluster (trusted-cluster)
// mode autoOnboardAll is set and it materializes EVERY non-system namespace — the
// auto-onboarding that lets functions run in any namespace with no FissionTenant
// CR ceremony. Either way it only ever creates, never deletes.
type NamespaceReconciler struct {
	logger logr.Logger
	client client.Client
	// autoOnboardAll (cluster mode) materializes every non-system namespace,
	// ignoring the fission.io/enabled label.
	autoOnboardAll bool
	// releaseNamespace is the control-plane install namespace, excluded from
	// auto-onboarding (it runs no functions). Empty when not in cluster mode.
	releaseNamespace string
}

func (r *NamespaceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	target := &corev1.Namespace{}
	if err := r.client.Get(ctx, req.NamespacedName, target); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if r.autoOnboardAll {
		// Cluster mode: onboard every namespace except Kubernetes system namespaces
		// and the control-plane namespace, which never run function/builder pods.
		if isExcludedFromAutoOnboard(target.Name, r.releaseNamespace) {
			return ctrl.Result{}, nil
		}
		// Explicit operator opt-out: skip onboarding, and offboard the namespace if
		// the controller had already auto-onboarded it (so labelling a live
		// namespace fission.io/enabled=false tears its Fission RBAC/keys down).
		if target.Labels[EnabledLabel] == EnabledLabelOptOut {
			return r.offboardManaged(ctx, target.Name)
		}
	} else if target.Labels[EnabledLabel] != "true" {
		return ctrl.Result{}, nil
	}

	// Already onboarded by some FissionTenant (label-born or user-authored under
	// any name)? Then there is nothing to materialize — UNLESS the matching CR is a
	// controller-managed one owned by a DIFFERENT (deleted) instance of this
	// namespace: the delete-recreate race, where a same-named namespace is recreated
	// before owner-reference GC has reaped the old CR. That stale CR is about to be
	// GC'd, leaving the new namespace stranded with no FissionTenant and no event to
	// retry, so requeue to re-materialize once it clears.
	list := &fv1.FissionTenantList{}
	if err := r.client.List(ctx, list); err != nil {
		return ctrl.Result{}, err
	}
	for i := range list.Items {
		ft := &list.Items[i]
		if ft.Spec.Namespace != target.Name {
			continue
		}
		// A managed CR from a deleted namespace instance (stale owner UID), or one
		// currently being deleted (e.g. just offboarded via the opt-out label and
		// now re-enabled), is transient — requeue so we re-materialize for the
		// current, enabled namespace once it clears.
		if isStaleManagedTenant(ft, target.UID) || !ft.DeletionTimestamp.IsZero() {
			return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
		}
		return ctrl.Result{}, nil
	}

	ft := &fv1.FissionTenant{
		ObjectMeta: metav1.ObjectMeta{
			Name:        target.Name,
			Annotations: map[string]string{managedByAnnotation: managedByLabel},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "v1",
				Kind:       "Namespace",
				Name:       target.Name,
				UID:        target.UID,
			}},
		},
		Spec: fv1.FissionTenantSpec{Namespace: target.Name},
	}
	if err := r.client.Create(ctx, ft); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// A same-named CR exists but didn't match the list above (informer lag);
			// requeue so the stale-vs-live check runs against the fresh object.
			return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
		}
		r.logger.Error(err, "failed to materialize FissionTenant", "namespace", target.Name)
		return ctrl.Result{}, err
	}
	r.logger.Info("materialized FissionTenant for namespace", "namespace", target.Name, "autoOnboard", r.autoOnboardAll)
	return ctrl.Result{}, nil
}

// offboardManaged deletes the controller-managed FissionTenant for namespace (if
// any), used when a cluster-mode namespace is explicitly opted out with
// fission.io/enabled=false. Deleting the CR runs the TenantReconciler's offboard
// finalizer (tears down the per-namespace RBAC + key Secret and drops the
// namespace from the resolver). A user/helm-authored FissionTenant is left
// untouched — the opt-out label only governs auto-onboarded namespaces; an
// operator who authored a CR manages it explicitly via `fission tenant disable`.
func (r *NamespaceReconciler) offboardManaged(ctx context.Context, namespace string) (ctrl.Result, error) {
	list := &fv1.FissionTenantList{}
	if err := r.client.List(ctx, list); err != nil {
		return ctrl.Result{}, err
	}
	for i := range list.Items {
		ft := &list.Items[i]
		if ft.Spec.Namespace != namespace {
			continue
		}
		if ft.Annotations[managedByAnnotation] != managedByLabel {
			return ctrl.Result{}, nil // user-authored: respect it, don't auto-offboard
		}
		if !ft.DeletionTimestamp.IsZero() {
			return ctrl.Result{}, nil // already offboarding
		}
		if err := r.client.Delete(ctx, ft); err != nil && !apierrors.IsNotFound(err) {
			r.logger.Error(err, "failed to offboard opted-out namespace", "namespace", namespace)
			return ctrl.Result{}, err
		}
		r.logger.Info("offboarded namespace via fission.io/enabled=false opt-out", "namespace", namespace)
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, nil // not onboarded; nothing to offboard
}

// isStaleManagedTenant reports whether ft is a controller-managed FissionTenant
// left behind by a deleted instance of namespace nsUID — i.e. it is managed by us
// and carries a Namespace owner reference whose UID differs from the current
// namespace's. A user-authored CR (no managed annotation) or one owned by the
// current namespace is NOT stale.
func isStaleManagedTenant(ft *fv1.FissionTenant, nsUID types.UID) bool {
	if ft.Annotations[managedByAnnotation] != managedByLabel {
		return false
	}
	for _, o := range ft.OwnerReferences {
		if o.Kind == "Namespace" {
			return o.UID != nsUID
		}
	}
	return false
}

// isExcludedFromAutoOnboard reports whether a namespace must NOT be auto-onboarded
// in cluster mode: the Kubernetes system namespaces (which never run Fission
// workloads) and the control-plane install namespace. Everything else is fair game
// — cluster mode's premise is that every other namespace may run functions.
func isExcludedFromAutoOnboard(namespace, releaseNamespace string) bool {
	// kube-system, kube-public, and kube-node-lease run no Fission workloads.
	switch namespace {
	case metav1.NamespaceSystem, metav1.NamespacePublic, "kube-node-lease":
		return true
	}
	return releaseNamespace != "" && namespace == releaseNamespace
}
