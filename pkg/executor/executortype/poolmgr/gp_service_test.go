// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"fmt"
	"math"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"pgregory.net/rapid"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	executorUtil "github.com/fission/fission/pkg/executor/util"
	fakefission "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/utils"
)

func fnForService(name string, generation int64) *fv1.Function {
	return &fv1.Function{
		Name:       name,
		Namespace:  "default",
		UID:        "uid-1234",
		Generation: generation,
	}
}

func gpmForServiceTest(t *testing.T, objects ...runtime.Object) (*GenericPoolManager, *fake.Clientset) {
	t.Helper()
	kubeClient := fake.NewSimpleClientset(objects...)
	return &GenericPoolManager{
		logger:           logr.Discard(),
		kubernetesClient: kubeClient,
		nsResolver:       utils.DefaultNSResolver(),
		instanceID:       "inst-1",
	}, kubeClient
}

func TestFunctionServiceName(t *testing.T) {
	t.Parallel()

	t.Run("deterministic and prefixed", func(t *testing.T) {
		t.Parallel()
		fn := fnForService("hello", 1)
		name := functionServiceName(fn)
		assert.Equal(t, name, functionServiceName(fn), "name must be stable")
		assert.Contains(t, name, "fn-hello-")
		assert.LessOrEqual(t, len(name), 63)
	})

	t.Run("long function names are truncated to the service name limit", func(t *testing.T) {
		t.Parallel()
		long := make([]byte, 100)
		for i := range long {
			long[i] = 'a'
		}
		fn := fnForService(string(long), 1)
		name := functionServiceName(fn)
		assert.LessOrEqual(t, len(name), 63)
		assert.Contains(t, name, "fn-aaaa")
	})

	t.Run("same name different uid yields different services", func(t *testing.T) {
		t.Parallel()
		fnA := fnForService("hello", 1)
		fnB := fnForService("hello", 1)
		fnB.UID = "uid-5678"
		assert.NotEqual(t, functionServiceName(fnA), functionServiceName(fnB))
	})

	t.Run("versioned function gets a distinct, suffixed name", func(t *testing.T) {
		t.Parallel()
		fn := fnForService("hello", 1)
		unversioned := functionServiceName(fn)

		fn.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v3"}
		versioned := functionServiceName(fn)

		assert.LessOrEqual(t, len(versioned), 63)
		assert.NotEqual(t, unversioned, versioned, "a versioned Service must not collide with the unversioned one")
		assert.Contains(t, versioned, "-v3", "the -v<seq> tail must be recognizable in the derived name")
		assert.Equal(t, versioned, functionServiceName(fn), "name must be stable")
	})

	t.Run("two versions of the same function get distinct names", func(t *testing.T) {
		t.Parallel()
		fnV1 := fnForService("hello", 1)
		fnV1.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v1"}
		fnV2 := fnForService("hello", 1)
		fnV2.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v2"}

		assert.NotEqual(t, functionServiceName(fnV1), functionServiceName(fnV2))
	})
}

// TestFunctionServiceNameLengthBound is the RFC-0025 bound test (written
// before the versioned-suffix implementation, per TDD): for ANY function
// name length, UID, and published-version sequence number, both the
// unversioned and versioned derived Service names must fit the Kubernetes
// 63-char Service name limit, and a versioned name must never collide with
// its function's unversioned name.
func TestFunctionServiceNameLengthBound(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.StringMatching(`[a-z]([a-z0-9-]{0,251}[a-z0-9])?`).Draw(rt, "name")
		uid := rapid.StringMatching(`[a-f0-9-]{1,64}`).Draw(rt, "uid")
		seq := rapid.Int64Range(1, math.MaxInt64).Draw(rt, "seq")

		fn := &fv1.Function{
			Name: name,
			UID:  types.UID(uid),
		}
		unversioned := functionServiceName(fn)
		require.LessOrEqual(rt, len(unversioned), 63, "unversioned name must fit the 63-char limit")

		fn.Labels = map[string]string{
			fv1.FUNCTION_VERSION: fmt.Sprintf("%s-v%d", name, seq),
		}
		versioned := functionServiceName(fn)
		require.LessOrEqual(rt, len(versioned), 63, "versioned name must fit the 63-char limit")
		require.NotEqual(rt, unversioned, versioned, "a versioned name must never collide with the unversioned name")
		require.Equal(rt, versioned, functionServiceName(fn), "name must be deterministic")
	})
}

// TestVersionServiceSuffixHashFallback exercises executorUtil.VersionSuffix's
// fallback branch directly: a version label that does NOT end in the
// expected "-v<seq>" shape (regexp mismatch) falls back to an 8-hex-char
// hash-derived suffix. TestFunctionServiceNameLengthBound never reaches this
// branch -- its generated labels are always "<name>-v<seq>" -- so it is
// covered here explicitly.
func TestVersionServiceSuffixHashFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		label string
	}{
		{"no -v at all", "garbage"},
		{"-v tail with non-digit suffix", "fn-vabc"},
		{"-v<seq> not at the end", "fn-v3-extra"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			suffix := executorUtil.VersionSuffix(tc.label)

			assert.NotRegexp(t, `^-v[0-9]+$`, suffix, "a mismatched label must not produce the regex-tail shape")
			assert.Regexp(t, `^-v[0-9a-f]{8}$`, suffix, "the fallback must be \"-v\" + 8 hex chars")
			assert.LessOrEqual(t, len(suffix), 10, "the fallback suffix must be bounded regardless of label length")

			assert.Equal(t, suffix, executorUtil.VersionSuffix(tc.label), "the fallback must be deterministic")

			fn := fnForService("hello", 1)
			fn.Labels = map[string]string{fv1.FUNCTION_VERSION: tc.label}
			assert.LessOrEqual(t, len(functionServiceName(fn)), 63, "the derived Service name must still fit the limit")
		})
	}

	t.Run("distinct mismatched labels get distinct fallback suffixes", func(t *testing.T) {
		t.Parallel()
		assert.NotEqual(t, executorUtil.VersionSuffix("garbage"), executorUtil.VersionSuffix("fn-vabc"))
		assert.NotEqual(t, executorUtil.VersionSuffix("fn-vabc"), executorUtil.VersionSuffix("fn-v3-extra"))
	})
}

func TestEnsureFunctionService(t *testing.T) {
	t.Parallel()

	t.Run("creates a headless service with generation-scoped served selector", func(t *testing.T) {
		t.Parallel()
		gpm, kubeClient := gpmForServiceTest(t)
		fn := fnForService("hello", 3)

		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))

		svc, err := kubeClient.CoreV1().Services("default").Get(t.Context(), functionServiceName(fn), metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, apiv1.ClusterIPNone, svc.Spec.ClusterIP, "service must be headless")
		assert.Equal(t, map[string]string{
			fv1.FUNCTION_UID:        "uid-1234",
			fv1.FUNCTION_GENERATION: "3",
			fv1.SERVED_LABEL:        "true",
		}, svc.Spec.Selector)
		assert.Equal(t, fv1.MANAGED_BY_VALUE, svc.Labels[fv1.MANAGED_BY_LABEL])
		assert.Equal(t, string(fv1.ExecutorTypePoolmgr), svc.Labels[fv1.EXECUTOR_TYPE])
		assert.Equal(t, "hello", svc.Labels[fv1.FUNCTION_NAME])
		assert.Equal(t, "default", svc.Labels[fv1.FUNCTION_NAMESPACE])
		assert.Equal(t, "inst-1", svc.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])
	})

	t.Run("versioned function stamps FUNCTION_VERSION on labels and selector", func(t *testing.T) {
		t.Parallel()
		gpm, kubeClient := gpmForServiceTest(t)
		fn := fnForService("hello", 3)
		fn.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v2"}

		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))

		svc, err := kubeClient.CoreV1().Services("default").Get(t.Context(), functionServiceName(fn), metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "hello-v2", svc.Labels[fv1.FUNCTION_VERSION],
			"the version label must be mirrored onto the Service -- this is what the EndpointSlice controller mirrors onto slices")
		assert.Equal(t, "hello-v2", svc.Spec.Selector[fv1.FUNCTION_VERSION])
		// The unversioned Service for the same function must be a distinct object.
		unversioned := fnForService("hello", 3)
		_, err = kubeClient.CoreV1().Services("default").Get(t.Context(), functionServiceName(unversioned), metav1.GetOptions{})
		assert.True(t, kerrors.IsNotFound(err), "the unversioned Service must not have been created as a side effect")
	})

	t.Run("re-ensure of an unchanged service performs no write", func(t *testing.T) {
		t.Parallel()
		gpm, kubeClient := gpmForServiceTest(t)
		fn := fnForService("hello", 3)
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))

		var writes []string
		kubeClient.PrependReactor("update", "services", func(action k8stesting.Action) (bool, runtime.Object, error) {
			writes = append(writes, "update")
			return false, nil, nil
		})
		kubeClient.PrependReactor("create", "services", func(action k8stesting.Action) (bool, runtime.Object, error) {
			writes = append(writes, "create")
			return false, nil, nil
		})

		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))
		assert.Empty(t, writes, "steady-state ensure must be read-only")
	})

	t.Run("generation drift updates the selector", func(t *testing.T) {
		t.Parallel()
		gpm, kubeClient := gpmForServiceTest(t)
		fn := fnForService("hello", 3)
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))

		fn.Generation = 4
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))

		svc, err := kubeClient.CoreV1().Services("default").Get(t.Context(), functionServiceName(fn), metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "4", svc.Spec.Selector[fv1.FUNCTION_GENERATION],
			"selector must track the function generation so stale pods drop out of slices")
	})

	t.Run("instanceID drift is re-stamped", func(t *testing.T) {
		t.Parallel()
		gpm, kubeClient := gpmForServiceTest(t)
		fn := fnForService("hello", 3)
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))

		gpm.instanceID = "inst-2"
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))

		svc, err := kubeClient.CoreV1().Services("default").Get(t.Context(), functionServiceName(fn), metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "inst-2", svc.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])
	})

	t.Run("concurrent ensures tolerate the create race", func(t *testing.T) {
		t.Parallel()
		gpm, _ := gpmForServiceTest(t)
		fn := fnForService("hello", 3)

		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Go(func() {
				errs[i] = gpm.ensureFunctionService(t.Context(), fn)
			})
		}
		wg.Wait()
		for i := range errs {
			assert.NoError(t, errs[i], "ensure %d", i)
		}
	})
}

func TestDeleteFunctionService(t *testing.T) {
	t.Parallel()

	t.Run("deletes the service", func(t *testing.T) {
		t.Parallel()
		gpm, kubeClient := gpmForServiceTest(t)
		fn := fnForService("hello", 1)
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))

		require.NoError(t, gpm.deleteFunctionService(t.Context(), fn))
		_, err := kubeClient.CoreV1().Services("default").Get(t.Context(), functionServiceName(fn), metav1.GetOptions{})
		assert.Error(t, err, "service must be gone")
	})

	t.Run("missing service is success", func(t *testing.T) {
		t.Parallel()
		gpm, _ := gpmForServiceTest(t)
		assert.NoError(t, gpm.deleteFunctionService(t.Context(), fnForService("never-created", 1)))
	})

	// deleteFunctionService must List-and-delete every Service this function
	// owns, not just the single unversioned functionServiceName(fn) — deleting
	// only that one would orphan every per-version Service on function delete.
	t.Run("deletes every per-version service along with the unversioned one", func(t *testing.T) {
		t.Parallel()
		gpm, kubeClient := gpmForServiceTest(t)

		fn := fnForService("hello", 3)
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fn))

		fnV1 := fnForService("hello", 3)
		fnV1.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v1"}
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fnV1))

		fnV2 := fnForService("hello", 3)
		fnV2.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v2"}
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fnV2))

		// Sanity: three distinct Services actually exist before delete.
		svcs, err := kubeClient.CoreV1().Services("default").List(t.Context(), metav1.ListOptions{})
		require.NoError(t, err)
		require.Len(t, svcs.Items, 3)

		require.NoError(t, gpm.deleteFunctionService(t.Context(), fn))

		for _, f := range []*fv1.Function{fn, fnV1, fnV2} {
			_, err := kubeClient.CoreV1().Services("default").Get(t.Context(), functionServiceName(f), metav1.GetOptions{})
			assert.Truef(t, kerrors.IsNotFound(err), "service for labels %v must be gone, got err=%v", f.Labels, err)
		}
	})

	t.Run("does not delete a different function's service", func(t *testing.T) {
		t.Parallel()
		gpm, kubeClient := gpmForServiceTest(t)

		fnA := fnForService("hello", 1)
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fnA))
		fnB := fnForService("hello", 1)
		fnB.UID = "uid-other"
		require.NoError(t, gpm.ensureFunctionService(t.Context(), fnB))

		require.NoError(t, gpm.deleteFunctionService(t.Context(), fnA))

		_, err := kubeClient.CoreV1().Services("default").Get(t.Context(), functionServiceName(fnB), metav1.GetOptions{})
		assert.NoError(t, err, "a different function's service must survive")
	})
}

// TestFnSvcEnsureKey pins the debounce key shape: (UID, version) so two
// versions of one function never share a debounce window.
func TestFnSvcEnsureKey(t *testing.T) {
	t.Parallel()

	unversioned := fnForService("hello", 1)
	v1 := fnForService("hello", 1)
	v1.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v1"}
	v2 := fnForService("hello", 1)
	v2.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v2"}

	assert.Equal(t, fnSvcKey{uid: "uid-1234", namespace: "default", version: ""}, fnSvcEnsureKey(unversioned), "unversioned key has no version")
	assert.NotEqual(t, fnSvcEnsureKey(unversioned), fnSvcEnsureKey(v1))
	assert.NotEqual(t, fnSvcEnsureKey(v1), fnSvcEnsureKey(v2), "different versions of the same function get different keys")
	assert.Equal(t, fnSvcEnsureKey(v1), fnSvcEnsureKey(v1), "the key is deterministic")
}

// TestMaybeEnsureFunctionServiceDebouncePerVersion is the regression test for
// the per-version debounce key: a debounced v1 ensure must never starve v2's
// ensure.
func TestMaybeEnsureFunctionServiceDebouncePerVersion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gpm, kubeClient := gpmForServiceTest(t)
		gpm.functionServicesEnabled = true

		fnV1 := fnForService("hello", 3)
		fnV1.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v1"}
		fnV2 := fnForService("hello", 3)
		fnV2.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v2"}

		live := fnForService("hello", 4)
		gpm.fissionClient = fakefission.NewClientset(live, &fv1.FunctionVersion{
			Name: "hello-v2", Namespace: live.Namespace,
			Spec: fv1.FunctionVersionSpec{
				FunctionName: live.Name, FunctionUID: live.UID, FunctionGeneration: fnV2.Generation,
			},
		})

		// v1's ensure is already inside its 30s debounce window.
		require.NotNil(t, gpm.claimServiceAttempt(fnSvcEnsureKey(fnV1), fnV1.Generation))

		gpm.maybeEnsureFunctionService(fnV2)

		synctest.Wait()
		_, err := kubeClient.CoreV1().Services("default").Get(t.Context(), functionServiceName(fnV2), metav1.GetOptions{})
		require.NoError(t, err, "v2 must be published during v1's debounce window")
		assert.Nil(t, gpm.claimServiceAttempt(fnSvcEnsureKey(fnV1), fnV1.Generation))
	})
}

// TestDeleteFnSvcEnsuredForUID pins the companion sweep: markFuncDeleted only
// knows a UID, but the debounce map now keys on (UID, version), so the sweep
// must find and remove every version's entry for that UID and leave other
// UIDs' entries alone.
func TestDeleteFnSvcEnsuredForUID(t *testing.T) {
	t.Parallel()
	gpm, _ := gpmForServiceTest(t)

	fnV1 := fnForService("hello", 1)
	fnV1.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v1"}
	fnV2 := fnForService("hello", 1)
	fnV2.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v2"}
	other := fnForService("other", 1)
	other.UID = "uid-other"

	require.NotNil(t, gpm.claimServiceAttempt(fnSvcEnsureKey(fnV1), fnV1.Generation))
	require.NotNil(t, gpm.claimServiceAttempt(fnSvcEnsureKey(fnV2), fnV2.Generation))
	require.NotNil(t, gpm.claimServiceAttempt(fnSvcEnsureKey(other), other.Generation))

	gpm.deleteFnSvcEnsuredForUID(fnV1.UID)

	_, ok := gpm.fnSvcEnsured.Load(fnSvcEnsureKey(fnV1))
	assert.False(t, ok, "v1's entry must be removed")
	_, ok = gpm.fnSvcEnsured.Load(fnSvcEnsureKey(fnV2))
	assert.False(t, ok, "v2's entry (same UID) must also be removed")
	_, ok = gpm.fnSvcEnsured.Load(fnSvcEnsureKey(other))
	assert.True(t, ok, "a different UID's entry must survive")
}

func TestSpecializedPodLabels(t *testing.T) {
	t.Parallel()
	gp := &GenericPool{
		env: &fv1.Environment{Name: "env", Namespace: "default", UID: "env-uid"},
	}
	meta := &metav1.ObjectMeta{Name: "fn", Namespace: "default", UID: "uid-1", Generation: 7}

	withGen := gp.snapshot().specializedPodLabels(meta)
	assert.Equal(t, strconv.FormatInt(7, 10), withGen[fv1.FUNCTION_GENERATION])
	_, hasVersion := withGen[fv1.FUNCTION_VERSION]
	assert.False(t, hasVersion, "no version label on metadata means none on the pod")

	// The list/selection path must stay generation-agnostic so RefreshFuncPods
	// still matches pods of every generation.
	listLabels := gp.snapshot().labelsForFunction(meta)
	_, hasGen := listLabels[fv1.FUNCTION_GENERATION]
	assert.False(t, hasGen)

	versionedMeta := &metav1.ObjectMeta{
		Name: "fn", Namespace: "default", UID: "uid-1", Generation: 7,
		Labels: map[string]string{fv1.FUNCTION_VERSION: "fn-v2"},
	}
	versioned := gp.snapshot().specializedPodLabels(versionedMeta)
	assert.Equal(t, "fn-v2", versioned[fv1.FUNCTION_VERSION], "version label from metadata must carry onto the specialized pod")
}

func TestCleanupFunctionVersion(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"retired", "same name reused", "delete retry"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			gpm, kube := gpmForServiceTest(t)
			// Two resource namespaces share the default Function's workload namespace.
			gpm.nsResolver = &utils.NamespaceResolver{FunctionNamespace: "workloads"}
			gpm.fissionClient = fakefission.NewClientset()
			live := fnForService("hello", 3)
			v1 := fnForService("hello", 1)
			v1.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v1"}
			v2 := fnForService("hello", 2)
			v2.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v2"}
			tenant := v1.DeepCopy()
			tenant.Namespace, tenant.UID = "workloads", "another"
			for _, fn := range []*fv1.Function{live, v1, v2, tenant} {
				require.NoError(t, gpm.ensureFunctionService(ctx, fn))
				require.NotNil(t, gpm.claimServiceAttempt(fnSvcEnsureKey(fn), fn.Generation))
			}
			services := kube.CoreV1().Services("workloads")
			foreign := &apiv1.Service{
				Name: "other", Namespace: "workloads",
				Labels: map[string]string{fv1.FUNCTION_NAMESPACE: "default", fv1.FUNCTION_VERSION: "hello-v1", fv1.EXECUTOR_TYPE: string(fv1.ExecutorTypePoolmgr)},
			}
			_, err := services.Create(ctx, foreign, metav1.CreateOptions{})
			require.NoError(t, err)
			cleanup := func() error { return gpm.CleanupFunctionVersion(ctx, v1.Namespace, "hello-v1") }
			switch scenario {
			case "same name reused":
				gpm.fissionClient = fakefission.NewClientset(&fv1.FunctionVersion{Name: "hello-v1", Namespace: v1.Namespace, UID: "new"})
			case "delete retry":
				first := true
				kube.PrependReactor("delete", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
					if first {
						first = false
						return true, nil, assert.AnError
					}
					return false, nil, nil
				})
				require.ErrorIs(t, cleanup(), assert.AnError)
			}
			require.NoError(t, cleanup())
			require.NoError(t, cleanup())
			for _, fn := range []*fv1.Function{live, v1, v2, tenant} {
				_, err := services.Get(ctx, functionServiceName(fn), metav1.GetOptions{})
				_, cached := gpm.fnSvcEnsured.Load(fnSvcEnsureKey(fn))
				if fn == v1 && scenario != "same name reused" {
					assert.True(t, kerrors.IsNotFound(err))
					assert.False(t, cached)
				} else {
					assert.NoError(t, err)
					assert.True(t, cached)
				}
			}
			_, err = services.Get(ctx, foreign.Name, metav1.GetOptions{})
			assert.NoError(t, err)
		})
	}
}

func TestAdoptFunctionServices(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		failedList string
		want       string
	}{
		{name: "older pinned generation", want: "new"},
		{name: "retired version", want: "absent"},
		{name: "recreated function", want: "absent"},
		{name: "different version generation", want: "absent"},
		{name: "unknown function", failedList: "functions", want: "old"},
		{name: "unknown version", failedList: "functionversions", want: "old"},
		{name: "stamp conflict", want: "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			gpm, kube := gpmForServiceTest(t)
			gpm.nsResolver = &utils.NamespaceResolver{FunctionNamespace: "work"}
			gpm.nsResolver.SetTenants(map[string]string{"default": "default"})
			gpm.instanceID = "old"
			fn := fnForService("hello", 1)
			fn.Labels = map[string]string{fv1.FUNCTION_VERSION: "hello-v1"}
			require.NoError(t, gpm.ensureFunctionService(ctx, fn))
			services := kube.CoreV1().Services("work")
			svc, err := services.Get(ctx, functionServiceName(fn), metav1.GetOptions{})
			require.NoError(t, err)
			svc.UID = "listed"
			svc.ResourceVersion = "42"
			_, err = services.Update(ctx, svc, metav1.UpdateOptions{})
			require.NoError(t, err)
			live := fnForService("hello", 3)
			v := &fv1.FunctionVersion{Name: "hello-v1", Namespace: fn.Namespace, Spec: fv1.FunctionVersionSpec{
				FunctionName: fn.Name, FunctionUID: fn.UID, FunctionGeneration: 1,
			}}
			switch tc.name {
			case "recreated function":
				live.UID = "replacement"
			case "retired version":
				v.Name = "hello-v2"
			case "different version generation":
				v.Spec.FunctionGeneration = 2
			case "stamp conflict":
				kube.PrependReactor("update", "services", func(a k8stesting.Action) (bool, runtime.Object, error) {
					// SAFETY: the typed services client sends an update action carrying a *apiv1.Service.
					obj := a.(k8stesting.UpdateAction).GetObject().(*apiv1.Service)
					assert.Equal(t, svc.UID, obj.UID)
					assert.Equal(t, svc.ResourceVersion, obj.ResourceVersion)
					return true, nil, kerrors.NewConflict(apiv1.Resource("services"), svc.Name, assert.AnError)
				})
			}
			core := fakefission.NewClientset(live, v)
			if tc.failedList != "" {
				core.PrependReactor("list", tc.failedList, func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, assert.AnError
				})
			}
			gpm.fissionClient = core
			gpm.instanceID = "new"
			var wg sync.WaitGroup
			gpm.adoptFunctionServices(ctx, &wg)
			wg.Wait()
			gpm.CleanupOldExecutorObjects(ctx)
			got, err := services.Get(ctx, svc.Name, metav1.GetOptions{})
			if tc.want == "absent" {
				require.True(t, kerrors.IsNotFound(err))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])
			assert.Equal(t, svc.Spec.Selector, got.Spec.Selector)
		})
	}
}
