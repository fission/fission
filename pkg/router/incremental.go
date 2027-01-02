// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net/http"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/crd"
	config "github.com/fission/fission/pkg/featureconfig"
	"github.com/fission/fission/pkg/router/routetable"
	"github.com/fission/fission/pkg/utils/httpmux"
)

// This file is the incremental route-update path (RFC-0013 phase 1), the only
// production route-update path. The reconcilers feed per-event diffs into the
// route table; handler-only changes (canary weight ticks, function updates)
// swap an atomic pointer and never rebuild a mux; shape changes signal the
// debounced materializer, which rebuilds the httpmux muxes from a table
// snapshot through the registration helpers in routeshape.go.
//
// buildMuxes (httpTriggers.go) is the one-shot mux constructor those same
// registration helpers also back; it is the test/parity builder, not a
// production route-update path.

// resyncInterval is how often the drift guard re-lists triggers + functions
// and diffs them against the route table. Both lists come from the Manager's
// in-memory cache, so a pass is cheap; anything it corrects after startup is
// a missed watch event and increments fission_router_route_resync_drift_total.
const resyncInterval = 60 * time.Second

// referencedFunctions lists the function keys a trigger's reference resolves
// through (the canary form references several).
// singleFnTimeout builds the one-entry fnTimeout map buildInternalFunctionHandler
// needs for a single resolved Function (the internal `/fission-function/...`
// route, and its `:<version>` materialization).
func singleFnTimeout(fn *fv1.Function) map[crd.CacheKeyUG]int {
	return map[crd.CacheKeyUG]int{crd.CacheKeyUGFromMeta(&fn.ObjectMeta): fn.Spec.FunctionTimeout}
}

// fnTimeoutMap builds the fnTimeout map buildTriggerHandler/
// buildInternalAliasHandler need for every Function a resolve can return
// (rr.functionMap: a single-function trigger/alias resolves to one entry, a
// weighted canary trigger or a weighted alias to two).
func fnTimeoutMap(fns map[string]*fv1.Function) map[crd.CacheKeyUG]int {
	fnTimeout := make(map[crd.CacheKeyUG]int, len(fns))
	for _, fn := range fns {
		fnTimeout[crd.CacheKeyUGFromMeta(&fn.ObjectMeta)] = fn.Spec.FunctionTimeout
	}
	return fnTimeout
}

func referencedFunctions(trigger *fv1.HTTPTrigger) []types.NamespacedName {
	ref := trigger.Spec.FunctionReference
	switch ref.Type {
	case fv1.FunctionReferenceTypeFunctionWeights:
		out := make([]types.NamespacedName, 0, len(ref.FunctionWeights))
		for name := range ref.FunctionWeights {
			out = append(out, types.NamespacedName{Namespace: trigger.Namespace, Name: name})
		}
		return out
	default:
		return []types.NamespacedName{{Namespace: trigger.Namespace, Name: ref.Name}}
	}
}

// referencedAliases lists the FunctionAlias keys a trigger's reference
// resolves through (RFC-0025): non-empty only for a plain-name reference that
// also carries Alias — a version pin and FunctionWeights never reference an
// alias. Mirrors referencedFunctions so a resolve failure can mark BOTH the
// function and alias unresolved edges (MarkUnresolved), keeping the
// alias-create cascade working the same way the function-create cascade
// already does.
func referencedAliases(trigger *fv1.HTTPTrigger) []types.NamespacedName {
	ref := trigger.Spec.FunctionReference
	if ref.Type == fv1.FunctionReferenceTypeFunctionName && ref.Alias != "" {
		return []types.NamespacedName{{Namespace: trigger.Namespace, Name: ref.Alias}}
	}
	return nil
}

// applyTriggerIncremental reconciles one trigger into the route table:
// validate → resolve → apply. Returns the apply result so the resync loop
// can count drift, and an error only for transient resolve failures (the
// reconciler requeues; the last-known-good route keeps serving).
func (ts *HTTPTriggerSet) applyTriggerIncremental(ctx context.Context, trigger *fv1.HTTPTrigger) (routetable.ApplyResult, error) {
	key := types.NamespacedName{Namespace: trigger.Namespace, Name: trigger.Name}

	// A resync LIST or a delayed cascade can still contain the old UID.
	// Confirm a replacement with the cache, then compare the observed
	// owner again under the table lock after resolution.
	observed := ts.routeTable.TriggerOwner(key)
	if observed != "" && observed != trigger.UID {
		current := &fv1.HTTPTrigger{}
		if err := ts.client.Get(ctx, key, current); err != nil {
			if apierrors.IsNotFound(err) {
				return routetable.NoChange, nil
			}
			return routetable.NoChange, err
		}
		if current.UID != trigger.UID {
			return routetable.NoChange, nil
		}
	}
	changedOwner := func() error {
		if !ts.routeTable.AdmitsNamespace(key.Namespace) {
			return nil
		}
		return fmt.Errorf("trigger %s changed owner during resolution", key)
	}

	// Invalid CORS/ingress config: the route must not serve (the one-shot
	// buildMuxes skips it too), and the user sees why on the trigger's conditions.
	// Delete-by-name so a previously-unresolved trigger's index entry is
	// cleared too.
	if reason, cfgErr := triggerConfigError(trigger); cfgErr != nil {
		res, ok := ts.routeTable.RejectTrigger(key, observed, nil, nil)
		if !ok {
			return res, changedOwner()
		}
		routeTableApplies.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "rejected")))
		if res == routetable.ShapeChanged {
			ts.signalMaterialize()
		}
		ts.updateRoutesGauge()
		ts.markTriggerCondition(ctx, trigger, metav1.ConditionFalse, reason,
			"router rejected the trigger configuration: "+cfgErr.Error(),
			"trigger is not serving due to invalid configuration")
		return res, nil
	}

	rr, err := ts.resolver.resolve(ctx, *trigger)
	if errors.Is(err, errFunctionNotFound) {
		res, ok := ts.routeTable.RejectTrigger(key, observed, referencedFunctions(trigger), referencedAliases(trigger))
		if !ok {
			return res, changedOwner()
		}
		if res == routetable.ShapeChanged {
			ts.signalMaterialize()
		}
		ts.updateRoutesGauge()

		// A creation can reach the cache and finish its cascade between
		// the first lookup and RejectTrigger indexing this dependency.
		// Read once more with the index in place. Later events will find
		// the trigger through the index, even if this read still misses.
		rr, err = ts.resolver.resolve(ctx, *trigger)
		if errors.Is(err, errFunctionNotFound) {
			routeTableApplies.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "rejected")))
			ts.markTriggerCondition(ctx, trigger, metav1.ConditionFalse, fv1.HTTPTriggerReasonFunctionNotFound,
				"router cannot resolve the trigger's function reference: "+err.Error(),
				"trigger is not serving because its function does not exist")
			return res, nil
		}
		if err != nil {
			return res, err
		}
		// RejectTrigger removed the old owner. Check the trigger again
		// before recovering a route that may have changed in the meantime.
		current := &fv1.HTTPTrigger{}
		if err := ts.client.Get(ctx, key, current); err != nil {
			return res, client.IgnoreNotFound(err)
		}
		if current.UID != trigger.UID || current.Generation != trigger.Generation {
			return res, nil
		}
		observed = ""
	} else if err != nil {
		// Transient reader error: requeue with backoff and keep serving the
		// last-known-good route.
		return routetable.NoChange, err
	}
	if rr.resolveResultType != resolveResultSingleFunction && rr.resolveResultType != resolveResultMultipleFunctions {
		ts.logger.Error(nil, "resolve result type not implemented", "type", rr.resolveResultType)
		res, ok := ts.routeTable.RejectTrigger(key, observed, nil, nil)
		if !ok {
			return res, changedOwner()
		}
		routeTableApplies.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "rejected")))
		if res == routetable.ShapeChanged {
			ts.signalMaterialize()
		}
		ts.updateRoutesGauge()
		ts.markTriggerCondition(ctx, trigger, metav1.ConditionFalse, fv1.HTTPTriggerReasonMuxBuildFail,
			fmt.Sprintf("resolve result type not implemented: %v", rr.resolveResultType),
			"trigger is not serving due to an unsupported function reference")
		return res, nil
	}

	shape := deriveRouteShape(trigger)
	fnGens := make(map[string]int64, len(rr.functionMap))
	fnUIDs := make(map[string]types.UID, len(rr.functionMap))
	for name, fn := range rr.functionMap {
		fnGens[name] = fn.Generation
		fnUIDs[name] = fn.UID
	}
	fnTimeout := fnTimeoutMap(rr.functionMap)
	// StickyGen folds the sticky-config source function's Generation into the
	// route identity. For an alias-resolved trigger the sticky source is the
	// LIVE function while FnGens holds only the pinned snapshots' Generations,
	// so without this a live Spec.State.Sticky edit would cascade here (via
	// fnIndex) only for ApplyTrigger to answer NoChange, leaving the handler
	// closed over the stale sticky config. The resync computes this identically
	// (same resolver, same live cache), so a settled edit shows zero drift.
	var stickyGen int64
	if rr.stickySource != nil {
		stickyGen = rr.stickySource.Generation
	}
	spec := &routetable.RouteSpec{
		TriggerUID: trigger.UID,
		Namespace:  trigger.Namespace,
		Name:       trigger.Name,
		TriggerGen: trigger.Generation,
		FnGens:     fnGens,
		FnUIDs:     fnUIDs,
		AliasGens:  rr.AliasGens,
		AliasUID:   rr.AliasUID,
		StickyGen:  stickyGen,
		ExactPath:  shape.exactPath,
		PrefixPath: shape.prefixPath,
		Host:       shape.host,
		Methods:    shape.methods,
		Created:    trigger.CreationTimestamp,
	}
	res, ok := ts.routeTable.ApplyTriggerIfOwner(spec, observed, func() http.Handler {
		return ts.buildTriggerHandler(trigger, rr, fnTimeout)
	})
	if !ok {
		return res, changedOwner()
	}
	routeTableApplies.Add(ctx, 1, metric.WithAttributes(attribute.String("result", res.String())))

	// Even NoChange can refer to a route waiting for the first mux swap.
	if !ts.awaitInstallation(trigger) {
		ts.markInstalledTrigger(ctx, trigger)
	}
	if res == routetable.ShapeChanged {
		ts.signalMaterialize()
	}
	ts.updateRoutesGauge()
	return res, nil
}

// deleteTriggerIncremental handles a trigger deletion event (by name — the
// object, and with it the UID, is gone).
func (ts *HTTPTriggerSet) deleteTriggerIncremental(key types.NamespacedName) routetable.ApplyResult {
	res := ts.routeTable.DeleteTriggerByName(key)
	if res == routetable.ShapeChanged {
		ts.signalMaterialize()
		ts.updateRoutesGauge()
	}
	return res
}

const aliasFunctionIndex = "spec.functionName"

func aliasFunctionNames(obj client.Object) []string {
	alias, ok := obj.(*fv1.FunctionAlias)
	if !ok {
		return nil
	}
	return []string{alias.Spec.FunctionName}
}

// Internal alias handlers read sticky settings from the live Function.
// A Function update can change the key without touching any pinned version.
func (ts *HTTPTriggerSet) refreshInternalAliases(ctx context.Context, key types.NamespacedName) error {
	var aliases fv1.FunctionAliasList
	if err := ts.client.List(ctx, &aliases, client.InNamespace(key.Namespace), client.MatchingFields{aliasFunctionIndex: key.Name}); err != nil {
		return fmt.Errorf("listing aliases for %s: %w", key, err)
	}
	var errs error
	for i := range aliases.Items {
		if _, err := ts.applyAliasInternalRoute(ctx, &aliases.Items[i]); err != nil {
			errs = errors.Join(errs, err)
		}
	}
	return errs
}

// applyFunctionIncremental reconciles a function event: upsert its internal
// route (insert = shape change, update = handler swap), then cascade to the
// triggers resolving through it (their handlers close over the function
// snapshot, so each gets a fresh resolve + swap; a trigger that could not
// resolve before re-admits here).
func (ts *HTTPTriggerSet) applyFunctionIncremental(ctx context.Context, fn *fv1.Function) (routetable.ApplyResult, error) {
	key := types.NamespacedName{Namespace: fn.Namespace, Name: fn.Name}
	fnTimeout := singleFnTimeout(fn)
	res := ts.routeTable.ApplyOwnedFunction(routetable.InternalKey{NamespacedName: key}, fn.UID, fn.Generation, func() http.Handler {
		return ts.buildInternalFunctionHandler(fn, fnTimeout)
	})
	routeTableApplies.Add(ctx, 1, metric.WithAttributes(attribute.String("result", res.String())))
	if res == routetable.ShapeChanged {
		ts.signalMaterialize()
	}
	ts.updateRoutesGauge()
	return res, errors.Join(ts.reapplyTriggersForFunction(ctx, key), ts.refreshInternalAliases(ctx, key))
}

// deleteFunctionIncremental removes a deleted function's internal route and
// cascades to its triggers (whose resolve now fails NotFound, dropping their
// routes and marking FunctionNotFound).
func (ts *HTTPTriggerSet) deleteFunctionIncremental(ctx context.Context, key types.NamespacedName) error {
	if ts.routeTable.DeleteFunctionRoutes(key) == routetable.ShapeChanged {
		ts.signalMaterialize()
		ts.updateRoutesGauge()
	}
	return ts.reapplyTriggersForFunction(ctx, key)
}

// reapplyTriggersForFunction re-applies every trigger resolving through (or
// unresolvably referencing) the given function. Aggregates transient errors
// so the reconciler requeues.
func (ts *HTTPTriggerSet) reapplyTriggersForFunction(ctx context.Context, key types.NamespacedName) error {
	var errs error
	for _, tkey := range ts.routeTable.TriggersForFunction(key) {
		trigger := &fv1.HTTPTrigger{}
		if err := ts.client.Get(ctx, tkey, trigger); err != nil {
			if apierrors.IsNotFound(err) {
				// The trigger is gone; its own delete event (or the resync)
				// removes the route.
				continue
			}
			errs = errors.Join(errs, err)
			continue
		}
		if _, err := ts.applyTriggerIncremental(ctx, trigger); err != nil {
			errs = errors.Join(errs, err)
		}
	}
	return errs
}

// reapplyTriggersForAlias re-applies every trigger resolving through (or
// unresolvably referencing) the given FunctionAlias — the alias-side mirror
// of reapplyTriggersForFunction. Each re-apply re-runs the full resolver
// (applyTriggerIncremental), so an alias repoint lands as a HandlerSwapped on
// every affected trigger's route.
func (ts *HTTPTriggerSet) reapplyTriggersForAlias(ctx context.Context, key types.NamespacedName) error {
	var errs error
	for _, tkey := range ts.routeTable.TriggersForAlias(key.Namespace, key.Name) {
		trigger := &fv1.HTTPTrigger{}
		if err := ts.client.Get(ctx, tkey, trigger); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			errs = errors.Join(errs, err)
			continue
		}
		if _, err := ts.applyTriggerIncremental(ctx, trigger); err != nil {
			errs = errors.Join(errs, err)
		}
	}
	return errs
}

// internalKeyForAlias / internalKeyForVersion build the InternalKey a
// materialized `:<alias>`/`:<version>` route lives at: the resolved
// function's namespace/name with the alias/version CR's own name as Suffix —
// the RFC-0025 URL grammar internalRouteExactURLs (routeshape.go) renders
// from it.
func internalKeyForAlias(alias *fv1.FunctionAlias) routetable.InternalKey {
	return routetable.InternalKey{
		Namespace: alias.Namespace, Name: alias.Spec.FunctionName,
		Suffix: alias.Name,
	}
}

func internalKeyForVersion(v *fv1.FunctionVersion) routetable.InternalKey {
	return routetable.InternalKey{
		Namespace: v.Namespace, Name: v.Spec.FunctionName,
		Suffix: v.Name,
	}
}

// Hash the same alias snapshot that supplied the weights, even when the
// triggering event is stale. The live generation tracks sticky settings.
// Sort backend keys so a resync cannot change the revision by map order.
func aliasRouteGeneration(name string, rr *resolveResult) int64 {
	h := fnv.New64a()
	var buf [8]byte
	_, _ = h.Write([]byte(rr.AliasUID))
	binary.BigEndian.PutUint64(buf[:], uint64(rr.AliasGens[name]))
	_, _ = h.Write(buf[:])
	binary.BigEndian.PutUint64(buf[:], uint64(rr.stickySource.Generation))
	_, _ = h.Write(buf[:])
	for _, key := range slices.Sorted(maps.Keys(rr.functionMap)) {
		_, _ = h.Write([]byte(key))
		binary.BigEndian.PutUint64(buf[:], uint64(rr.functionMap[key].Generation))
		_, _ = h.Write(buf[:])
	}
	return int64(h.Sum64())
}

// applyAliasInternalRoute upserts (or, if the alias has not resolved, drops)
// the materialized `:<alias>` internal route. It resolves through the SAME
// path an HTTPTrigger's Alias reference does (functionReferenceResolver.
// resolveByAlias) and builds through buildInternalAliasHandler, so a weighted
// FunctionAlias's split (Spec.Weight != nil) is served identically on this
// route as on any HTTPTrigger referencing the alias — a name-pinned
// (unweighted) alias still resolves to one fixed backend. Change detection
// (aliasRouteGeneration) makes both a repoint and a weight-only edit a
// HandlerSwapped, never a spurious ShapeChanged: only route ADD/DELETE (a
// brand-new alias, or one that stops resolving) signals the materializer.
func (ts *HTTPTriggerSet) applyAliasInternalRoute(ctx context.Context, alias *fv1.FunctionAlias) (routetable.ApplyResult, error) {
	key := internalKeyForAlias(alias)

	ref := fv1.FunctionReference{
		Type:  fv1.FunctionReferenceTypeFunctionName,
		Name:  alias.Spec.FunctionName,
		Alias: alias.Name,
	}
	rr, err := ts.resolver.resolveByAlias(ctx, alias.Namespace, ref)
	if err != nil {
		if errors.Is(err, errFunctionNotFound) {
			// Not resolved (or no longer resolves): drop any stale route
			// from a prior resolution.
			res := ts.routeTable.DeleteFunction(key)
			routeTableApplies.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "rejected")))
			if res == routetable.ShapeChanged {
				ts.signalMaterialize()
			}
			ts.updateRoutesGauge()
			return res, nil
		}
		return routetable.NoChange, err
	}

	fnTimeout := fnTimeoutMap(rr.functionMap)
	res := ts.routeTable.ApplyOwnedFunction(key, rr.stickySource.UID, aliasRouteGeneration(alias.Name, rr), func() http.Handler {
		return ts.buildInternalAliasHandler(alias.Name, rr, fnTimeout)
	})
	routeTableApplies.Add(ctx, 1, metric.WithAttributes(attribute.String("result", res.String())))
	if res == routetable.ShapeChanged {
		ts.signalMaterialize()
	}
	ts.updateRoutesGauge()
	return res, nil
}

// applyAliasIncremental reconciles a FunctionAlias event: cascades to every
// trigger consuming it (re-resolve + HandlerSwapped, or re-admit for a
// trigger that was waiting on this alias) and upserts/refreshes its
// materialized `:<alias>` internal route. Errors from both halves are
// aggregated so the reconciler requeues on either failure.
func (ts *HTTPTriggerSet) applyAliasIncremental(ctx context.Context, alias *fv1.FunctionAlias) (routetable.ApplyResult, error) {
	res, err := ts.applyAliasInternalRoute(ctx, alias)
	cascadeErr := ts.reapplyTriggersForAlias(ctx, types.NamespacedName{Namespace: alias.Namespace, Name: alias.Name})
	return res, errors.Join(err, cascadeErr)
}

// suffixStillClaimed reports whether the internal route at key is still
// claimed by a live FunctionAlias or FunctionVersion named key.Suffix
// belonging to key.Name (the function that InternalKey addresses) — the
// scoping check deleteInternalRouteBySuffix needs before removing a
// candidate: a suffix name can be shared across DIFFERENT functions (an
// alias "hello-v1" on function "world" and a FunctionVersion "hello-v1" on
// function "hello" are both valid, independent routes), so a delete event for
// one must not remove the other's still-live route. Both Gets can hit at
// once for cross-function collisions (the FunctionAlias webhook's
// aliasNameShadowsVersionScheme only rejects an alias colliding with ITS
// OWN function's version scheme), so an alias hit that belongs to a
// DIFFERENT function must fall through to the version check rather than
// answer for it.
func (ts *HTTPTriggerSet) suffixStillClaimed(ctx context.Context, key routetable.InternalKey) (bool, error) {
	nsName := types.NamespacedName{Namespace: key.Namespace, Name: key.Suffix}

	alias := &fv1.FunctionAlias{}
	switch err := ts.client.Get(ctx, nsName, alias); {
	case err == nil:
		if alias.Spec.FunctionName == key.Name {
			return true, nil
		}
	case !apierrors.IsNotFound(err):
		return false, err
	}

	v := &fv1.FunctionVersion{}
	switch err := ts.client.Get(ctx, nsName, v); {
	case err == nil:
		return v.Spec.FunctionName == key.Name, nil
	case !apierrors.IsNotFound(err):
		return false, err
	}

	return false, nil
}

// deleteInternalRouteBySuffix removes exactly the internal route(s) at
// (namespace, suffix) no longer claimed by ANY live FunctionAlias/
// FunctionVersion for that candidate's OWN function — the delete-path
// counterpart to applyAliasInternalRoute/applyVersionIncremental, and the fix
// for the unscoped DeleteInternalBySuffix bug it replaces: deleting alias
// "hello-v1" (function "world") must not also remove function "hello"'s own
// "hello-v1" FunctionVersion route. Per-candidate Gets are acceptable here —
// deletes are rare, human- or GC-driven events, and InternalKeysBySuffix's
// candidate set is at most one entry per function sharing the suffix name.
func (ts *HTTPTriggerSet) deleteInternalRouteBySuffix(ctx context.Context, namespace, suffix string) (routetable.ApplyResult, error) {
	res := routetable.NoChange
	var errs error
	for _, key := range ts.routeTable.InternalKeysBySuffix(namespace, suffix) {
		claimed, err := ts.suffixStillClaimed(ctx, key)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if claimed {
			continue
		}
		if ts.routeTable.DeleteFunction(key) == routetable.ShapeChanged {
			res = routetable.ShapeChanged
		}
	}
	return res, errs
}

// deleteAliasIncremental handles a FunctionAlias deletion event: removes its
// materialized `:<alias>` internal route (found by namespace+suffix — the
// alias object, and with it its target function's name, is already gone —
// then scoped to THIS function via deleteInternalRouteBySuffix) and cascades
// to its triggers, which re-resolve, fail with errFunctionNotFound, and drop
// their routes via the existing unresolved path.
func (ts *HTTPTriggerSet) deleteAliasIncremental(ctx context.Context, key types.NamespacedName) error {
	res, err := ts.deleteInternalRouteBySuffix(ctx, key.Namespace, key.Name)
	if res == routetable.ShapeChanged {
		ts.signalMaterialize()
		ts.updateRoutesGauge()
	}
	cascadeErr := ts.reapplyTriggersForAlias(ctx, key)
	return errors.Join(err, cascadeErr)
}

// applyVersionIncremental updates the internal version route. Report a missing
// dependency after removing the stale route so the event reconciler can
// distinguish informer lag from an orphaned version.
func (ts *HTTPTriggerSet) applyVersionIncremental(ctx context.Context, v *fv1.FunctionVersion) (routetable.ApplyResult, error) {
	key := internalKeyForVersion(v)
	fn, err := ts.resolver.resolveVersion(ctx, v.Namespace, v.Spec.FunctionName, v.Name)
	if err != nil {
		if errors.Is(err, errFunctionNotFound) {
			res := ts.routeTable.DeleteFunction(key)
			routeTableApplies.Add(ctx, 1, metric.WithAttributes(attribute.String("result", "rejected")))
			if res == routetable.ShapeChanged {
				ts.signalMaterialize()
			}
			ts.updateRoutesGauge()
			return res, err
		}
		return routetable.NoChange, err
	}

	fnTimeout := singleFnTimeout(fn)
	res := ts.routeTable.ApplyOwnedFunction(key, fn.UID, fn.Generation, func() http.Handler {
		return ts.buildInternalFunctionHandler(fn, fnTimeout)
	})
	routeTableApplies.Add(ctx, 1, metric.WithAttributes(attribute.String("result", res.String())))
	if res == routetable.ShapeChanged {
		ts.signalMaterialize()
	}
	ts.updateRoutesGauge()
	return res, nil
}

// deleteVersionIncremental removes a deleted FunctionVersion's `:<version>`
// internal route, found by namespace+suffix (the version object, and with it
// its function's name, is already gone — then scoped to THIS function via
// deleteInternalRouteBySuffix).
func (ts *HTTPTriggerSet) deleteVersionIncremental(ctx context.Context, namespace, name string) error {
	res, err := ts.deleteInternalRouteBySuffix(ctx, namespace, name)
	if res == routetable.ShapeChanged {
		ts.signalMaterialize()
		ts.updateRoutesGauge()
	}
	return err
}

// pruneInactiveRoutes is a resolver-sync hook. Cached objects can outlive
// membership, so their delete events cannot drive this cleanup.
func (ts *HTTPTriggerSet) pruneInactiveRoutes() bool {
	if ts.routeTable.PruneInactive() == routetable.ShapeChanged {
		ts.updateRoutesGauge()
		ts.signalMaterialize()
	}
	return false
}

// signalMaterialize requests a debounced mux rebuild on the
// updateRouterRequestChannel, consumed by materializeLoop.
func (ts *HTTPTriggerSet) signalMaterialize() {
	ts.syncDebouncer(func() {
		ts.updateRouterRequestChannel <- struct{}{}
	})
}

// awaitInstallation keeps the latest pending revision through repeats,
// handler swaps and failed builds. Check and enqueue under the same lock
// as the swap so a signal cannot be consumed between them.
func (ts *HTTPTriggerSet) awaitInstallation(trigger *fv1.HTTPTrigger) bool {
	ts.pendingMu.Lock()
	defer ts.pendingMu.Unlock()
	current, installed := ts.routeTable.TriggerState(ts.installed, trigger.UID, trigger.Generation)
	if current && !installed {
		if ts.pendingConditions == nil {
			ts.pendingConditions = make(map[types.UID]*fv1.HTTPTrigger)
		}
		ts.pendingConditions[trigger.UID] = trigger
	}
	return !installed
}

// installedDecision reads the conflict winner and registration together.
// A zero winner means this installed route is not shadowed.
func (ts *HTTPTriggerSet) installedDecision(trigger *fv1.HTTPTrigger) (types.NamespacedName, bool) {
	ts.pendingMu.Lock()
	defer ts.pendingMu.Unlock()
	_, installed := ts.routeTable.TriggerState(ts.installed, trigger.UID, trigger.Generation)
	return ts.conflictLosers[client.ObjectKeyFromObject(trigger)].Winner, installed
}

func conflictMessage(winner types.NamespacedName) string {
	return "route conflicts with trigger " + winner.String() + " on at least one HTTP method"
}

// A status conflict can outlive the mux decision or a failed resolution.
// Recheck the original decision against the current registration on retry.
func (ts *HTTPTriggerSet) decisionStillCurrent(trigger *fv1.HTTPTrigger, reason, message string) bool {
	if ts.routeTable == nil {
		return true
	}
	winner, installed := ts.installedDecision(trigger)
	switch reason {
	case fv1.HTTPTriggerReasonRouteAdmitted:
		return installed && winner.Name == ""
	case fv1.HTTPTriggerReasonRouteConflict:
		return installed && winner.Name != "" && message == conflictMessage(winner)
	case fv1.HTTPTriggerReasonMuxBuildFail:
		return !installed
	default:
		// Rejected triggers have already been removed from the table.
		return ts.routeTable.TriggerOwner(client.ObjectKeyFromObject(trigger)) == ""
	}
}

func (ts *HTTPTriggerSet) markInstalledTrigger(ctx context.Context, trigger *fv1.HTTPTrigger) {
	winner, installed := ts.installedDecision(trigger)
	if !installed {
		return
	}
	if winner.Name != "" {
		ts.markTriggerCondition(ctx, trigger, metav1.ConditionFalse, fv1.HTTPTriggerReasonRouteConflict,
			conflictMessage(winner),
			"trigger is shadowed on overlapping methods by "+winner.String())
		return
	}
	ts.markTriggerCondition(ctx, trigger, metav1.ConditionTrue, fv1.HTTPTriggerReasonRouteAdmitted,
		"router accepted the trigger and installed its mux entry",
		"trigger is serving")
}

// pendingBatch drops rejected or superseded entries and leaves later arrivals
// queued. A failed build reports the failure without consuming the batch.
func (ts *HTTPTriggerSet) pendingBatch(failed bool) []*fv1.HTTPTrigger {
	ts.pendingMu.Lock()
	defer ts.pendingMu.Unlock()
	var batch []*fv1.HTTPTrigger
	for uid, tr := range ts.pendingConditions {
		current, installed := ts.routeTable.TriggerState(ts.installed, uid, tr.Generation)
		if !current || installed {
			delete(ts.pendingConditions, uid)
		}
		if current && (failed || installed) {
			batch = append(batch, tr)
		}
	}
	return batch
}

// updateRoutesGauge publishes the table sizes.
func (ts *HTTPTriggerSet) updateRoutesGauge() {
	pub, internal := ts.routeTable.Sizes()
	routesTotal.Record(context.Background(), int64(pub), metric.WithAttributes(attribute.String("listener", "public")))
	routesTotal.Record(context.Background(), int64(internal), metric.WithAttributes(attribute.String("listener", "internal")))
}

// materializeLoop consumes debounced shape-change signals and rebuilds the
// muxes from the route table — the router's only production mux-rebuild loop.
func (ts *HTTPTriggerSet) materializeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-ts.updateRouterRequestChannel:
		}
		ts.materialize(ctx)
	}
}

// buildIncrementalMuxes builds the public + internal listener muxes from a
// route-table materialization snapshot: the precedence-ordered public routes,
// the internal function-invocation routes (GHSA split — never on the public
// mux), and the router-owned routes. Registration goes through the same helpers
// as the one-shot buildMuxes (routeshape.go), so the two paths cannot drift.
// materialize swaps in .Handler() of each; tests introspect the *httpmux.Mux.
func (ts *HTTPTriggerSet) buildIncrementalMuxes(featureConfig *config.FeatureConfig, m routetable.Materialization) (public, internal *httpmux.Mux) {
	publicMux, internalMux := ts.newListenerMuxes(featureConfig)

	// Precedence-ordered registration (phase 2): hosted before host-less,
	// exact before prefix, longest prefix first, creation-time tiebreak.
	// httpmux dispatches to the first matching registration, so the order IS
	// the precedence.
	for _, r := range m.Routes {
		shape := routeShape{host: r.Host, methods: r.Methods}
		if r.Exact {
			shape.exactPath = r.Path
		} else {
			shape.prefixPath = r.Path
		}
		registerRouteShape(publicMux, shape, r.Handler)
	}

	for _, ispec := range ts.routeTable.InternalSnapshot() {
		registerInternalRoute(internalMux, ispec.Key, ispec.Handler)
	}

	ts.registerRouterOwnedRoutes(publicMux, featureConfig, m.HomeClaimed)
	ts.registerAsyncDLQRoutes(internalMux)
	ts.registerTopicRoutes(internalMux)
	return publicMux, internalMux
}

// materialize rebuilds both listener muxes from a route-table snapshot and
// swaps them in, then marks the conditions of the triggers whose shape
// changes were in this batch. Registration goes through the same helpers as
// the one-shot buildMuxes (routeshape.go), so the two paths cannot drift.
//
// A failed materialize is STICKY: the pending conditions stay queued, the
// dirty flag stays set, and the resync loop re-signals every tick until a
// build succeeds — the consumed signal must not strand the table's state out
// of the mux (a stale mux self-reports routes it does not serve).
func (ts *HTTPTriggerSet) materialize(ctx context.Context) {
	featureConfig, err := ts.featureConfigFn(ts.logger)
	if err != nil {
		ts.logger.Error(err, "error reading feature config; mux materialization failed (will retry)")
		materializeFailures.Add(ctx, 1)
		ts.materializeDirty.Store(true)
		for _, trigger := range ts.pendingBatch(true) {
			ts.markTriggerCondition(ctx, trigger,
				metav1.ConditionFalse, fv1.HTTPTriggerReasonMuxBuildFail,
				"router failed to build mux: "+err.Error(),
				"trigger is not serving due to router mux error")
		}
		return
	}

	m := ts.routeTable.Materialization()
	publicMux, internalMux := ts.buildIncrementalMuxes(featureConfig, m)

	current := make(map[types.NamespacedName]routetable.Conflict, len(m.Conflicts))
	for _, c := range m.Conflicts {
		current[c.Loser] = c
	}
	handler := publicMux.Handler()
	ts.pendingMu.Lock()
	prev := ts.conflictLosers
	ts.updateRouter(handler)
	ts.installed, ts.conflictLosers = m.Installation, current
	ts.pendingMu.Unlock()
	if ts.internalMutableRouter != nil {
		ts.internalMutableRouter.updateRouter(internalMux.Handler())
	}
	ts.materializeDirty.Store(false)
	muxRebuilds.Add(ctx, 1, metric.WithAttributes(attribute.String("listener", "public"), attribute.String("reason", "shape_change")))
	muxRebuilds.Add(ctx, 1, metric.WithAttributes(attribute.String("listener", "internal"), attribute.String("reason", "shape_change")))
	// The mux now serves user routes — report ready (gates /readyz).
	ts.ready.Store(true)

	ts.reportConflicts(ctx, current, prev)

	// reportConflicts already handled the shadowed registrations.
	for _, trigger := range ts.pendingBatch(false) {
		if _, shadowed := current[client.ObjectKeyFromObject(trigger)]; !shadowed {
			ts.markInstalledTrigger(ctx, trigger)
		}
	}
}

// reportConflicts maintains the RouteAdmitted=False/RouteConflict conditions
// across materializations: current losers are marked False naming their
// winner; triggers that stopped losing (their winner was deleted or
// reshaped) flip back to True.
func (ts *HTTPTriggerSet) reportConflicts(ctx context.Context, current, prev map[types.NamespacedName]routetable.Conflict) {
	for _, c := range current {
		if _, known := prev[c.Loser]; !known {
			ts.logger.Info("route conflict: trigger is shadowed by an identical route shape",
				"trigger", c.Loser.String(), "winner", c.Winner.String())
		}
		trigger := &fv1.HTTPTrigger{}
		if err := ts.client.Get(ctx, c.Loser, trigger); err != nil {
			if !apierrors.IsNotFound(err) {
				// Transient: the condition stays stale until the next
				// materialize re-runs this loop. NotFound needs no action
				// (the delete event cleans the table and the conflict).
				ts.logger.Error(err, "failed to read conflicting trigger for condition update", "trigger", c.Loser.String())
			}
			continue
		}
		ts.markInstalledTrigger(ctx, trigger)
	}
	for loser := range prev {
		if _, still := current[loser]; still {
			continue
		}
		ts.logger.Info("route conflict cleared", "trigger", loser.String())
		trigger := &fv1.HTTPTrigger{}
		if err := ts.client.Get(ctx, loser, trigger); err != nil {
			if !apierrors.IsNotFound(err) {
				ts.logger.Error(err, "failed to read formerly-conflicting trigger for condition update", "trigger", loser.String())
			}
			continue
		}
		ts.markInstalledTrigger(ctx, trigger)
	}
}

// resyncLoop is the drift guard: it periodically re-lists triggers +
// functions from the Manager cache and re-applies them. Anything it corrects
// is a missed watch event; the incremental path must self-heal from one
// regardless. It also re-arms the materializer after a failed build (the
// sticky dirty flag).
func (ts *HTTPTriggerSet) resyncLoop(ctx context.Context) {
	ticker := time.NewTicker(resyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if ts.materializeDirty.Load() {
			ts.signalMaterialize()
		}
		if _, err := ts.resync(ctx, false); err != nil {
			resyncFailures.Add(ctx, 1)
			ts.logger.Error(err, "route table resync failed; routes keep serving from the last good state")
		}
	}
}

// resync reconciles the full trigger + function + FunctionAlias +
// FunctionVersion lists into the table. initial=true is the startup build
// (population is expected and not drift); afterwards every correction
// increments the drift counter. Returns the drift count so tests can assert
// zero-drift directly (the RFC-0025 zero-drift gate) rather than inferring it
// from the materializer signal, which HandlerSwapped-only corrections never
// trip.
func (ts *HTTPTriggerSet) resync(ctx context.Context, initial bool) (int, error) {
	var triggerList fv1.HTTPTriggerList
	if err := ts.client.List(ctx, &triggerList); err != nil {
		return 0, fmt.Errorf("listing http triggers: %w", err)
	}
	var functionList fv1.FunctionList
	if err := ts.client.List(ctx, &functionList); err != nil {
		return 0, fmt.Errorf("listing functions: %w", err)
	}
	var aliasList fv1.FunctionAliasList
	if err := ts.client.List(ctx, &aliasList); err != nil {
		return 0, fmt.Errorf("listing function aliases: %w", err)
	}
	var versionList fv1.FunctionVersionList
	if err := ts.client.List(ctx, &versionList); err != nil {
		return 0, fmt.Errorf("listing function versions: %w", err)
	}

	drift := 0
	// The counter covers every route. Keep a bounded sample so operators
	// can identify which objects changed during a resync.
	var examples []string
	recordDrift := func(kind string, key types.NamespacedName) {
		drift++
		if !initial && len(examples) < 3 {
			examples = append(examples, kind+" "+key.String())
		}
	}
	var errs error

	// Functions first so trigger resolution sees fresh internal routes.
	liveFns := make(map[types.NamespacedName]struct{}, len(functionList.Items))
	for i := range functionList.Items {
		fn := &functionList.Items[i]
		if !ts.routeTable.AdmitsNamespace(fn.Namespace) {
			continue
		}
		key := types.NamespacedName{Namespace: fn.Namespace, Name: fn.Name}
		liveFns[key] = struct{}{}
		fnTimeout := singleFnTimeout(fn)
		// Apply the internal route directly (no trigger cascade — the
		// triggers are re-applied below in this same pass).
		res := ts.routeTable.ApplyOwnedFunction(routetable.InternalKey{NamespacedName: key}, fn.UID, fn.Generation, func() http.Handler {
			return ts.buildInternalFunctionHandler(fn, fnTimeout)
		})
		if res != routetable.NoChange {
			recordDrift("function", key)
			if res == routetable.ShapeChanged {
				ts.signalMaterialize()
			}
		}
	}

	// FunctionAlias / FunctionVersion (RFC-0025): upsert/refresh each live
	// object's materialized internal route, tracking the InternalKeys that
	// remain live so the cleanup pass below can tell a stale alias/version
	// route apart from a stale plain function route.
	liveAliasKeys := make(map[routetable.InternalKey]struct{}, len(aliasList.Items))
	for i := range aliasList.Items {
		alias := &aliasList.Items[i]
		if !ts.routeTable.AdmitsNamespace(alias.Namespace) {
			continue
		}
		liveAliasKeys[internalKeyForAlias(alias)] = struct{}{}
		res, err := ts.applyAliasInternalRoute(ctx, alias)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if res != routetable.NoChange {
			recordDrift("alias", types.NamespacedName{Namespace: alias.Namespace, Name: alias.Name})
		}
	}
	liveVersionKeys := make(map[routetable.InternalKey]struct{}, len(versionList.Items))
	for i := range versionList.Items {
		v := &versionList.Items[i]
		if !ts.routeTable.AdmitsNamespace(v.Namespace) {
			continue
		}
		liveVersionKeys[internalKeyForVersion(v)] = struct{}{}
		res, err := ts.applyVersionIncremental(ctx, v)
		if err != nil && !errors.Is(err, errFunctionNotFound) {
			errs = errors.Join(errs, err)
			continue
		}
		if res != routetable.NoChange {
			recordDrift("version", types.NamespacedName{Namespace: v.Namespace, Name: v.Name})
		}
	}

	for _, key := range ts.routeTable.InternalKeys() {
		if key.Suffix == "" {
			if _, ok := liveFns[key.NamespacedName]; ok {
				continue
			}
			// Re-check before deleting: the function may have been created
			// while this pass was walking (its reconciler already applied
			// it) — the LIST snapshot must not tear down a fresher table
			// entry.
			if err := ts.client.Get(ctx, key.NamespacedName, &fv1.Function{}); err == nil || !apierrors.IsNotFound(err) {
				continue
			}
			if ts.routeTable.DeleteFunction(key) == routetable.ShapeChanged {
				recordDrift("removed function", key.NamespacedName)
				ts.signalMaterialize()
			}
			continue
		}
		// A materialized alias or version route: live in EITHER set means
		// keep it. The FunctionAlias webhook (aliasNameShadowsVersionScheme,
		// pkg/apis/core/v1/validation.go) rejects any alias named like one of
		// ITS OWN function's published versions ("<functionName>-v<seq>"),
		// so for a well-formed object this InternalKey collision cannot
		// happen at all: the alias and version namespaces are disjoint by
		// construction. A hand-crafted/legacy object that bypassed the
		// webhook could still collide; both this sweep and the reconcilers
		// simply apply whichever event landed last (last-writer-wins) —
		// deliberately unenforced here, since the webhook is the single
		// place this ambiguity is meant to be prevented.
		if _, ok := liveAliasKeys[key]; ok {
			continue
		}
		if _, ok := liveVersionKeys[key]; ok {
			continue
		}
		// Re-check before deleting, mirroring the Suffix=="" branch above: a
		// FunctionAlias/FunctionVersion created while this pass was walking
		// (its reconciler already applied the route) is absent from the LIST
		// snapshot, and tearing its route down here would be self-inflicted
		// drift — plus a materializer signal — that the object's next event or
		// the next pass has to undo. suffixStillClaimed Gets the live object
		// by (namespace, suffix) and scopes it to THIS function, the same
		// check the delete-event path performs. A transient read error skips
		// the delete too (the next pass retries); only a confirmed-gone
		// claimant is cleaned up.
		claimed, err := ts.suffixStillClaimed(ctx, key)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if claimed {
			continue
		}
		if ts.routeTable.DeleteFunction(key) == routetable.ShapeChanged {
			recordDrift("removed alias or version", types.NamespacedName{Namespace: key.Namespace, Name: key.Suffix})
			ts.signalMaterialize()
		}
	}

	liveTriggers := make(map[types.UID]struct{}, len(triggerList.Items))
	for i := range triggerList.Items {
		trigger := &triggerList.Items[i]
		if !ts.routeTable.AdmitsNamespace(trigger.Namespace) {
			continue
		}
		liveTriggers[trigger.UID] = struct{}{}
		res, err := ts.applyTriggerIncremental(ctx, trigger)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if res != routetable.NoChange {
			recordDrift("trigger", types.NamespacedName{Namespace: trigger.Namespace, Name: trigger.Name})
		}
	}
	for uid, key := range ts.routeTable.PublicTriggers() {
		if _, ok := liveTriggers[uid]; ok {
			continue
		}
		// Mid-pass-create guard (same idea as the function side): re-read
		// before deleting, but compare UIDs — a live object with the SAME
		// UID means the trigger was created while this pass walked (its
		// reconciler already applied it; the LIST snapshot is just stale).
		// A live object with a DIFFERENT UID is a delete+recreate whose old
		// entry must still be dropped, and a transient read error skips the
		// delete (the next pass retries).
		cur := &fv1.HTTPTrigger{}
		switch err := ts.client.Get(ctx, key, cur); {
		case err == nil && cur.UID == uid:
			continue
		case err != nil && !apierrors.IsNotFound(err):
			continue
		}
		if ts.routeTable.DeleteTrigger(uid) == routetable.ShapeChanged {
			recordDrift("removed trigger", key)
			ts.signalMaterialize()
		}
	}

	ts.updateRoutesGauge()
	if !initial && drift > 0 {
		resyncDrift.Add(ctx, int64(drift))
		ts.logger.Info("route table resync corrected drift (a watch event was missed)", "corrections", drift, "examples", examples)
	}
	return drift, errs
}
