// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package versioning

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
)

func newAliasReconciler(t *testing.T, objs ...client.Object) (*AliasReconciler, client.Client) {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(objs...).
		WithStatusSubresource(&fv1.FunctionAlias{}).
		Build()
	r := &AliasReconciler{logger: logr.Discard(), client: c}
	return r, c
}

func testFunction(name string, uid types.UID) *fv1.Function {
	return &fv1.Function{
		Name: name, Namespace: "default", UID: uid, Generation: 1,
	}
}

func testVersion(fnName string, seq int64, digest string) *fv1.FunctionVersion {
	return &fv1.FunctionVersion{
		Name:      fnName + "-v" + strconv.FormatInt(seq, 10),
		Namespace: "default",
		Labels:    map[string]string{fv1.VersionFunctionNameLabel: fnName},
		Spec: fv1.FunctionVersionSpec{
			FunctionName:  fnName,
			FunctionUID:   "fn-uid",
			Sequence:      seq,
			PackageDigest: digest,
		},
	}
}

func testAliasNamePinned(name, fnName, version string) *fv1.FunctionAlias {
	return &fv1.FunctionAlias{
		Name: name, Namespace: "default", Generation: 1,
		Spec: fv1.FunctionAliasSpec{FunctionName: fnName, Version: version},
	}
}

func testAliasDigestPinned(name, fnName, digest string) *fv1.FunctionAlias {
	return &fv1.FunctionAlias{
		Name: name, Namespace: "default", Generation: 1,
		Spec: fv1.FunctionAliasSpec{FunctionName: fnName, PackageDigest: digest},
	}
}

func reconcileAlias(t *testing.T, r *AliasReconciler, name string) {
	t.Helper()
	_, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "default", Name: name})
	require.NoError(t, err)
}

func getAlias(t *testing.T, c client.Client, name string) *fv1.FunctionAlias {
	t.Helper()
	a := &fv1.FunctionAlias{}
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Namespace: "default", Name: name}, a))
	return a
}

func TestAliasReconcileNamePinnedResolves(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersion("hello", 1, "sha256:aaa")
	alias := testAliasNamePinned("prod", "hello", v.Name)
	r, c := newAliasReconciler(t, fn, v, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	assert.Equal(t, v.Name, got.Status.ResolvedVersion)
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved))
	cond := conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionResolved)
	require.NotNil(t, cond)
	assert.Equal(t, fv1.FunctionAliasReasonResolved, cond.Reason)
	assert.Empty(t, got.Status.History, "no history on first resolution")
}

func TestAliasReconcileNamePinnedVersionMissing(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	alias := testAliasNamePinned("prod", "hello", "hello-v9")
	r, c := newAliasReconciler(t, fn, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	assert.Empty(t, got.Status.ResolvedVersion)
	assert.False(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved))
	cond := conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionResolved)
	require.NotNil(t, cond)
	assert.Equal(t, fv1.FunctionAliasReasonVersionNotFound, cond.Reason)
}

// TestAliasReconcileNamePinnedVersionDeletedKeepsLastResolved covers the
// defense-in-depth path the webhook's create/update-time existence check
// cannot: a name-pinned alias that already resolved successfully, whose
// target FunctionVersion is later deleted out from under it. Resolution
// must degrade to Resolved=False/VersionNotFound while leaving
// ResolvedVersion at its last value -- the same "keep serving the last
// resolved target" contract the digest-pinned unmatched path already
// guarantees.
func TestAliasReconcileNamePinnedVersionDeletedKeepsLastResolved(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersion("hello", 1, "sha256:aaa")
	alias := testAliasNamePinned("prod", "hello", v.Name)
	r, c := newAliasReconciler(t, fn, v, alias)

	reconcileAlias(t, r, "prod")
	got := getAlias(t, c, "prod")
	require.Equal(t, v.Name, got.Status.ResolvedVersion)
	require.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved))

	require.NoError(t, c.Delete(t.Context(), v))

	reconcileAlias(t, r, "prod")
	final := getAlias(t, c, "prod")
	assert.Equal(t, v.Name, final.Status.ResolvedVersion, "ResolvedVersion must stay at the last resolved target")
	assert.False(t, conditions.IsTrue(final.Status.Conditions, fv1.FunctionAliasConditionResolved))
	cond := conditions.Find(final.Status.Conditions, fv1.FunctionAliasConditionResolved)
	require.NotNil(t, cond)
	assert.Equal(t, fv1.FunctionAliasReasonVersionNotFound, cond.Reason)
}

func TestAliasReconcileDigestPinnedPicksHighestSequence(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v1 := testVersion("hello", 1, "sha256:bbb")
	v2 := testVersion("hello", 2, "sha256:bbb")
	v3 := testVersion("hello", 3, "sha256:ccc") // different digest, must not be picked
	alias := testAliasDigestPinned("prod", "hello", "sha256:bbb")
	r, c := newAliasReconciler(t, fn, v1, v2, v3, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	assert.Equal(t, v2.Name, got.Status.ResolvedVersion, "must pick the highest-Sequence version matching the digest")
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved))
}

func TestAliasReconcileDigestAppearsLaterFlipsFalseToTrue(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	alias := testAliasDigestPinned("prod", "hello", "sha256:ddd")
	r, c := newAliasReconciler(t, fn, alias)

	// First reconcile: no matching FunctionVersion exists yet.
	reconcileAlias(t, r, "prod")
	got := getAlias(t, c, "prod")
	assert.False(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved))
	cond := conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionResolved)
	require.NotNil(t, cond)
	assert.Equal(t, fv1.FunctionAliasReasonDigestUnmatched, cond.Reason)
	assert.Empty(t, got.Status.ResolvedVersion)

	// The matching version now appears (e.g. a publish landed after the alias
	// was created).
	v := testVersion("hello", 1, "sha256:ddd")
	require.NoError(t, c.Create(t.Context(), v))

	reconcileAlias(t, r, "prod")
	got = getAlias(t, c, "prod")
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved))
	assert.Equal(t, v.Name, got.Status.ResolvedVersion)
}

func TestAliasReconcileUnmatchedKeepsLastResolvedVersion(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersion("hello", 1, "sha256:eee")
	alias := testAliasDigestPinned("prod", "hello", "sha256:eee")
	r, c := newAliasReconciler(t, fn, v, alias)

	reconcileAlias(t, r, "prod")
	got := getAlias(t, c, "prod")
	require.Equal(t, v.Name, got.Status.ResolvedVersion)

	// Re-point the alias at a digest nothing records (e.g. the version
	// carrying it was garbage collected, or the spec was updated ahead of
	// the publish).
	got.Spec.PackageDigest = "sha256:doesnotexist"
	got.Generation = 2
	require.NoError(t, c.Update(t.Context(), got))

	reconcileAlias(t, r, "prod")
	final := getAlias(t, c, "prod")
	assert.Equal(t, v.Name, final.Status.ResolvedVersion, "ResolvedVersion must stay at the last resolved target")
	assert.False(t, conditions.IsTrue(final.Status.Conditions, fv1.FunctionAliasConditionResolved))
	cond := conditions.Find(final.Status.Conditions, fv1.FunctionAliasConditionResolved)
	require.NotNil(t, cond)
	assert.Equal(t, fv1.FunctionAliasReasonDigestUnmatched, cond.Reason)
}

// TestAliasReconcileHistoryAppendedOnlyOnChange drives two reconciles at the
// same target and asserts no history entry is added by the second (a no-op
// re-resolution), then a third reconcile after retargeting appends exactly
// one entry for the outgoing version.
func TestAliasReconcileHistoryAppendedOnlyOnChange(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v1 := testVersion("hello", 1, "sha256:v1")
	v2 := testVersion("hello", 2, "sha256:v2")
	alias := testAliasNamePinned("prod", "hello", v1.Name)
	r, c := newAliasReconciler(t, fn, v1, v2, alias)

	reconcileAlias(t, r, "prod")
	reconcileAlias(t, r, "prod") // no-op: still pinned at v1
	got := getAlias(t, c, "prod")
	assert.Empty(t, got.Status.History, "no history until the target actually changes")

	got.Spec.Version = v2.Name
	got.Generation = 2
	require.NoError(t, c.Update(t.Context(), got))

	reconcileAlias(t, r, "prod")
	final := getAlias(t, c, "prod")
	require.Len(t, final.Status.History, 1)
	assert.Equal(t, v1.Name, final.Status.History[0].Version, "the OUTGOING target is recorded")
	assert.Equal(t, "sha256:v1", final.Status.History[0].PackageDigest)
	assert.Equal(t, v2.Name, final.Status.ResolvedVersion)
}

// TestAliasReconcileHistoryBoundedAtTen drives 12 distinct retargets and
// asserts the history caps at 10 entries, most recent last, oldest dropped
// from the front.
func TestAliasReconcileHistoryBoundedAtTen(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	objs := []client.Object{fn}
	versions := make([]*fv1.FunctionVersion, 0, 13)
	for i := int64(1); i <= 13; i++ {
		v := testVersion("hello", i, "sha256:v"+strconv.FormatInt(i, 10))
		versions = append(versions, v)
		objs = append(objs, v)
	}
	alias := testAliasNamePinned("prod", "hello", versions[0].Name)
	objs = append(objs, alias)
	r, c := newAliasReconciler(t, objs...)

	reconcileAlias(t, r, "prod") // resolves to v1, no history yet

	gen := int64(1)
	for i := 1; i < 13; i++ { // 12 repoints: v2..v13
		gen++
		got := getAlias(t, c, "prod")
		got.Spec.Version = versions[i].Name
		got.Generation = gen
		require.NoError(t, c.Update(t.Context(), got))
		reconcileAlias(t, r, "prod")
	}

	final := getAlias(t, c, "prod")
	require.Len(t, final.Status.History, aliasHistoryLimit)
	// 12 transitions occurred (v1->v2, v2->v3, ..., v12->v13); the oldest two
	// (outgoing v1, outgoing v2) were dropped, leaving outgoing v3..v12 with
	// v12 last (most recent).
	assert.Equal(t, "hello-v3", final.Status.History[0].Version)
	assert.Equal(t, "hello-v12", final.Status.History[len(final.Status.History)-1].Version)
	assert.Equal(t, versions[12].Name, final.Status.ResolvedVersion)
}

func TestAliasReconcileOwnerRefRepairMissing(t *testing.T) {
	fn := testFunction("hello", "fn-uid-123")
	alias := testAliasNamePinned("prod", "hello", "")
	alias.Spec.Version = ""
	alias.Spec.PackageDigest = "sha256:whatever"
	r, c := newAliasReconciler(t, fn, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	require.Len(t, got.OwnerReferences, 1)
	assert.Equal(t, "Function", got.OwnerReferences[0].Kind)
	assert.Equal(t, "hello", got.OwnerReferences[0].Name)
	assert.Equal(t, fn.UID, got.OwnerReferences[0].UID)
}

func TestAliasReconcileOwnerRefRepairStaleUID(t *testing.T) {
	fn := testFunction("hello", "fn-uid-current")
	alias := testAliasNamePinned("prod", "hello", "")
	alias.Spec.PackageDigest = "sha256:whatever"
	alias.OwnerReferences = []metav1.OwnerReference{
		{APIVersion: fv1.SchemeGroupVersion.String(), Kind: "Function", Name: "hello", UID: "stale-uid"},
	}
	r, c := newAliasReconciler(t, fn, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	require.Len(t, got.OwnerReferences, 1, "stale ref is replaced, not duplicated")
	assert.Equal(t, fn.UID, got.OwnerReferences[0].UID)
}

func TestAliasReconcileOwnerRefToleratesAbsentFunction(t *testing.T) {
	alias := testAliasNamePinned("prod", "does-not-exist", "")
	alias.Spec.PackageDigest = "sha256:whatever"
	r, c := newAliasReconciler(t, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	assert.Empty(t, got.OwnerReferences, "no Function to repair against; left as-is")
}

func TestAliasReconcileLabelBackfill(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersion("hello", 1, "sha256:aaa")
	alias := testAliasNamePinned("prod", "hello", v.Name)
	alias.Labels = nil
	r, c := newAliasReconciler(t, fn, v, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	assert.Equal(t, "hello", got.Labels[fv1.VersionFunctionNameLabel])
}

func TestAliasReconcileLabelBackfillCorrectsStaleValue(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersion("hello", 1, "sha256:aaa")
	alias := testAliasNamePinned("prod", "hello", v.Name)
	alias.Labels = map[string]string{fv1.VersionFunctionNameLabel: "stale-name"}
	r, c := newAliasReconciler(t, fn, v, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	assert.Equal(t, "hello", got.Labels[fv1.VersionFunctionNameLabel])
}

// TestAliasReconcileIdempotentNoWritesOnSecondReconcile is the anti-loop
// guarantee: once an alias's metadata is repaired and its status reflects
// the correct resolution, a second reconcile with nothing changed in the
// world must not issue a single Update or status Patch. Without this, the
// controller would fight its own writes forever (every status write is
// itself a new event on the FunctionAlias it watches).
func TestAliasReconcileIdempotentNoWritesOnSecondReconcile(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersion("hello", 1, "sha256:aaa")
	alias := testAliasNamePinned("prod", "hello", v.Name)

	c := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(fn, v, alias).
		WithStatusSubresource(&fv1.FunctionAlias{}).
		Build()
	r := &AliasReconciler{logger: logr.Discard(), client: c}

	// First reconcile does the repair + resolve work.
	reconcileAlias(t, r, "prod")

	writes := 0
	counting := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(fn, v, getAlias(t, c, "prod")).
		WithStatusSubresource(&fv1.FunctionAlias{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				writes++
				return cl.Update(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				writes++
				return cl.Patch(ctx, obj, patch, opts...)
			},
			SubResourcePatch: func(ctx context.Context, cl client.Client, subResourceName string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				writes++
				return cl.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()
	r2 := &AliasReconciler{logger: logr.Discard(), client: counting}

	reconcileAlias(t, r2, "prod")

	assert.Zero(t, writes, "a fully-converged reconcile must perform zero writes")
}

func TestMapVersionToAliasesFiltersByFunctionAndRelevance(t *testing.T) {
	// resolvedAlias is already Resolved=True at a digest that does NOT match
	// the new version -- must not be enqueued.
	resolvedAlias := testAliasDigestPinned("resolved", "hello", "sha256:other")
	conditions.Set(&resolvedAlias.Status.Conditions, metav1.Condition{
		Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionTrue, Reason: fv1.FunctionAliasReasonResolved,
	})

	// unresolvedAlias is Resolved=False -- must be enqueued regardless of digest.
	unresolvedAlias := testAliasDigestPinned("unresolved", "hello", "sha256:unrelated")
	conditions.Set(&unresolvedAlias.Status.Conditions, metav1.Condition{
		Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionFalse, Reason: fv1.FunctionAliasReasonDigestUnmatched,
	})

	// digestMatchAlias is Resolved=True already, but its digest matches the
	// new version exactly -- still enqueued (defensive; also covers a
	// same-digest republish).
	digestMatchAlias := testAliasDigestPinned("digest-match", "hello", "sha256:new")
	conditions.Set(&digestMatchAlias.Status.Conditions, metav1.Condition{
		Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionTrue, Reason: fv1.FunctionAliasReasonResolved,
	})

	// otherFunctionAlias is unresolved but for a different function -- must
	// never be enqueued by a version that isn't its own function's.
	otherFunctionAlias := testAliasDigestPinned("other-fn", "goodbye", "sha256:new")
	conditions.Set(&otherFunctionAlias.Status.Conditions, metav1.Condition{
		Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionFalse, Reason: fv1.FunctionAliasReasonDigestUnmatched,
	})

	r, _ := newAliasReconciler(t, resolvedAlias, unresolvedAlias, digestMatchAlias, otherFunctionAlias)
	newVersion := testVersion("hello", 5, "sha256:new")

	reqs := r.mapVersionToAliases(t.Context(), newVersion)

	names := make([]string, 0, len(reqs))
	for _, req := range reqs {
		names = append(names, req.Name)
	}
	assert.ElementsMatch(t, []string{"unresolved", "digest-match"}, names)
}

// TestMapVersionToAliasesEnqueuesResolvedNamePinnedAliasOnVersionEvent is the
// regression test for the defense-in-depth gap: a name-pinned alias that is
// already Resolved=True (so the "unresolved" clause never fires) and has no
// PackageDigest (so "digestMatch" never fires either) must still be
// re-enqueued by an event on the FunctionVersion it is pinned to -- in
// particular its DELETE event, which is what lets Reconcile downgrade
// ResolvedVersion's Resolved condition once the target is gone. The map
// function receives the same last-known object on a Delete event as on
// Create/Update, so this is exercised the same way regardless of which
// event actually fired.
func TestMapVersionToAliasesEnqueuesResolvedNamePinnedAliasOnVersionEvent(t *testing.T) {
	v := testVersion("hello", 1, "sha256:aaa")

	primaryPinned := testAliasNamePinned("primary", "hello", v.Name)
	conditions.Set(&primaryPinned.Status.Conditions, metav1.Condition{
		Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionTrue, Reason: fv1.FunctionAliasReasonResolved,
	})
	primaryPinned.Status.ResolvedVersion = v.Name

	secondaryPinned := testAliasNamePinned("secondary", "hello", "hello-v9") // primary target unrelated
	secondaryPinned.Spec.SecondaryVersion = v.Name
	conditions.Set(&secondaryPinned.Status.Conditions, metav1.Condition{
		Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionTrue, Reason: fv1.FunctionAliasReasonResolved,
	})

	unrelatedPinned := testAliasNamePinned("unrelated", "hello", "hello-v2") // pinned at a different version
	conditions.Set(&unrelatedPinned.Status.Conditions, metav1.Condition{
		Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionTrue, Reason: fv1.FunctionAliasReasonResolved,
	})

	otherFunctionPinned := testAliasNamePinned("other-fn", "goodbye", v.Name) // same version name, different function
	conditions.Set(&otherFunctionPinned.Status.Conditions, metav1.Condition{
		Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionTrue, Reason: fv1.FunctionAliasReasonResolved,
	})

	r, _ := newAliasReconciler(t, primaryPinned, secondaryPinned, unrelatedPinned, otherFunctionPinned)

	reqs := r.mapVersionToAliases(t.Context(), v)

	names := make([]string, 0, len(reqs))
	for _, req := range reqs {
		names = append(names, req.Name)
	}
	assert.ElementsMatch(t, []string{"primary", "secondary"}, names)
}

func TestAliasReconcileNotFoundIsNotAnError(t *testing.T) {
	r, _ := newAliasReconciler(t)
	_, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "default", Name: "missing"})
	assert.NoError(t, err)
}

// --- EnvDrift condition ---

func testEnvironment(namespace, name string, generation int64, image string) *fv1.Environment {
	return &fv1.Environment{
		Name: name, Namespace: namespace, Generation: generation,
		Spec: fv1.EnvironmentSpec{Version: 1, Runtime: fv1.Runtime{Image: image}},
	}
}

// testVersionWithEnv builds a FunctionVersion carrying the env-observation
// fields (EnvObservedGeneration/EnvRuntimeImage) plus a Snapshot.Environment
// reference, everything applyEnvDrift needs. envNS == "" exercises the
// same-namespace-as-function fallback (publish.go:118).
func testVersionWithEnv(fnName string, seq int64, digest, envNS, envName string, envObservedGen int64, envImage string) *fv1.FunctionVersion {
	v := testVersion(fnName, seq, digest)
	v.Spec.EnvObservedGeneration = envObservedGen
	v.Spec.EnvRuntimeImage = envImage
	v.Spec.Snapshot.Environment = fv1.EnvironmentReference{Namespace: envNS, Name: envName}
	return v
}

func TestAliasReconcileEnvDriftSetWhenGenerationMoved(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	env := testEnvironment("default", "nodejs", 2, "fission/node-env:v2")
	v := testVersionWithEnv("hello", 1, "sha256:aaa", "", "nodejs", 1, "fission/node-env:v1")
	alias := testAliasNamePinned("prod", "hello", v.Name)
	r, c := newAliasReconciler(t, fn, env, v, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	cond := conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift)
	require.NotNil(t, cond, "EnvDrift must be set once resolution + env are both assessable")
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Equal(t, fv1.FunctionAliasReasonEnvGenerationDrift, cond.Reason)
	assert.Contains(t, cond.Message, "default/nodejs")
	assert.Contains(t, cond.Message, "generation 1")
	assert.Contains(t, cond.Message, "generation 2")
	assert.Contains(t, cond.Message, "runtime image also changed")
}

func TestAliasReconcileEnvDriftFalseWhenGenerationMatches(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	env := testEnvironment("default", "nodejs", 1, "fission/node-env:v1")
	v := testVersionWithEnv("hello", 1, "sha256:aaa", "", "nodejs", 1, "fission/node-env:v1")
	alias := testAliasNamePinned("prod", "hello", v.Name)
	r, c := newAliasReconciler(t, fn, env, v, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	cond := conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, fv1.FunctionAliasReasonEnvCurrent, cond.Reason)
	assert.NotContains(t, cond.Message, "runtime image also changed")
}

func TestAliasReconcileEnvDriftUsesCrossNamespaceSnapshotEnvironment(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	env := testEnvironment("envs-ns", "nodejs", 3, "fission/node-env:v3")
	v := testVersionWithEnv("hello", 1, "sha256:aaa", "envs-ns", "nodejs", 1, "fission/node-env:v1")
	alias := testAliasNamePinned("prod", "hello", v.Name)
	r, c := newAliasReconciler(t, fn, env, v, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	cond := conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Contains(t, cond.Message, "envs-ns/nodejs")
}

func TestAliasReconcileEnvDriftRemovedWhenAliasUnresolved(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	alias := testAliasNamePinned("prod", "hello", "hello-v9") // no such version
	r, c := newAliasReconciler(t, fn, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	assert.Nil(t, conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift),
		"unresolved alias has no assessable target; EnvDrift must be absent, not False")
}

func TestAliasReconcileEnvDriftRemovedWhenEnvironmentMissing(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersionWithEnv("hello", 1, "sha256:aaa", "", "does-not-exist", 1, "fission/node-env:v1")
	alias := testAliasNamePinned("prod", "hello", v.Name)
	r, c := newAliasReconciler(t, fn, v, alias)

	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	require.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved), "resolution itself must still succeed")
	assert.Nil(t, conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift),
		"missing Environment is not assessable; EnvDrift must be absent")
}

// TestAliasReconcileEnvDriftClearedOnceMissingEnvironmentAppears exercises
// the removed->set transition: EnvDrift starts absent (env missing), then
// becomes assessable once the env is created.
func TestAliasReconcileEnvDriftClearedOnceMissingEnvironmentAppears(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersionWithEnv("hello", 1, "sha256:aaa", "", "nodejs", 1, "fission/node-env:v1")
	alias := testAliasNamePinned("prod", "hello", v.Name)
	r, c := newAliasReconciler(t, fn, v, alias)

	reconcileAlias(t, r, "prod")
	got := getAlias(t, c, "prod")
	require.Nil(t, conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift))

	env := testEnvironment("default", "nodejs", 1, "fission/node-env:v1")
	require.NoError(t, c.Create(t.Context(), env))

	reconcileAlias(t, r, "prod")
	final := getAlias(t, c, "prod")
	cond := conditions.Find(final.Status.Conditions, fv1.FunctionAliasConditionEnvDrift)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
}

// TestAliasReconcileIdempotentNoWritesOnSecondReconcileWithEnvDrift extends
// the anti-loop guarantee (TestAliasReconcileIdempotentNoWritesOnSecondReconcile)
// to a converged alias that also carries an EnvDrift=True condition: the
// second reconcile — same alias, same version, same (still-drifted)
// environment — must still perform zero writes.
func TestAliasReconcileIdempotentNoWritesOnSecondReconcileWithEnvDrift(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	env := testEnvironment("default", "nodejs", 2, "fission/node-env:v2")
	v := testVersionWithEnv("hello", 1, "sha256:aaa", "", "nodejs", 1, "fission/node-env:v1")
	alias := testAliasNamePinned("prod", "hello", v.Name)

	c := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(fn, env, v, alias).
		WithStatusSubresource(&fv1.FunctionAlias{}).
		Build()
	r := &AliasReconciler{logger: logr.Discard(), client: c}

	reconcileAlias(t, r, "prod")
	got := getAlias(t, c, "prod")
	require.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift), "precondition: drift must be set")

	writes := 0
	counting := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(fn, env, v, got).
		WithStatusSubresource(&fv1.FunctionAlias{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				writes++
				return cl.Update(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				writes++
				return cl.Patch(ctx, obj, patch, opts...)
			},
			SubResourcePatch: func(ctx context.Context, cl client.Client, subResourceName string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				writes++
				return cl.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()
	r2 := &AliasReconciler{logger: logr.Discard(), client: counting}

	reconcileAlias(t, r2, "prod")

	assert.Zero(t, writes, "a fully-converged reconcile — including a stable EnvDrift condition — must perform zero writes")
}

func TestNotAssessableGetErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"not found", apierrors.NewNotFound(schema.GroupResource{Group: fv1.SchemeGroupVersion.Group, Resource: "environments"}, "nodejs"), true},
		{"forbidden", apierrors.NewForbidden(schema.GroupResource{Group: fv1.SchemeGroupVersion.Group, Resource: "environments"}, "nodejs", errors.New("rbac")), true},
		{"uncached namespace (controller-runtime multi-namespace cache)", fmt.Errorf("unable to get: default/nodejs because of unknown namespace for the cache"), true},
		{"unrelated error", errors.New("connection refused"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, notAssessableGetErr(tc.err))
		})
	}
}

// forbiddenGetInterceptor returns a client.Client wrapping objs that returns
// a Forbidden error for any Get of an object whose type matches forbidType
// (a zero-value instance, e.g. &fv1.Environment{}), and otherwise behaves
// like a normal fake client.
func forbiddenGetInterceptor(t *testing.T, forbidType client.Object, objs ...client.Object) client.Client {
	t.Helper()
	forbidKind := fmt.Sprintf("%T", forbidType)
	return fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(objs...).
		WithStatusSubresource(&fv1.FunctionAlias{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if fmt.Sprintf("%T", obj) == forbidKind {
					return apierrors.NewForbidden(schema.GroupResource{Group: fv1.SchemeGroupVersion.Group, Resource: "resource"}, key.Name, errors.New("rbac: not permitted in this namespace"))
				}
				return cl.Get(ctx, key, obj, opts...)
			},
		}).
		Build()
}

// TestAliasReconcileEnvDriftForbiddenEnvironmentGetDoesNotErrorLoop is the
// review-flagged regression: a Forbidden Get on the Environment (the
// realistic shape of a cross-namespace Snapshot.Environment reference under
// a namespace-scoped buildermgr Role) must degrade to "EnvDrift not
// assessable" exactly like NotFound -- NOT abort writeStatus before its
// Patch call. Before the fix, this reconcile would return a non-nil error
// on every call (an error loop) and the Resolved condition/History set
// earlier in the SAME writeStatus call would never reach the API server.
func TestAliasReconcileEnvDriftForbiddenEnvironmentGetDoesNotErrorLoop(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersionWithEnv("hello", 1, "sha256:aaa", "", "nodejs", 1, "fission/node-env:v1")
	alias := testAliasNamePinned("prod", "hello", v.Name)

	c := forbiddenGetInterceptor(t, &fv1.Environment{}, fn, v, alias)
	r := &AliasReconciler{logger: logr.Discard(), client: c}

	_, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "default", Name: "prod"})
	require.NoError(t, err, "a Forbidden Environment Get must not error-loop the reconcile")

	got := getAlias(t, c, "prod")
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved),
		"the Resolved condition computed earlier in the same writeStatus call must still be persisted")
	assert.Equal(t, v.Name, got.Status.ResolvedVersion)
	assert.Nil(t, conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift),
		"not assessable (Forbidden); EnvDrift must be absent, not an error")
}

// TestAliasReconcileEnvDriftForbiddenVersionGetDoesNotErrorLoop is the same
// regression for the FunctionVersion Get (applyEnvDrift's first Get, ahead
// of the Environment Get) -- symmetry requested in review. Uses a
// digest-pinned alias deliberately: resolve() resolves a digest-pinned
// target via List, not Get, so the interceptor's Forbidden-on-Get only ever
// fires inside applyEnvDrift, not also inside resolve() (which a
// name-pinned alias would hit too, since both call sites Get the exact same
// FunctionVersion object -- that would test resolve()'s own error handling
// instead of applyEnvDrift's).
func TestAliasReconcileEnvDriftForbiddenVersionGetDoesNotErrorLoop(t *testing.T) {
	fn := testFunction("hello", "fn-uid")
	v := testVersionWithEnv("hello", 1, "sha256:aaa", "", "nodejs", 1, "fission/node-env:v1")
	alias := testAliasDigestPinned("prod", "hello", "sha256:aaa")

	c := forbiddenGetInterceptor(t, &fv1.FunctionVersion{}, fn, v, alias)
	r := &AliasReconciler{logger: logr.Discard(), client: c}

	_, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "default", Name: "prod"})
	require.NoError(t, err, "a Forbidden FunctionVersion Get must not error-loop the reconcile")

	got := getAlias(t, c, "prod")
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved),
		"digest resolution goes through List, unaffected by the Get interceptor; Resolved must still land")
	assert.Nil(t, conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift),
		"not assessable (Forbidden); EnvDrift must be absent, not an error")
}

// --- Environment watch -> alias enqueue ---

func TestMapEnvToAliasesEnqueuesCrossNamespaceMatch(t *testing.T) {
	// matching: alias's resolved version snapshot references envs-ns/nodejs.
	vMatch := testVersionWithEnv("hello", 1, "sha256:aaa", "envs-ns", "nodejs", 1, "fission/node-env:v1")
	aliasMatch := testAliasNamePinned("prod", "hello", vMatch.Name)
	aliasMatch.Status.ResolvedVersion = vMatch.Name

	// same-namespace fallback: envNS unset on the snapshot, alias lives in
	// "default", and the event Environment is also in "default" -- must match.
	vFallback := testVersionWithEnv("other", 1, "sha256:bbb", "", "nodejs", 1, "fission/node-env:v1")
	vFallback.Namespace = "default"
	aliasFallback := testAliasNamePinned("prod-fallback", "other", vFallback.Name)
	aliasFallback.Namespace = "default"
	aliasFallback.Status.ResolvedVersion = vFallback.Name

	// non-matching: different env name.
	vOther := testVersionWithEnv("hello2", 1, "sha256:ccc", "envs-ns", "python", 1, "fission/python-env:v1")
	aliasOther := testAliasNamePinned("prod-other", "hello2", vOther.Name)
	aliasOther.Status.ResolvedVersion = vOther.Name

	// The target version does not exist, so there is no matching snapshot.
	aliasUnresolved := testAliasNamePinned("unresolved", "hello3", "hello3-v1")

	r, _ := newAliasReconciler(t, vMatch, aliasMatch, vFallback, aliasFallback, vOther, aliasOther, aliasUnresolved)

	env := testEnvironment("envs-ns", "nodejs", 5, "fission/node-env:v5")
	reqs := r.mapEnvToAliases(t.Context(), env)

	names := make([]string, 0, len(reqs))
	for _, req := range reqs {
		names = append(names, req.Name)
	}
	assert.ElementsMatch(t, []string{"prod"}, names)

	envDefault := testEnvironment("default", "nodejs", 5, "fission/node-env:v5")
	reqs = r.mapEnvToAliases(t.Context(), envDefault)
	names = names[:0]
	for _, req := range reqs {
		names = append(names, req.Name)
	}
	assert.ElementsMatch(t, []string{"prod-fallback"}, names)
}

// --- RFC-0025 phase 5 canary shim contract (pkg/canaryconfigmgr) ---
//
// pkg/canaryconfigmgr cannot be imported here (its canaryConfigMgr type and
// step/rollForwardAlias/rollbackAlias methods are unexported), so these tests
// walk the shim's WRITE SHAPES — reproduced from its documented contract —
// directly through this reconciler's writeStatus, verifying the
// History-append property the shim's role mapping depends on: resolve()
// tracks only Spec.Version, never Weight/SecondaryVersion (the weighted
// split is a router-side concern), so a write that leaves Version unchanged
// in VALUE never appends, regardless of how many times it repeats.

// updateAliasSpec re-Gets alias by name (picking up whatever a prior
// reconcile wrote to Status, mirroring canaryconfigmgr's own re-read-before-write
// pattern) and applies mutate to its Spec.
func updateAliasSpec(t *testing.T, c client.Client, name string, mutate func(*fv1.FunctionAliasSpec)) {
	t.Helper()
	a := &fv1.FunctionAlias{}
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Namespace: "default", Name: name}, a))
	mutate(&a.Spec)
	require.NoError(t, c.Update(t.Context(), a))
}

func TestAliasReconcileCanaryShimProgressionThenPromotionWrites(t *testing.T) {
	oldVer := testVersion("orders", 1, "")
	newVer := testVersion("orders", 2, "")
	alias := testAliasNamePinned("prod", "orders", oldVer.Name)
	r, c := newAliasReconciler(t, testFunction("orders", "fn-uid"), oldVer, newVer, alias)

	// Establish ResolvedVersion=old, no History (first-ever resolution).
	reconcileAlias(t, r, "prod")
	got := getAlias(t, c, "prod")
	assert.Equal(t, oldVer.Name, got.Status.ResolvedVersion)
	assert.Empty(t, got.Status.History)

	// Progression writes (rollForwardAlias's intermediate steps): Version
	// stays OLD, only Weight/SecondaryVersion move.
	for _, weight := range []int{70, 40, 10} {
		w := weight
		updateAliasSpec(t, c, "prod", func(s *fv1.FunctionAliasSpec) {
			s.Version = oldVer.Name
			s.Weight = &w
			s.SecondaryVersion = newVer.Name
		})
		reconcileAlias(t, r, "prod")
	}
	got = getAlias(t, c, "prod")
	assert.Equal(t, oldVer.Name, got.Status.ResolvedVersion, "progression writes must not move ResolvedVersion")
	assert.Empty(t, got.Status.History, "progression writes must never append")

	// Terminal SUCCESS write (rollForwardAlias's "done" path): Version flips
	// OLD -> NEW, Weight/SecondaryVersion cleared — the shim's single
	// value-changing write.
	updateAliasSpec(t, c, "prod", func(s *fv1.FunctionAliasSpec) {
		s.Version = newVer.Name
		s.Weight = nil
		s.SecondaryVersion = ""
	})
	reconcileAlias(t, r, "prod")

	got = getAlias(t, c, "prod")
	assert.Equal(t, newVer.Name, got.Status.ResolvedVersion)
	require.Len(t, got.Status.History, 1, "promotion must append exactly one record")
	assert.Equal(t, oldVer.Name, got.Status.History[0].Version, "the appended record is the outgoing OLD target")
}

func TestAliasReconcileCanaryShimFailureWriteAppendsNothing(t *testing.T) {
	oldVer := testVersion("orders", 1, "")
	newVer := testVersion("orders", 2, "")
	alias := testAliasNamePinned("prod", "orders", oldVer.Name)
	r, c := newAliasReconciler(t, testFunction("orders", "fn-uid"), oldVer, newVer, alias)

	reconcileAlias(t, r, "prod") // establish ResolvedVersion=old, no History

	weight := 70
	updateAliasSpec(t, c, "prod", func(s *fv1.FunctionAliasSpec) {
		s.Version = oldVer.Name
		s.Weight = &weight
		s.SecondaryVersion = newVer.Name
	})
	reconcileAlias(t, r, "prod")

	// Terminal FAILURE (rollbackAlias) write: Version stays OLD —
	// canaryconfigmgr never touches it on a rollback.
	updateAliasSpec(t, c, "prod", func(s *fv1.FunctionAliasSpec) {
		s.Version = oldVer.Name
		s.Weight = nil
		s.SecondaryVersion = ""
	})
	reconcileAlias(t, r, "prod")

	got := getAlias(t, c, "prod")
	assert.Equal(t, oldVer.Name, got.Status.ResolvedVersion)
	assert.Empty(t, got.Status.History, "a rollback write that never changed Version must append nothing")
}

func TestAliasResolutionAfterFunctionReplacement(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"name", "digest", "other function"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			fn := testFunction("hello", "replacement")
			old := testVersion("hello", 9, "sha256:aaa")
			old.Spec.FunctionUID = "original"
			current := testVersion("hello", 1, old.Spec.PackageDigest)
			current.Spec.FunctionUID = fn.UID
			alias := testAliasNamePinned("prod", fn.Name, old.Name)
			switch mode {
			case "digest":
				alias = testAliasDigestPinned("prod", fn.Name, old.Spec.PackageDigest)
			case "other function":
				old.Spec.FunctionName = "other"
				old.Spec.FunctionUID = fn.UID
			}
			r, c := newAliasReconciler(t, fn, old, current, alias)
			reconcileAlias(t, r, alias.Name)
			got := getAlias(t, c, alias.Name)
			if mode == "digest" {
				assert.Equal(t, current.Name, got.Status.ResolvedVersion)
				assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved))
				return
			}
			assert.Empty(t, got.Status.ResolvedVersion)
			assert.False(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved))
		})
	}
}

func TestAliasOwnerAppears(t *testing.T) {
	t.Parallel()
	fn := testFunction("hello", "fn-uid")
	v := testVersion(fn.Name, 1, "sha256:aaa")
	alias := testAliasNamePinned("prod", fn.Name, v.Name)
	unrelated := testAliasNamePinned("other", "other", "other-v1")
	remote := alias.DeepCopy()
	remote.Namespace = "elsewhere"
	r, c := newAliasReconciler(t, v, alias, unrelated, remote)
	reconcileAlias(t, r, alias.Name)
	got := getAlias(t, c, alias.Name)
	cond := conditions.Find(got.Status.Conditions, fv1.FunctionAliasConditionResolved)
	require.NotNil(t, cond)
	assert.Equal(t, fv1.FunctionAliasReasonFunctionNotFound, cond.Reason)
	require.NoError(t, c.Create(t.Context(), fn))
	requests := r.mapFunctionToAliases(t.Context(), fn)
	require.Equal(t, []ctrl.Request{{NamespacedName: client.ObjectKeyFromObject(alias)}}, requests)
	reconcileAlias(t, r, requests[0].Name)
	got = getAlias(t, c, alias.Name)
	assert.Equal(t, v.Name, got.Status.ResolvedVersion)
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionResolved))
}

func TestAliasEnvironmentBeforeStatus(t *testing.T) {
	t.Parallel()
	fn := testFunction("hello", "fn-uid")
	version := testVersionWithEnv("hello", 1, "sha256:aaa", "", "nodejs", 1, "node:v1")
	alias := testAliasNamePinned("prod", "hello", version.Name)
	env := testEnvironment("default", "nodejs", 2, "node:v1")
	r, c := newAliasReconciler(t, fn, alias, version, env)
	// The Environment watch can see the new generation while the alias
	// informer still shows the object from before its first status patch.
	requests := r.mapEnvToAliases(t.Context(), env)
	require.Len(t, requests, 1)
	_, err := r.Reconcile(t.Context(), requests[0])
	require.NoError(t, err)
	got := getAlias(t, c, alias.Name)
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift))
}

func TestAliasRejectsStaleStatusPatch(t *testing.T) {
	t.Parallel()
	alias := testAliasNamePinned("prod", "hello", "hello-v1")
	r, c := newAliasReconciler(t, alias)
	stale := getAlias(t, c, alias.Name)
	current := stale.DeepCopy()
	current.Spec.Version = "hello-v2"
	require.NoError(t, c.Update(t.Context(), current))
	err := r.writeStatus(t.Context(), stale, "hello-v1", true, fv1.FunctionAliasReasonResolved)
	assert.True(t, apierrors.IsConflict(err), "stale status patch must conflict, got %v", err)
	assert.Empty(t, getAlias(t, c, alias.Name).Status.ResolvedVersion)
}

func TestAliasDigestResolutionRechecksDrift(t *testing.T) {
	t.Parallel()
	fn := testFunction("hello", "fn-uid")
	v := testVersionWithEnv("hello", 1, "sha256:aaa", "", "nodejs", 1, "node:v1")
	before := testAliasDigestPinned("prod", "hello", v.Spec.PackageDigest)
	env := testEnvironment("default", "nodejs", 2, "node:v1")
	r, c := newAliasReconciler(t, fn, v, before, env)
	require.Empty(t, r.mapEnvToAliases(t.Context(), env))
	after := getAlias(t, c, before.Name)
	after.Status.ResolvedVersion = v.Name
	require.NoError(t, c.Status().Update(t.Context(), after))
	pred := aliasWatchPredicate()
	require.True(t, pred.Update(event.UpdateEvent{ObjectOld: before, ObjectNew: after}))
	reconcileAlias(t, r, after.Name)
	got := getAlias(t, c, after.Name)
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionAliasConditionEnvDrift))
	assert.False(t, pred.Update(event.UpdateEvent{ObjectOld: after, ObjectNew: got}), "condition changes must not cause a write loop")
}
