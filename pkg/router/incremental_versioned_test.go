// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/router/routetable"
)

// incrVersion builds a FunctionVersion CR pinning (uid, gen) of fnName.
func incrVersion(name, ns, fnName string, uid types.UID, gen, seq int64) *fv1.FunctionVersion {
	return &fv1.FunctionVersion{
		Name: name, Namespace: ns,
		Spec: fv1.FunctionVersionSpec{
			FunctionName:       fnName,
			FunctionUID:        uid,
			FunctionGeneration: gen,
			Sequence:           seq,
			Snapshot:           fv1.FunctionSpec{},
			PackageDigest:      "sha256:3333333333333333333333333333333333333333333333333333333333333",
			PublishedAt:        metav1.Now(),
		},
	}
}

// incrVersionedTrigger builds an HTTPTrigger pinned to a FunctionVersion (an
// RFC-0025 Version reference) rather than the live Function.
func incrVersionedTrigger(name, ns string, gen int64, url, fnName, version string) *fv1.HTTPTrigger {
	return &fv1.HTTPTrigger{
		Name: name, Namespace: ns, Generation: gen, UID: types.UID("trig-" + name), ResourceVersion: "1",
		Spec: fv1.HTTPTriggerSpec{
			RelativeURL: url,
			Methods:     []string{http.MethodGet},
			FunctionReference: fv1.FunctionReference{
				Type: fv1.FunctionReferenceTypeFunctionName, Name: fnName, Version: version,
			},
		},
	}
}

// TestIncrementalVersionedTriggerReResolvesOnFunctionEvent pins the
// invariant that a versioned trigger's FnGens key is a BackendKey
// ("hello@hello-v1"), not the live function's plain name, so reindexLocked
// must strip the "@version" suffix back to the plain name before populating
// fnIndex: a live-Function DELETE event is always looked up via
// TriggersForFunction by plain name, so without the stripped index this
// trigger would never be found and its route would incorrectly keep serving
// after its underlying function is gone. The delete must cascade: the route
// drops and the trigger is marked FunctionNotFound.
func TestIncrementalVersionedTriggerReResolvesOnFunctionEvent(t *testing.T) {
	fn := incrFn("hello", "myns", 1) // UID: "fn-hello" (incrFn's convention)
	v := incrVersion("hello-v1", "myns", "hello", fn.UID, fn.Generation, 1)
	trigger := incrVersionedTrigger("t1", "myns", 1, "/hello", "hello", "hello-v1")
	ts, cl := newIncrementalTS(t, fn, v, trigger)
	ts.fissionClient = fissionfake.NewSimpleClientset(trigger)

	// Seed: function insert + versioned-trigger insert, both resolve.
	_, err := ts.applyFunctionIncremental(t.Context(), fn)
	require.NoError(t, err)
	res, err := ts.applyTriggerIncremental(t.Context(), trigger)
	require.NoError(t, err)
	require.Equal(t, routetable.ShapeChanged, res, "the versioned trigger must resolve and admit on first apply")
	requireSignal(t, ts)
	ts.materialize(t.Context())

	public, _ := muxes(ts)
	require.True(t, muxMatches(public, http.MethodGet, "/hello"), "versioned route must serve once resolved")

	// Live-Function DELETE event: this is the cascade under test. It must
	// find the versioned trigger via TriggersForFunction({myns, "hello"})
	// (the reindexLocked fix) and re-apply it, which now fails to resolve
	// (the live Function backing the pinned version is gone) and drops the
	// route.
	require.NoError(t, cl.Delete(t.Context(), fn))
	err = ts.deleteFunctionIncremental(t.Context(), types.NamespacedName{Namespace: "myns", Name: "hello"})
	require.NoError(t, err)
	requireSignal(t, ts)
	ts.materialize(t.Context())

	public, _ = muxes(ts)
	assert.False(t, muxMatches(public, http.MethodGet, "/hello"),
		"versioned trigger's route must drop once its live function is deleted (fnIndex cascade)")

	got, err := ts.fissionClient.CoreV1().HTTPTriggers("myns").Get(t.Context(), "t1", metav1.GetOptions{})
	require.NoError(t, err)
	requireCondition(t, got, fv1.HTTPTriggerConditionRouteAdmitted, metav1.ConditionFalse, fv1.HTTPTriggerReasonFunctionNotFound)
}

// TestIncrementalVersionedTriggerFnGensUsesBackendKey pins that a versioned
// trigger's applied RouteSpec.FnGens is actually keyed by BackendKey (not
// the plain function name) — the precondition the reindex-strip regression
// above depends on. A same-shape re-apply with an unchanged version pin must
// be NoChange (FnGens equality holds across identical BackendKeys).
func TestIncrementalVersionedTriggerFnGensUsesBackendKey(t *testing.T) {
	fn := incrFn("hello", "myns", 1)
	v := incrVersion("hello-v1", "myns", "hello", fn.UID, fn.Generation, 1)
	trigger := incrVersionedTrigger("t1", "myns", 1, "/hello", "hello", "hello-v1")
	ts, _ := newIncrementalTS(t, fn, v, trigger)

	res, err := ts.applyTriggerIncremental(t.Context(), trigger)
	require.NoError(t, err)
	require.Equal(t, routetable.ShapeChanged, res)

	// Re-apply the identical trigger: FnGens must compare equal (same
	// BackendKey, same Generation) for a NoChange result.
	res, err = ts.applyTriggerIncremental(t.Context(), trigger)
	require.NoError(t, err)
	assert.Equal(t, routetable.NoChange, res, "identical versioned re-apply must be a no-op")
}

// A work queue can combine delete and create into a single event for the
// replacement. Both objects start at generation one.
func TestRouteFunctionRecreation(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"resync", "event", "delete"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			old := incrFn("hello", "default", 1)
			live := incrTrigger("live", "default", 1, "/live", "hello")
			v := incrVersion("hello-v1", "default", "hello", old.UID, 1, 1)
			a := incrAlias("prod", "default", "hello", v.Name, 1)
			pin := incrVersionedTrigger("pin", "default", 1, "/pin", "hello", v.Name)
			alias := incrAliasTrigger("alias", "default", 1, "/alias", "hello", a.Name)
			ts, cl := newIncrementalTS(t, old, live, v, a, pin, alias)
			_, err := ts.resync(ctx, true)
			require.NoError(t, err)
			pub, internal := ts.routeTable.Sizes()
			require.Equal(t, 3, pub)
			require.Equal(t, 3, internal)
			require.NoError(t, cl.Delete(ctx, old))
			if path == "delete" {
				require.NoError(t, ts.deleteFunctionIncremental(ctx, types.NamespacedName{Namespace: old.Namespace, Name: old.Name}))
				pub, internal = ts.routeTable.Sizes()
				assert.Zero(t, pub)
				assert.Zero(t, internal)
				return
			}
			next := incrFn(old.Name, old.Namespace, 1)
			next.UID = "replacement"
			next.ResourceVersion = ""
			require.NoError(t, cl.Create(ctx, next))
			if path == "resync" {
				drift, err := ts.resync(ctx, false)
				require.NoError(t, err)
				assert.Positive(t, drift)
			} else {
				_, err = ts.applyFunctionIncremental(ctx, next)
				require.NoError(t, err)
			}
			pub, internal = ts.routeTable.Sizes()
			assert.Equal(t, 1, pub, "only the live trigger can resolve")
			assert.Equal(t, 1, internal, "both suffixes belonged to the old UID")
			drift, err := ts.resync(ctx, false)
			require.NoError(t, err)
			assert.Zero(t, drift, "the event and resync must agree")
		})
	}
}

func TestReplaceSameGenerationHandlers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fn := incrFn("hello", "default", 1)
	tr := incrTrigger("t", "default", 1, "/hello", "hello")
	ts, cl := newIncrementalTS(t, fn, tr)
	_, err := ts.resync(ctx, true)
	require.NoError(t, err)
	require.NoError(t, cl.Delete(ctx, fn))
	replacement := incrFn(fn.Name, fn.Namespace, 1)
	replacement.UID = "replacement"
	replacement.ResourceVersion = ""
	require.NoError(t, cl.Create(ctx, replacement))
	public, err := ts.applyTriggerIncremental(ctx, tr)
	require.NoError(t, err)
	assert.Equal(t, routetable.HandlerSwapped, public)
	internal, err := ts.applyFunctionIncremental(ctx, replacement)
	require.NoError(t, err)
	assert.Equal(t, routetable.HandlerSwapped, internal)
}
