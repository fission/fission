// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
)

func newReconciler(t *testing.T, objs ...client.Object) (*FunctionToolReconciler, *Registry, client.WithWatch) {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(objs...).
		WithStatusSubresource(&fv1.Function{}).
		Build()
	reg := NewRegistry()
	server := NewServer(reg, NewProxy("http://router-internal", nil, logr.Discard(), 0), NewAuthorizer(nil), logr.Discard())
	r := &FunctionToolReconciler{
		logger: logr.Discard(),
		client: c,
		reg:    reg,
		server: server,
	}
	return r, reg, c
}

func exposedFn(name string, tool *fv1.ToolConfig) *fv1.Function {
	return &fv1.Function{
		Name: name, Namespace: "default", Generation: 1, UID: types.UID("uid-" + name),
		Spec: fv1.FunctionSpec{Tool: tool},
	}
}

func TestFunctionToolReconcilerExpose(t *testing.T) {
	fn := exposedFn("hello", &fv1.ToolConfig{
		Description: "greets",
		InputSchema: &apiextensionsv1.JSON{Raw: []byte(`{"type":"object","properties":{"name":{"type":"string"}}}`)},
	})
	r, reg, c := newReconciler(t, fn)
	key := types.NamespacedName{Namespace: "default", Name: "hello"}
	ctx := t.Context()

	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)

	e, ok := reg.Lookup("default-hello")
	require.True(t, ok, "tool should be registered")
	assert.Equal(t, "greets", e.Description)
	assert.JSONEq(t, `{"type":"object","properties":{"name":{"type":"string"}}}`, string(e.InputSchema), "raw input schema round-trips")

	got := &fv1.Function{}
	require.NoError(t, c.Get(ctx, key, got))
	assert.True(t, conditions.IsTrue(got.Status.Conditions, fv1.FunctionConditionToolExposed), "ToolExposed should be True")
}

func TestFunctionToolReconcilerNotExposed(t *testing.T) {
	fn := exposedFn("plain", nil) // no Tool
	r, reg, _ := newReconciler(t, fn)
	key := types.NamespacedName{Namespace: "default", Name: "plain"}

	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Zero(t, reg.Len(), "a function without Tool must not be advertised")
}

func TestFunctionToolReconcilerToggleOff(t *testing.T) {
	t.Parallel()
	fn := exposedFn("toggle", &fv1.ToolConfig{Description: "d"})
	r, reg, c := newReconciler(t, fn)
	key := types.NamespacedName{Namespace: "default", Name: "toggle"}
	ctx := t.Context()

	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	_, ok := reg.Lookup("default-toggle")
	require.True(t, ok)

	// Clear Tool (presence is the on switch) and reconcile: the tool must drop.
	got := &fv1.Function{}
	require.NoError(t, c.Get(ctx, key, got))
	got.Spec.Tool = nil
	require.NoError(t, c.Update(ctx, got))

	_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	_, ok = reg.Lookup("default-toggle")
	assert.False(t, ok, "tool should be removed once Tool is cleared")
	require.NoError(t, c.Get(ctx, key, got))
	assert.Nil(t, conditions.Find(got.Status.Conditions, fv1.FunctionConditionToolExposed))
}

func TestFunctionToolReconcilerRename(t *testing.T) {
	fn := exposedFn("rn", &fv1.ToolConfig{Description: "d", ToolName: "first"})
	r, reg, c := newReconciler(t, fn)
	key := types.NamespacedName{Namespace: "default", Name: "rn"}
	ctx := t.Context()

	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	_, ok := reg.Lookup("first")
	require.True(t, ok)

	got := &fv1.Function{}
	require.NoError(t, c.Get(ctx, key, got))
	got.Spec.Tool.ToolName = "second"
	require.NoError(t, c.Update(ctx, got))

	_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	_, ok = reg.Lookup("first")
	assert.False(t, ok, "old tool name dropped on rename")
	_, ok = reg.Lookup("second")
	assert.True(t, ok, "new tool name registered")
}

// conflictStatus asserts a function carries ToolExposed=False/ToolNameConflict.
func conflictStatus(t *testing.T, c client.Client, ctx context.Context, name string) {
	t.Helper()
	gotFn := &fv1.Function{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Namespace: "default", Name: name}, gotFn))
	cond := meta.FindStatusCondition(gotFn.Status.Conditions, fv1.FunctionConditionToolExposed)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, fv1.FunctionReasonToolNameConflict, cond.Reason)
}

// TestFunctionToolReconcilerNameConflict verifies that a contested tool name is
// resolved to the lexicographically-smallest function regardless of reconcile
// order, and the loser is marked ToolExposed=False either way (conflict path
// when it reconciles second, eviction path when the winner reconciles second).
func TestFunctionToolReconcilerNameConflict(t *testing.T) {
	rec := func(t *testing.T, r *FunctionToolReconciler, name string) {
		t.Helper()
		_, err := r.Reconcile(t.Context(), ctrl.Request{Namespace: "default", Name: name})
		require.NoError(t, err)
	}

	t.Run("loser reconciles second (conflict path)", func(t *testing.T) {
		win := exposedFn("aaa", &fv1.ToolConfig{Description: "d", ToolName: "shared"})
		lose := exposedFn("zzz", &fv1.ToolConfig{Description: "d", ToolName: "shared"})
		r, reg, c := newReconciler(t, win, lose)
		rec(t, r, "aaa")
		rec(t, r, "zzz")

		got, ok := reg.Lookup("shared")
		require.True(t, ok)
		assert.Equal(t, "aaa", got.FnName, "smaller key wins")
		assert.Equal(t, 1, reg.Len())
		conflictStatus(t, c, t.Context(), "zzz")
	})

	t.Run("winner reconciles second (eviction path)", func(t *testing.T) {
		win := exposedFn("aaa", &fv1.ToolConfig{Description: "d", ToolName: "shared"})
		lose := exposedFn("zzz", &fv1.ToolConfig{Description: "d", ToolName: "shared"})
		r, reg, c := newReconciler(t, win, lose)
		rec(t, r, "zzz") // loser registers first
		rec(t, r, "aaa") // winner takes over, evicting the loser

		got, ok := reg.Lookup("shared")
		require.True(t, ok)
		assert.Equal(t, "aaa", got.FnName, "smaller key takes over the name")
		assert.Equal(t, 1, reg.Len())
		conflictStatus(t, c, t.Context(), "zzz") // evicted loser marked not-exposed
	})
}

// mkVersion builds a minimal FunctionVersion snapshot for tests. The fake
// client does not run CEL/webhook admission, so only the fields resolveEntry
// itself reads (FunctionName, FunctionUID, Snapshot) need to be populated.
func mkVersion(name, fnName string, snapshot fv1.FunctionSpec) *fv1.FunctionVersion {
	return &fv1.FunctionVersion{
		Name: name, Namespace: "default",
		Spec: fv1.FunctionVersionSpec{
			FunctionName:  fnName,
			FunctionUID:   types.UID("uid-" + fnName),
			Sequence:      1,
			Snapshot:      snapshot,
			PackageDigest: "sha256:" + strings.Repeat("a", 64),
			PublishedAt:   metav1.Now(),
		},
	}
}

// mkAlias builds a FunctionAlias. Exactly one of version/resolved is
// typically non-empty in a test, mirroring the Spec.Version-XOR-
// Status.ResolvedVersion precedence resolveEntry applies.
func mkAlias(name, fnName, version, resolved string) *fv1.FunctionAlias {
	return &fv1.FunctionAlias{
		Name: name, Namespace: "default",
		Spec:   fv1.FunctionAliasSpec{FunctionName: fnName, Version: version},
		Status: fv1.FunctionAliasStatus{ResolvedVersion: resolved},
	}
}

// TestFunctionToolReconciler_AliasBuildsFromResolvedSnapshot is the RFC-0025
// "snapshot wins" case: the live function's Tool config differs from the
// alias-resolved version's recorded snapshot, and the registered entry must
// come from the snapshot, not the live spec.
func TestFunctionToolReconciler_AliasBuildsFromResolvedSnapshot(t *testing.T) {
	t.Parallel()
	liveSchema := &apiextensionsv1.JSON{Raw: []byte(`{"type":"object","properties":{"live":{"type":"string"}}}`)}
	snapSchema := &apiextensionsv1.JSON{Raw: []byte(`{"type":"object","properties":{"snap":{"type":"string"}}}`)}

	fn := exposedFn("aliased", &fv1.ToolConfig{Alias: "live-alias", Description: "live-desc", InputSchema: liveSchema})
	v := mkVersion("aliased-v1", "aliased", fv1.FunctionSpec{
		Tool: &fv1.ToolConfig{Alias: "live-alias", Description: "snap-desc", InputSchema: snapSchema},
	})
	alias := mkAlias("live-alias", "aliased", "aliased-v1", "")

	r, reg, _ := newReconciler(t, fn, v, alias)
	key := types.NamespacedName{Namespace: "default", Name: "aliased"}
	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)

	e, ok := reg.Lookup("default-aliased")
	require.True(t, ok)
	assert.Equal(t, "snap-desc", e.Description, "snapshot's Tool config wins over live's")
	assert.JSONEq(t, string(snapSchema.Raw), string(e.InputSchema))
	assert.Equal(t, "live-alias", e.Alias, "entry proxies through the alias route")
	assert.Equal(t, "aliased", e.FnName)
	assert.Equal(t, "default", e.Namespace)
}

// TestFunctionToolReconciler_AliasResolvesViaStatus covers the
// digest-pinned/eventual-resolution path: Spec.Version empty,
// Status.ResolvedVersion set by the (separate, leader-elected) alias
// resolver.
func TestFunctionToolReconciler_AliasResolvesViaStatus(t *testing.T) {
	t.Parallel()
	fn := exposedFn("aliased2", &fv1.ToolConfig{Alias: "digest-alias", Description: "live-desc"})
	v := mkVersion("aliased2-v1", "aliased2", fv1.FunctionSpec{
		Tool: &fv1.ToolConfig{Alias: "digest-alias", Description: "snap-desc"},
	})
	alias := mkAlias("digest-alias", "aliased2", "", "aliased2-v1")

	r, reg, _ := newReconciler(t, fn, v, alias)
	key := types.NamespacedName{Namespace: "default", Name: "aliased2"}
	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)

	e, ok := reg.Lookup("default-aliased2")
	require.True(t, ok)
	assert.Equal(t, "snap-desc", e.Description)
	assert.Equal(t, "digest-alias", e.Alias)
}

// TestFunctionToolReconciler_AliasUnresolvedNeverRegistered_FallsBackToLive
// covers a brand-new alias-addressed Tool whose alias has never resolved
// (missing entirely, in this case): a tool must still be advertised, built
// from the live function's own Tool config, and callable directly (no Alias
// suffix -- the router has never materialized a route for an alias that has
// never resolved).
func TestFunctionToolReconciler_AliasUnresolvedNeverRegistered_FallsBackToLive(t *testing.T) {
	t.Parallel()
	fn := exposedFn("aliased3", &fv1.ToolConfig{Alias: "missing-alias", Description: "live-desc"})
	// No FunctionAlias object created: the alias does not exist yet.
	r, reg, _ := newReconciler(t, fn)
	key := types.NamespacedName{Namespace: "default", Name: "aliased3"}
	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)

	e, ok := reg.Lookup("default-aliased3")
	require.True(t, ok, "a tool must still be advertised while the alias is unresolved")
	assert.Equal(t, "live-desc", e.Description)
	assert.Empty(t, e.Alias, "fallback entry must call the live function directly, not an unmaterialized alias route")
}

// TestFunctionToolReconciler_AliasUnresolvedAfterward_KeepsLastEntry covers
// an alias that resolved once and then stops resolving (e.g. its target
// FunctionVersion is deleted): the previously-registered entry must keep
// serving untouched rather than being pulled or reverted to the live spec.
func TestFunctionToolReconciler_AliasUnresolvedAfterward_KeepsLastEntry(t *testing.T) {
	t.Parallel()
	fn := exposedFn("aliased4", &fv1.ToolConfig{Alias: "flaky-alias", Description: "live-desc"})
	v := mkVersion("aliased4-v1", "aliased4", fv1.FunctionSpec{
		Tool: &fv1.ToolConfig{Alias: "flaky-alias", Description: "snap-desc"},
	})
	alias := mkAlias("flaky-alias", "aliased4", "aliased4-v1", "")

	r, reg, c := newReconciler(t, fn, v, alias)
	key := types.NamespacedName{Namespace: "default", Name: "aliased4"}
	ctx := t.Context()

	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	e, ok := reg.Lookup("default-aliased4")
	require.True(t, ok)
	assert.Equal(t, "snap-desc", e.Description, "precondition: alias resolved once")

	// The version disappears (GC'd) while the alias still names it.
	require.NoError(t, c.Delete(ctx, v))

	_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	e, ok = reg.Lookup("default-aliased4")
	require.True(t, ok, "the last-known entry must keep serving")
	assert.Equal(t, "snap-desc", e.Description, "unchanged: not reverted to live nor removed")
	assert.Equal(t, "flaky-alias", e.Alias)
}

// TestFunctionToolReconciler_AliasFallbackConditionReasonTransitions is the
// auditability requirement: a fallback-serving entry (alias never resolved)
// must carry a distinct ToolExposed Reason/Message naming the unresolved
// alias, and the Reason must flip back to the normal one the reconcile after
// the alias resolves.
func TestFunctionToolReconciler_AliasFallbackConditionReasonTransitions(t *testing.T) {
	t.Parallel()
	fn := exposedFn("flips", &fv1.ToolConfig{Alias: "not-yet-alias", Description: "live-desc"})
	r, reg, c := newReconciler(t, fn)
	key := types.NamespacedName{Namespace: "default", Name: "flips"}
	ctx := t.Context()

	// Pass 1: the alias does not exist yet -- fallback-serving.
	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)

	e, ok := reg.Lookup("default-flips")
	require.True(t, ok)
	assert.Empty(t, e.Alias, "fallback entry calls the live function directly")

	got := &fv1.Function{}
	require.NoError(t, c.Get(ctx, key, got))
	cond := meta.FindStatusCondition(got.Status.Conditions, fv1.FunctionConditionToolExposed)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Equal(t, fv1.FunctionReasonToolAliasFallback, cond.Reason, "fallback-serving must carry a distinct Reason")
	assert.Contains(t, cond.Message, "not-yet-alias", "message must name the unresolved alias")

	// The alias now shows up and resolves to a version.
	v := mkVersion("flips-v1", "flips", fv1.FunctionSpec{
		Tool: &fv1.ToolConfig{Alias: "not-yet-alias", Description: "snap-desc"},
	})
	alias := mkAlias("not-yet-alias", "flips", "flips-v1", "")
	require.NoError(t, c.Create(ctx, v))
	require.NoError(t, c.Create(ctx, alias))

	// Pass 2: resolves successfully -- Reason must flip back.
	_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)

	e, ok = reg.Lookup("default-flips")
	require.True(t, ok)
	assert.Equal(t, "snap-desc", e.Description, "now served from the resolved snapshot")
	assert.Equal(t, "not-yet-alias", e.Alias)

	require.NoError(t, c.Get(ctx, key, got))
	cond = meta.FindStatusCondition(got.Status.Conditions, fv1.FunctionConditionToolExposed)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Equal(t, fv1.FunctionReasonToolExposed, cond.Reason, "must flip back to the normal Reason once resolved")
}

func TestFunctionToolReconcilerDelete(t *testing.T) {
	fn := exposedFn("del", &fv1.ToolConfig{Description: "d"})
	r, reg, c := newReconciler(t, fn)
	key := types.NamespacedName{Namespace: "default", Name: "del"}
	ctx := t.Context()

	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	require.NotZero(t, reg.Len())

	got := &fv1.Function{}
	require.NoError(t, c.Get(ctx, key, got))
	require.NoError(t, c.Delete(ctx, got))

	_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	assert.Zero(t, reg.Len(), "tool removed after function deletion")
}

// TestFunctionToolReconcilerRefusesNonObjectSchema pins the reconciler-side
// guard against the SDK's AddTool panic: a stored Function whose input schema
// predates the admission tightening (type != "object") must NOT be advertised
// — and must not take the reconciler down — and its condition must say why.
// A previously-registered tool for the same function is dropped.
func TestFunctionToolReconcilerRefusesNonObjectSchema(t *testing.T) {
	fn := exposedFn("legacy", &fv1.ToolConfig{
		Description: "predates the type check",
		InputSchema: &apiextensionsv1.JSON{Raw: []byte(`{"type":"string"}`)},
	})
	r, reg, c := newReconciler(t, fn)
	key := types.NamespacedName{Namespace: "default", Name: "legacy"}
	ctx := t.Context()

	// Simulate a prior good registration so the guard's cleanup is observable.
	reg.Upsert(entry("default", "legacy", "default-legacy"))
	require.True(t, reg.HasFunction(key))

	require.NotPanics(t, func() {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
	})

	assert.False(t, reg.HasFunction(key), "a non-registrable schema must not stay advertised")
	got := &fv1.Function{}
	require.NoError(t, c.Get(ctx, key, got))
	cond := conditions.Find(got.Status.Conditions, fv1.FunctionConditionToolExposed)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, fv1.FunctionReasonToolInvalidSchema, cond.Reason)
}

// TestFunctionToolReconcilerRefusesBadHeaderAnnotation covers the SECOND
// AddTool panic class — malformed x-mcp-header parameter annotations — which
// a structural "type == object" check cannot see. The probe-based guard is
// the SDK's own rule set, so this must be refused the same way, and the
// registry must NOT be left holding an entry that AddTool never accepted.
func TestFunctionToolReconcilerRefusesBadHeaderAnnotation(t *testing.T) {
	fn := exposedFn("hdr", &fv1.ToolConfig{
		Description: "empty header annotation",
		InputSchema: &apiextensionsv1.JSON{Raw: []byte(`{"type":"object","properties":{"p":{"type":"string","x-mcp-header":""}}}`)},
	})
	r, reg, c := newReconciler(t, fn)
	key := types.NamespacedName{Namespace: "default", Name: "hdr"}
	ctx := t.Context()

	require.NotPanics(t, func() {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
	})
	assert.False(t, reg.HasFunction(key), "an SDK-rejected tool must not be registered")

	// A second reconcile must reach the same verdict (no UpsertNoChange
	// short-circuit flipping the condition to True).
	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	got := &fv1.Function{}
	require.NoError(t, c.Get(ctx, key, got))
	cond := conditions.Find(got.Status.Conditions, fv1.FunctionConditionToolExposed)
	require.NotNil(t, cond)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, fv1.FunctionReasonToolInvalidSchema, cond.Reason)
}

func TestAliasToolOwnership(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"tool absent", "old version", "different function", "wrong alias", "missing after recreate", "changed alias"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			fn := exposedFn("hello", &fv1.ToolConfig{Description: "live", Alias: "prod"})
			fn.UID = "original"
			alias := mkAlias("prod", fn.Name, "hello-v1", "")
			old := mkVersion("hello-v1", fn.Name, fv1.FunctionSpec{Tool: &fv1.ToolConfig{Description: "snapshot"}})
			old.Spec.FunctionUID = fn.UID
			next := mkVersion("hello-v2", fn.Name, fv1.FunctionSpec{Tool: &fv1.ToolConfig{Description: "next"}})
			next.Spec.FunctionUID = fn.UID
			switch mode {
			case "tool absent":
				next.Spec.Snapshot.Tool = nil
			case "old version":
				next.Spec.FunctionUID = "other"
			case "different function":
				next.Spec.FunctionName = "other"
			}
			r, reg, c := newReconciler(t, fn, alias, old, next)
			key := client.ObjectKeyFromObject(fn)
			reconcile := func() {
				_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
				require.NoError(t, err)
			}
			reconcile()
			require.True(t, reg.HasFunction(key))
			if mode == "changed alias" {
				live := &fv1.Function{}
				require.NoError(t, c.Get(ctx, key, live))
				live.Spec.Tool.Alias = "waiting"
				require.NoError(t, c.Update(ctx, live))
				reconcile()
				e, ok := reg.Lookup("default-hello")
				require.True(t, ok)
				assert.Equal(t, "live", e.Description)
				assert.Empty(t, e.Alias)
				return
			}
			if mode == "missing after recreate" {
				require.NoError(t, c.Delete(ctx, fn))
				require.NoError(t, c.Delete(ctx, alias))
				fn.UID = "replacement"
				fn.ResourceVersion = ""
				require.NoError(t, c.Create(ctx, fn))
				reconcile()
				e, ok := reg.Lookup("default-hello")
				require.True(t, ok)
				assert.Equal(t, "live", e.Description)
				assert.Empty(t, e.Alias)
				return
			}
			alias.Spec.Version = next.Name
			if mode == "wrong alias" {
				alias.Spec.FunctionName = "other"
			}
			require.NoError(t, c.Update(ctx, alias))
			require.NotPanics(t, reconcile)
			assert.False(t, reg.HasFunction(key))
			got := &fv1.Function{}
			require.NoError(t, c.Get(ctx, key, got))
			cond := meta.FindStatusCondition(got.Status.Conditions, fv1.FunctionConditionToolExposed)
			require.NotNil(t, cond)
			assert.Equal(t, metav1.ConditionFalse, cond.Status)
			assert.Equal(t, fv1.FunctionReasonToolAliasUnavailable, cond.Reason)
			alias.Spec.Version = old.Name
			alias.Spec.FunctionName = fn.Name
			require.NoError(t, c.Update(ctx, alias))
			reconcile()
			assert.True(t, reg.HasFunction(key))
		})
	}
}

func TestToolNameHandoff(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"conflict", "eviction"} {
		for _, change := range []string{"delete", "rename", "opt-out", "waiting opts out"} {
			t.Run(order+"/"+change, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				tool := func(name string) *fv1.Function {
					return exposedFn(name, &fv1.ToolConfig{Description: name, ToolName: "shared"})
				}
				a, b, c := tool("a"), tool("b"), tool("c")
				r, reg, cl := newReconciler(t, a, b, c)
				var pending []ctrl.Request
				r.enqueue = func(req ctrl.Request) { pending = append(pending, req) }
				reconcile := func(fn *fv1.Function) {
					_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(fn)})
					require.NoError(t, err)
				}
				if order == "conflict" {
					reconcile(a)
					reconcile(b)
					reconcile(c)
				} else {
					reconcile(c)
					reconcile(b)
					reconcile(a)
				}
				require.Empty(t, pending)
				conflictStatus(t, cl, ctx, b.Name)
				conflictStatus(t, cl, ctx, c.Name)
				edit := func(fn *fv1.Function, tc *fv1.ToolConfig) {
					require.NoError(t, cl.Get(ctx, client.ObjectKeyFromObject(fn), fn))
					fn.Spec.Tool = tc
					require.NoError(t, cl.Update(ctx, fn))
				}
				switch change {
				case "delete":
					require.NoError(t, cl.Delete(ctx, a))
				case "rename":
					edit(a, &fv1.ToolConfig{ToolName: "renamed", Description: "new"})
				default:
					edit(a, nil)
				}
				reconcile(a)
				require.Len(t, pending, 2)
				want := b.Name
				if change == "waiting opts out" {
					edit(b, nil)
					want = c.Name
				}
				for _, req := range pending {
					_, err := r.Reconcile(ctx, req)
					require.NoError(t, err)
				}
				entry, ok := reg.Lookup("shared")
				require.True(t, ok)
				assert.Equal(t, want, entry.FnName)
				assert.Len(t, pending, 2, "settled conflicts must not generate retries")
				if change == "rename" {
					renamed, exists := reg.Lookup("renamed")
					require.True(t, exists)
					assert.Equal(t, a.Name, renamed.FnName)
				}
				if want == b.Name {
					conflictStatus(t, cl, ctx, c.Name)
				} else {
					assert.Empty(t, r.waiting)
				}
			})
		}
	}
}

// The tenant can disappear after a tool event enters the worker queue.
// Cleanup must preserve unrelated tools and wake only live contenders.
func TestToolTenantWithdrawal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tool := func(ns, name, claim string) *fv1.Function {
		fn := exposedFn(name, &fv1.ToolConfig{ToolName: claim, Description: name})
		fn.Namespace = ns
		return fn
	}
	owner := tool("before", "one", "shared")
	stale := tool("before", "two", "shared")
	active := tool("current", "three", "shared")
	other := tool("current", "four", "other")
	r, reg, _ := newReconciler(t, owner, stale, active, other)
	members := map[string]bool{"before": true, "current": true}
	r.isTenant = func(ns string) bool { return members[ns] }
	var pending []ctrl.Request
	r.enqueue = func(req ctrl.Request) { pending = append(pending, req) }
	run := func(req ctrl.Request) {
		t.Helper()
		_, err := r.Reconcile(ctx, req)
		require.NoError(t, err)
	}
	request := func(fn *fv1.Function) ctrl.Request {
		return ctrl.Request{NamespacedName: client.ObjectKeyFromObject(fn)}
	}
	for _, fn := range []*fv1.Function{owner, stale, active, other} {
		run(request(fn))
	}
	require.Equal(t, 2, reg.Len())
	delete(members, "before")
	run(ctrl.Request{})
	assert.False(t, reg.HasFunction(client.ObjectKeyFromObject(owner)))
	require.Equal(t, []ctrl.Request{request(active)}, pending)
	run(pending[0])
	run(request(stale))
	run(request(owner))
	assert.Empty(t, r.waiting)
	assert.Equal(t, 2, reg.Len())
	current, ok := reg.Lookup("shared")
	require.True(t, ok)
	assert.Equal(t, active.Namespace, current.Namespace)
	assert.True(t, reg.HasFunction(client.ObjectKeyFromObject(other)))
}

func TestToolStatusConflict(t *testing.T) {
	t.Parallel()
	for _, displace := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry", true: "displace"}[displace], func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			a := exposedFn("a", &fv1.ToolConfig{ToolName: "shared", Description: "a"})
			b := exposedFn("b", &fv1.ToolConfig{ToolName: "shared", Description: "b"})
			r, reg, c := newReconciler(t, a, b)
			r.enqueue = func(ctrl.Request) {}
			fail := true
			r.client = interceptor.NewClient(c, interceptor.Funcs{
				SubResourceUpdate: func(ctx context.Context, cl client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					if fail && sub == "status" {
						fail = false
						return apierrors.NewConflict(fv1.Resource("functions"), obj.GetName(), assert.AnError)
					}
					return cl.SubResource(sub).Update(ctx, obj, opts...)
				},
			})
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(b)}
			_, err := r.Reconcile(ctx, req)
			require.True(t, apierrors.IsConflict(err), "lost status update must requeue the function")
			entry, ok := reg.Lookup("shared")
			require.True(t, ok)
			assert.Equal(t, "b", entry.Description)
			if displace {
				_, err = r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(a)})
				require.NoError(t, err)
			}
			_, err = r.Reconcile(ctx, req)
			require.NoError(t, err)
			require.NoError(t, c.Get(ctx, req.NamespacedName, b))
			assert.Equal(t, !displace, conditions.IsTrue(b.Status.Conditions, fv1.FunctionConditionToolExposed))
			if displace {
				conflictStatus(t, c, ctx, b.Name)
			}
		})
	}
}
