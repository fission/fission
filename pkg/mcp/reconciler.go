// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/controller"
	"github.com/fission/fission/pkg/versioning"
)

// errAliasUnresolved marks resolveEntry's "the alias exists but has nothing
// resolvable behind it right now" outcome: the FunctionAlias/FunctionVersion
// isn't found yet, or the alias has never resolved a target
// (Spec.Version/Status.ResolvedVersion both empty). It is never a
// reconcile-ending error -- Reconcile handles it by keeping the last-known
// entry serving (or, if there is none yet, falling back to the live
// function's own Tool config) rather than failing or removing the tool.
var errAliasUnresolved = errors.New("function alias has not resolved a target yet")

// A known incompatible target must withdraw the previous tool. It differs
// from a missing target, which can be a temporary informer miss.
var errAliasToolUnavailable = errors.New("alias target does not expose this function as a tool")

// FunctionToolReconciler keeps the in-memory tool registry and the shared MCP
// server's tool set in sync with the Function CRDs. It mirrors the timer's
// reconciler: cache-backed client.Get, IsNotFound → remove, and a best-effort
// ToolExposed status condition. The UID and generation filter drops the status-only updates this reconciler writes.
//
// It runs on every replica (no leader election): each replica serves tools/list
// from its own registry, so each must reconcile. The work is idempotent registry
// mutation, so concurrent replicas do not conflict.
type FunctionToolReconciler struct {
	logger logr.Logger
	client client.Client
	reg    *Registry
	server *Server

	// Owned by the single Function worker. Retain only keys, since the
	// Function, alias or snapshot can change while a name is contested.
	waiting  map[types.NamespacedName]string
	enqueue  func(ctrl.Request)
	isTenant func(string) bool // nil for a namespace-scoped cache
}

func (r *FunctionToolReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if r.isTenant != nil && req.NamespacedName == (types.NamespacedName{}) {
		r.withdrawInactive()
		return ctrl.Result{}, nil
	}
	delete(r.waiting, req.NamespacedName)
	// An alias notification or a name retry can outlive tenant membership.
	if r.isTenant != nil && !r.isTenant(req.Namespace) {
		r.removeTool(req.NamespacedName)
		return ctrl.Result{}, nil
	}
	fn := &fv1.Function{}
	if err := r.client.Get(ctx, req.NamespacedName, fn); err != nil {
		if apierrors.IsNotFound(err) {
			r.removeTool(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// An opt-out must clear stale success and conflict conditions, including
	// after a restart when the local registry may already be empty.
	if fn.Spec.Tool == nil {
		r.removeTool(req.NamespacedName)
		if conditions.Delete(&fn.Status.Conditions, fv1.FunctionConditionToolExposed) {
			return ctrl.Result{}, client.IgnoreNotFound(r.client.Status().Update(ctx, fn))
		}
		return ctrl.Result{}, nil
	}

	entry, err := r.resolveEntry(ctx, fn)
	// Report when the tool uses the live configuration during an alias miss.
	fallback := false
	if errors.Is(err, errAliasUnresolved) {
		if r.reg.hasResolvedAlias(req.NamespacedName, fn.UID, fn.Spec.Tool.Alias) {
			// A temporary miss can reuse a snapshot only for the same Function and alias.
			r.logger.V(1).Info("alias target unresolved; keeping last-known tool entry",
				"function", req.NamespacedName, "alias", fn.Spec.Tool.Alias)
			return ctrl.Result{}, nil
		}
		// Route directly to the live Function until this alias resolves.
		entry = toolEntryFromFunction(fn)
		entry.Alias = ""
		fallback = true
	} else if errors.Is(err, errAliasToolUnavailable) {
		r.removeTool(req.NamespacedName)
		controller.SetConditions(ctx, r.logger, r.client, fn, metav1.Condition{
			Type:    fv1.FunctionConditionToolExposed,
			Status:  metav1.ConditionFalse,
			Reason:  fv1.FunctionReasonToolAliasUnavailable,
			Message: err.Error(),
		})
		return ctrl.Result{}, nil
	} else if err != nil {
		return ctrl.Result{}, err
	}

	// The SDK's AddTool PANICS on a tool it dislikes (non-object input schema,
	// bad x-mcp-header annotations, ...). Admission refuses the common cases,
	// but stored objects that predate a check, and FunctionVersion snapshots
	// frozen from them, still reach here. Probe the SDK BEFORE Upsert: a
	// recovered panic after Upsert would leave a registry entry with no
	// AddTool behind it — invisible to tools/list, rejected by tools/call,
	// yet reported ToolExposed=True on the next requeue. Treated like a name
	// conflict: not advertised, prior registration dropped, condition says why.
	if err := validateToolRegistrable(entry); err != nil {
		r.logger.Info("refusing to advertise tool: SDK rejects it",
			"function", req.NamespacedName, "tool", entry.ToolName, "reason", err.Error())
		r.removeTool(req.NamespacedName)
		controller.SetConditions(ctx, r.logger, r.client, fn, metav1.Condition{
			Type:    fv1.FunctionConditionToolExposed,
			Status:  metav1.ConditionFalse,
			Reason:  fv1.FunctionReasonToolInvalidSchema,
			Message: "MCP tool input schema is not registrable: " + err.Error(),
		})
		return ctrl.Result{}, nil
	}

	res, oldName, evicted := r.reg.Upsert(entry)

	if res == UpsertConflict {
		// The desired tool name is owned by a lexicographically-smaller function.
		// Don't advertise a hijacked name; drop any prior registration for this
		// function and surface the conflict so it's visible via kubectl.
		r.removeTool(req.NamespacedName)
		r.waitForName(req.NamespacedName, entry.ToolName)
		r.setConflict(ctx, fn, entry.ToolName)
		return ctrl.Result{}, nil
	}

	if evicted != nil {
		// This function won a contested name from a prior owner. Mark the loser
		// not-exposed so its condition doesn't lag at True until it next reconciles
		// (best-effort; its own reconcile will reach the same result).
		r.waitForName(*evicted, entry.ToolName)
		r.markEvicted(ctx, *evicted, entry.ToolName)
	}

	if oldName != "" && oldName != entry.ToolName {
		// ToolName changed: drop the stale registration before adding the new one.
		r.releaseName(oldName)
	}
	if res == UpsertApplied {
		r.server.ApplyToolDelta([]ToolEntry{entry}, nil)
	}

	// Best-effort condition; never gates exposure. SetConditions skips the
	// write when nothing changed -- which is also what makes the reason flip
	// back to FunctionReasonToolExposed a normal, observable write: the
	// reconcile right after the alias first resolves takes the non-fallback
	// branch above, so this call's Reason differs from what's currently on
	// Status and the update actually lands.
	reason := fv1.FunctionReasonToolExposed
	message := "exposed as MCP tool " + entry.ToolName
	if fallback {
		reason = fv1.FunctionReasonToolAliasFallback
		message = fmt.Sprintf("exposed as MCP tool %s: alias %q has not resolved a target yet; serving this function's live Tool config directly instead of the alias's snapshot",
			entry.ToolName, fn.Spec.Tool.Alias)
	}
	controller.SetConditions(ctx, r.logger, r.client, fn, metav1.Condition{
		Type:    fv1.FunctionConditionToolExposed,
		Status:  metav1.ConditionTrue,
		Reason:  reason,
		Message: message,
	})
	return ctrl.Result{}, nil
}

// resolveEntry builds the ToolEntry to advertise for fn (which must carry a
// non-nil Tool). A bare Tool (Alias empty) is built straight from the live
// function, unchanged from pre-RFC-0025 behavior.
//
// An alias-addressed Tool (Alias set) is instead built from the ALIAS'S
// RESOLVED VERSION's snapshot: Get the named FunctionAlias, take its
// EffectiveTarget() (the same precedence
// pkg/router/functionReferenceResolver.go's resolveByAlias uses), Get that
// FunctionVersion, and build the entry from
// versioning.VersionedFunction(fn, v) -- toolEntryFromFunction works
// unchanged on that projection, so a schema/description change published
// into a new version is what tools/list actually advertises, not
// necessarily what the live spec currently says. entry.Alias is then forced
// to tc.Alias (the alias CR's own name, which this call just confirmed
// exists) rather than trusting whatever the snapshot itself recorded, since
// a stale snapshot's own Tool.Alias could in principle differ.
//
// Returns errAliasUnresolved (never wrapped with detail the caller needs)
// when the alias or its target isn't resolvable yet -- see Reconcile for how
// that is handled.
func (r *FunctionToolReconciler) resolveEntry(ctx context.Context, fn *fv1.Function) (ToolEntry, error) {
	tc := fn.Spec.Tool
	if tc.Alias == "" {
		return toolEntryFromFunction(fn), nil
	}

	alias := &fv1.FunctionAlias{}
	err := r.client.Get(ctx, types.NamespacedName{Namespace: fn.Namespace, Name: tc.Alias}, alias)
	if apierrors.IsNotFound(err) {
		return ToolEntry{}, errAliasUnresolved
	}
	if err != nil {
		return ToolEntry{}, err
	}

	if alias.Spec.FunctionName != fn.Name {
		return ToolEntry{}, fmt.Errorf("%w: alias %q belongs to a different function", errAliasToolUnavailable, alias.Name)
	}
	target := alias.EffectiveTarget()
	if target == "" {
		return ToolEntry{}, errAliasUnresolved
	}

	v := &fv1.FunctionVersion{}
	err = r.client.Get(ctx, types.NamespacedName{Namespace: fn.Namespace, Name: target}, v)
	if apierrors.IsNotFound(err) {
		// The version the alias named was GC'd (or never existed) between the
		// alias resolving and this reconcile -- transient, not a hard error.
		return ToolEntry{}, errAliasUnresolved
	}
	if err != nil {
		return ToolEntry{}, err
	}

	if !versioning.OwnedBy(v, fn) {
		return ToolEntry{}, fmt.Errorf("%w: version %q belongs to a different function", errAliasToolUnavailable, v.Name)
	}
	if v.Spec.Snapshot.Tool == nil {
		return ToolEntry{}, fmt.Errorf("%w: version %q has no tool configuration", errAliasToolUnavailable, v.Name)
	}
	entry := toolEntryFromFunction(versioning.VersionedFunction(fn, v))
	entry.Alias = tc.Alias
	return entry, nil
}

// Run on the Function worker so an earlier read cannot publish after
// cleanup. Discard inactive contenders before releasing any names.
func (r *FunctionToolReconciler) withdrawInactive() {
	for nn := range r.waiting {
		if !r.isTenant(nn.Namespace) {
			delete(r.waiting, nn)
		}
	}
	for _, nn := range r.reg.registeredFunctions() {
		if !r.isTenant(nn.Namespace) {
			r.removeTool(nn)
		}
	}
}

func (r *FunctionToolReconciler) waitForName(nn types.NamespacedName, name string) {
	if r.waiting == nil {
		r.waiting = make(map[types.NamespacedName]string)
	}
	r.waiting[nn] = name
}

// Re-read all contenders when a name becomes available. The registry's
// ordering rule still selects the same owner regardless of queue order.
func (r *FunctionToolReconciler) releaseName(name string) {
	r.server.ApplyToolDelta(nil, []string{name})
	for nn, want := range r.waiting {
		if want == name {
			r.enqueue(ctrl.Request{NamespacedName: nn})
			delete(r.waiting, nn)
		}
	}
}

// removeTool drops a function's tool from the registry and the server if present.
func (r *FunctionToolReconciler) removeTool(nn types.NamespacedName) {
	if oldName, existed := r.reg.RemoveByFunction(nn); existed {
		r.releaseName(oldName)
	}
}

// setConflict marks a function not-exposed because its tool name is taken.
func (r *FunctionToolReconciler) setConflict(ctx context.Context, fn *fv1.Function, toolName string) {
	controller.SetConditions(ctx, r.logger, r.client, fn, metav1.Condition{
		Type:    fv1.FunctionConditionToolExposed,
		Status:  metav1.ConditionFalse,
		Reason:  fv1.FunctionReasonToolNameConflict,
		Message: "MCP tool name " + toolName + " is already used by another function",
	})
}

// markEvicted best-effort marks the function that just lost a contested tool
// name not-exposed. It re-fetches the object (it may have changed or been
// deleted); failures are non-gating since the loser's own reconcile reaches the
// same conclusion.
func (r *FunctionToolReconciler) markEvicted(ctx context.Context, nn types.NamespacedName, toolName string) {
	fn := &fv1.Function{}
	if err := r.client.Get(ctx, nn, fn); err != nil {
		return
	}
	r.setConflict(ctx, fn, toolName)
}
