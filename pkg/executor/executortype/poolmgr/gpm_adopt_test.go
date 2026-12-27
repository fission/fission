// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"fmt"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sTypes "k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/fscache"
	"github.com/fission/fission/pkg/executor/reaper"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/utils"
)

// specializedAdoptPod builds a ready, specialized (managed=false) poolmgr pod
// carrying the labels/annotations adoptSpecializedPods reads to re-register a
// function service into the fsCache after an executor restart. generation, if
// non-empty, is stamped as the fv1.FUNCTION_GENERATION label (set on real pods
// at specialization time — gp_pod.go's specializedPodLabels).
func specializedAdoptPod(name, ns, fnUID, generation string) *apiv1.Pod {
	labels := map[string]string{
		fv1.EXECUTOR_TYPE:         string(fv1.ExecutorTypePoolmgr),
		"managed":                 "false",
		fv1.FUNCTION_NAME:         "fn1",
		fv1.FUNCTION_NAMESPACE:    ns,
		fv1.FUNCTION_UID:          fnUID,
		fv1.ENVIRONMENT_NAME:      "env1",
		fv1.ENVIRONMENT_NAMESPACE: ns,
	}
	if generation != "" {
		labels[fv1.FUNCTION_GENERATION] = generation
	}
	return &apiv1.Pod{
		Name:      name,
		Namespace: ns,
		Labels:    labels,
		Annotations: map[string]string{
			fv1.FUNCTION_RESOURCE_VERSION: "100",
			fv1.ANNOTATION_SVC_HOST:       "10.9.9.9:8888",
		},
		Status: apiv1.PodStatus{
			PodIP:             "10.9.9.9",
			ContainerStatuses: []apiv1.ContainerStatus{{Ready: true}},
		},
	}
}

// runAdopt wires a GenericPoolManager against a fake kubernetesClient seeded
// with pod (and a fake fissionClient seeded with fissionObjs, for the
// missing-generation-label fallback that fetches the live Function), runs
// adoptSpecializedPods to completion, and returns the fsCache it populated.
func runAdopt(t *testing.T, pod *apiv1.Pod, fissionObjs ...runtime.Object) *fscache.FunctionServiceCache {
	t.Helper()
	env := fv1.Environment{Name: "env1", Namespace: pod.Namespace}
	return runAdoptWithEnv(t, pod, env, fissionObjs...).fsCache
}

// runAdoptWithEnv is runAdopt with a caller-supplied Environment (for the
// UID/runtime-hash guards) and the manager returned for stamp assertions.
func runAdoptWithEnv(t *testing.T, pod *apiv1.Pod, env fv1.Environment, fissionObjs ...runtime.Object) *GenericPoolManager {
	t.Helper()
	gpm := &GenericPoolManager{
		logger:           logr.Discard(),
		kubernetesClient: k8sfake.NewSimpleClientset(pod),
		fissionClient:    fissionfake.NewSimpleClientset(fissionObjs...),
		nsResolver:       utils.DefaultNSResolver(),
		instanceID:       "inst-1",
		fsCache:          fscache.MakeFunctionServiceCache(logr.Discard()),
	}
	envMap := map[string]fv1.Environment{pod.Namespace + "/env1": env}
	var wg adoptionPass
	gpm.adoptSpecializedPods(t.Context(), &wg, envMap)
	wg.Wait()
	return gpm
}

// Admission and adoption must use the same (UID, generation) key.
func TestAdoptSpecializedPodsPopulatesGeneration(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "3")
	fsCache := runAdopt(t, pod)

	liveFnMeta := &metav1.ObjectMeta{
		Name:       "fn1",
		Namespace:  "default",
		UID:        "fn-uid-1",
		Generation: 3, // matches the pod's FUNCTION_GENERATION label
	}
	got, err := fsCache.GetFuncSvc(t.Context(), liveFnMeta, 1, 1)
	require.NoError(t, err, "adopted entry must be retrievable via pool lookup keyed on the live Function's Generation")
	require.Equal(t, "10.9.9.9:8888", got.Address)
}

// liveFn builds the live Function object the missing-label fallback fetches.
func liveFn(uid string, generation int64) *fv1.Function {
	return &fv1.Function{
		Name:       "fn1",
		Namespace:  "default",
		UID:        k8sTypes.UID(uid),
		Generation: generation,
	}
}

// TestAdoptSpecializedPodsMissingGenerationFallsBack locks the rolling-upgrade
// posture for a pod specialized by a release predating the
// fv1.FUNCTION_GENERATION label: instead of skipping it (which, once the
// rollout completes and no old-code replica remains, turns the upgrade window
// into a cluster-wide cold-start spike), adoptSpecializedPods adopts it
// against the live Function's CURRENT generation so pool lookup keyed on the
// live Function finds it.
func TestAdoptSpecializedPodsMissingGenerationFallsBack(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "")
	fsCache := runAdopt(t, pod, liveFn("fn-uid-1", 5))

	got, err := fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 5).ObjectMeta, 1, 1)
	require.NoError(t, err, "a label-less pod must be adopted against the live Function's current generation")
	require.Equal(t, "10.9.9.9:8888", got.Address)
}

// TestAdoptSpecializedPodsUnparsableGenerationFallsBack mirrors the
// missing-label case for a label present but not a valid int64 — same
// fallback: adopt against the live Function's current generation rather than
// skipping or adopting with a garbage Generation.
func TestAdoptSpecializedPodsUnparsableGenerationFallsBack(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "not-a-number")
	fsCache := runAdopt(t, pod, liveFn("fn-uid-1", 5))

	got, err := fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 5).ObjectMeta, 1, 1)
	require.NoError(t, err, "an unparsable label must fall back to the live Function's current generation")
	require.Equal(t, "10.9.9.9:8888", got.Address)
}

// TestAdoptSpecializedPodsMissingGenerationNoLiveFunction: when the label is
// absent AND the live Function cannot be fetched (deleted mid-upgrade), the
// fallback has nothing trustworthy to key on — skip, as before.
func TestAdoptSpecializedPodsMissingGenerationNoLiveFunction(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "")
	fsCache := runAdopt(t, pod) // no Function seeded: lookup 404s

	idle, err := fsCache.ListOldForPool(-1, nil)
	require.NoError(t, err)
	require.Empty(t, idle)
}

// TestAdoptSpecializedPodsMissingGenerationUIDMismatch: the fallback guards on
// UID — a pod left over from a deleted-and-recreated function of the same name
// must not be adopted against the NEW Function's generation.
func TestAdoptSpecializedPodsMissingGenerationUIDMismatch(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-old", "")
	fsCache := runAdopt(t, pod, liveFn("fn-uid-new", 5))

	idle, err := fsCache.ListOldForPool(-1, nil)
	require.NoError(t, err)
	require.Empty(t, idle)
}

// podAfterAdopt reads the pod back from the fake clientset so tests can assert
// on the stamp (the executorInstanceId annotation) independently of the cache.
func podAfterAdopt(t *testing.T, gpm *GenericPoolManager, ns, name string) *apiv1.Pod {
	t.Helper()
	pod, err := gpm.kubernetesClient.CoreV1().Pods(ns).Get(t.Context(), name, metav1.GetOptions{})
	require.NoError(t, err)
	return pod
}

// TestAdoptActiveNotReadyPod pins the readiness-hole fix: a pod that is merely
// not-Ready during the adopt window (a probe blip) must still be adopted —
// stamped AND registered. The fsCache entry is what gives the idle reaper
// ownership, and IsValid gates every hand-out on live readiness anyway.
// Skipping it here meant the post-adopt cleanup deleted a healthy warm pod
// because of a 1-second probe blip.
func TestAdoptActiveNotReadyPod(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "3")
	pod.Status.ContainerStatuses = []apiv1.ContainerStatus{{Ready: false}}
	pod.Status.Phase = apiv1.PodRunning

	gpm := runAdoptWithEnv(t, pod, fv1.Environment{Name: "env1", Namespace: "default"})

	after := podAfterAdopt(t, gpm, "default", "fn1-pod")
	require.Equal(t, "inst-1", after.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL],
		"an active-but-not-ready pod must be claimed, or the post-adopt reaper kills it")
	_, err := gpm.fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 3).ObjectMeta, 1, 1)
	require.NoError(t, err, "the entry is what gives the idle reaper ownership of the pod")
}

// TestAdoptSkipsTerminalPod: Succeeded/Failed pods are inert; adopting them
// would register dead addresses.
func TestAdoptSkipsTerminalPod(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "3")
	pod.Status.Phase = apiv1.PodSucceeded

	gpm := runAdoptWithEnv(t, pod, fv1.Environment{Name: "env1", Namespace: "default"})

	after := podAfterAdopt(t, gpm, "default", "fn1-pod")
	require.Empty(t, after.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL], "a terminal pod must not be claimed")
	_, err := gpm.fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 3).ObjectMeta, 1, 1)
	require.Error(t, err)
}

// TestAdoptHalfSpecializedPodNotStamped pins the stamp-after-checks fix: a pod
// killed mid-specialization (no ANNOTATION_SVC_HOST yet) must be left
// UNSTAMPED so the post-adopt cleanup recycles it. Stamping first and then
// failing the checks minted pods that were protected from cleanup but
// invisible to the reaper — leaked until a human noticed.
func TestAdoptHalfSpecializedPodNotStamped(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "3")
	delete(pod.Annotations, fv1.ANNOTATION_SVC_HOST)

	gpm := runAdoptWithEnv(t, pod, fv1.Environment{Name: "env1", Namespace: "default"})

	after := podAfterAdopt(t, gpm, "default", "fn1-pod")
	require.Empty(t, after.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL],
		"a pod that fails adoption must stay unstamped — unstamped is what lets cleanup recycle it")
	_, err := gpm.fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 3).ObjectMeta, 1, 1)
	require.Error(t, err)
}

// TestAdoptSkipsStaleEnvRuntime: the env's runtime changed while the executor
// was down — this pod's runtime predates it and must be recycled, not adopted.
func TestAdoptSkipsStaleEnvRuntime(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "3")
	env := fv1.Environment{
		Name: "env1", Namespace: "default",
		Spec: fv1.EnvironmentSpec{Runtime: fv1.Runtime{Image: "img:v2"}},
	}
	// The pod was born under a DIFFERENT runtime revision of the same env.
	pod.Labels[fv1.ENVIRONMENT_RUNTIME_HASH] = envRuntimeHash(&fv1.Environment{
		Name: "env1", Namespace: "default",
		Spec: fv1.EnvironmentSpec{Runtime: fv1.Runtime{Image: "img:v1"}},
	})
	gpm := runAdoptWithEnv(t, pod, env)

	after := podAfterAdopt(t, gpm, "default", "fn1-pod")
	require.Empty(t, after.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL],
		"a stale-runtime pod must be left for the cleanup pass")
	_, err := gpm.fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 3).ObjectMeta, 1, 1)
	require.Error(t, err)
}

// TestAdoptSkipsRecreatedEnv: same name, different UID — the environment was
// deleted and recreated while the executor was down. Adopting would register a
// pod running the OLD environment's runtime against the new CR.
func TestAdoptSkipsRecreatedEnv(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "3")
	pod.Labels[fv1.ENVIRONMENT_UID] = "old-env-uid"

	env := fv1.Environment{Name: "env1", Namespace: "default", UID: "new-env-uid"}
	gpm := runAdoptWithEnv(t, pod, env)

	after := podAfterAdopt(t, gpm, "default", "fn1-pod")
	require.Empty(t, after.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])
	_, err := gpm.fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 3).ObjectMeta, 1, 1)
	require.Error(t, err)
}

// TestAdoptMatchingEnvRuntime: the positive control for the two guards —
// matching UID and runtime hash adopt exactly as before.
func TestAdoptMatchingEnvRuntime(t *testing.T) {
	pod := specializedAdoptPod("fn1-pod", "default", "fn-uid-1", "3")
	env := fv1.Environment{
		Name: "env1", Namespace: "default", UID: "env-uid-1",
		Spec: fv1.EnvironmentSpec{Runtime: fv1.Runtime{Image: "img:v2"}},
	}
	pod.Labels[fv1.ENVIRONMENT_UID] = "env-uid-1"
	pod.Labels[fv1.ENVIRONMENT_RUNTIME_HASH] = envRuntimeHash(&env)

	gpm := runAdoptWithEnv(t, pod, env)

	after := podAfterAdopt(t, gpm, "default", "fn1-pod")
	require.Equal(t, "inst-1", after.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])
	_, err := gpm.fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 3).ObjectMeta, 1, 1)
	require.NoError(t, err)
}

func TestD1ClaimedPodsReachable(t *testing.T) {
	t.Parallel()
	first := specializedAdoptPod("first", "default", "fn-uid-1", "3")
	second := specializedAdoptPod("second", "default", "fn-uid-1", "3")
	second.Status.PodIP = "10.9.9.10"
	second.Annotations[fv1.ANNOTATION_SVC_HOST] = "10.9.9.10:8888"
	gpm := &GenericPoolManager{
		logger:           logr.Discard(),
		kubernetesClient: k8sfake.NewSimpleClientset(first, second),
		nsResolver:       utils.DefaultNSResolver(),
		instanceID:       "inst-1",
		fsCache:          fscache.MakeFunctionServiceCache(logr.Discard()),
	}
	envs := map[string]fv1.Environment{"default/env1": {Name: "env1", Namespace: "default"}}
	adopt := func() {
		var wg adoptionPass
		gpm.adoptSpecializedPods(t.Context(), &wg, envs)
		wg.Wait()
	}
	adopt()
	for _, pod := range []*apiv1.Pod{first, second} {
		claimed := podAfterAdopt(t, gpm, pod.Namespace, pod.Name)
		require.Equal(t, gpm.instanceID, claimed.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])
	}
	idle, err := gpm.fsCache.ListOldForPool(-1, nil)
	require.NoError(t, err)
	require.Len(t, idle, 2, "the pool reaper must own both claimed pods")
	fn := liveFn("fn-uid-1", 3)
	a, err := gpm.fsCache.GetFuncSvc(t.Context(), &fn.ObjectMeta, 1, 2)
	require.NoError(t, err)
	adopt()
	b, err := gpm.fsCache.GetFuncSvc(t.Context(), &fn.ObjectMeta, 1, 2)
	require.NoError(t, err)
	require.NotEqual(t, a.Name, b.Name)
	idle, err = gpm.fsCache.ListOldForPool(-1, nil)
	require.NoError(t, err)
	require.Empty(t, idle, "repeated adoption must preserve active requests")
}

func TestD1UnresolvablePodRemainsUnclaimed(t *testing.T) {
	t.Parallel()
	pod := specializedAdoptPod("orphan", "default", "deleted", "")
	gpm := runAdoptWithEnv(t, pod, fv1.Environment{Name: "env1", Namespace: "default"})
	after := podAfterAdopt(t, gpm, pod.Namespace, pod.Name)
	require.Empty(t, after.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])
}

func TestAdoptRetainAndCPU(t *testing.T) {
	t.Parallel()
	pod := specializedAdoptPod("warm", "default", "fn-uid-1", "3")
	pod.Spec.Containers = []apiv1.Container{{Resources: apiv1.ResourceRequirements{
		Limits: apiv1.ResourceList{apiv1.ResourceCPU: resource.MustParse("1")},
	}}}
	fn := liveFn("fn-uid-1", 3)
	fn.Spec.RetainPods = 1
	gpm := &GenericPoolManager{
		logger:           logr.Discard(),
		kubernetesClient: k8sfake.NewSimpleClientset(pod),
		crClient:         crfake.NewClientBuilder().WithScheme(scheme()).WithObjects(fn).Build(),
		nsResolver:       utils.DefaultNSResolver(),
		instanceID:       "inst-1",
		fsCache:          fscache.MakeFunctionServiceCache(logr.Discard()),
	}
	var wg adoptionPass
	gpm.adoptSpecializedPods(t.Context(), &wg, map[string]fv1.Environment{"default/env1": {Name: "env1", Namespace: "default"}})
	wg.Wait()
	idle, err := gpm.fsCache.ListOldForPool(-1, nil)
	require.NoError(t, err)
	require.Empty(t, idle, "the configured retain floor must survive a restart")
	got, err := gpm.fsCache.GetFuncSvc(t.Context(), &fn.ObjectMeta, 1, 1)
	require.NoError(t, err)
	require.Equal(t, int64(850), got.CPULimit.MilliValue())
}

func TestPoolAddressIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, address string
		uid           k8sTypes.UID
		istio, want   bool
	}{
		{"direct", "10.0.0.1:8888", "live", false, true},
		{"missing UID", "10.0.0.1:8888", "", false, false},
		{"IP prefix", "10.0.0.10:8888", "live", false, false},
		{"wrong port", "10.0.0.1:8889", "live", false, false},
		{"recycled IP", "10.0.0.1:8888", "retired", false, false},
		{"Istio", "service.default:8888", "live", true, true},
		{"Istio replacement", "service.default:8888", "retired", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := specializedAdoptPod("warm", "default", "fn", "1")
			pod.UID = "live"
			pod.Status.PodIP = "10.0.0.1"
			gpm := &GenericPoolManager{logger: logr.Discard(), crClient: crClientK8s(pod), enableIstio: tc.istio}
			entry := &fscache.FuncSvc{Address: tc.address, KubernetesObjects: []apiv1.ObjectReference{{
				Kind: "pod", Namespace: pod.Namespace, Name: pod.Name, UID: tc.uid,
			}}}
			require.Equal(t, tc.want, gpm.IsValid(t.Context(), entry))
		})
	}
}

func TestAdoptPodReplacement(t *testing.T) {
	t.Parallel()
	pod := specializedAdoptPod("warm", "default", "fn", "1")
	pod.UID = "listed"
	kc := k8sfake.NewSimpleClientset(pod)
	kc.PrependReactor("patch", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		// The fake does not enforce UID immutability. Verify the patch
		// and simulate the API rejecting a write to the replacement.
		// SAFETY: client-go dispatches only patch actions for pods to this reactor.
		assert.JSONEq(t, fmt.Sprintf(`{"metadata":{"uid":"listed","annotations":{"%s":"new"}}}`,
			fv1.EXECUTOR_INSTANCEID_LABEL), string(a.(k8stesting.PatchAction).GetPatch()))
		return true, nil, apierrors.NewConflict(apiv1.Resource("pods"), pod.Name, assert.AnError)
	})
	gpm := &GenericPoolManager{logger: logr.Discard(), kubernetesClient: kc, nsResolver: utils.DefaultNSResolver(),
		instanceID: "new", fsCache: fscache.MakeFunctionServiceCache(logr.Discard())}
	var wg adoptionPass
	gpm.adoptSpecializedPods(t.Context(), &wg, map[string]fv1.Environment{"default/env1": {Name: "env1", Namespace: "default"}})
	wg.Wait()
	require.NotEmpty(t, kc.Actions())
	require.Equal(t, "patch", kc.Actions()[len(kc.Actions())-1].GetVerb())
	idle, err := gpm.fsCache.ListOldForPool(-1, nil)
	require.NoError(t, err)
	require.Empty(t, idle)
}

func TestAdoptConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		pinned bool
		keep   bool
	}{
		{"unchanged", false, true}, {"pinned unchanged", true, true}, {"rotated", false, false}, {"pinned rotated", true, false},
		{"legacy", false, false}, {"replacement", false, false}, {"deleted", false, false}, {"foreign snapshot", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := specializedAdoptPod("warm", "default", "owner", "3")
			pod.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] = "previous"
			fn := liveFn("owner", 3)
			fn.Spec.Secrets = []fv1.SecretReference{{Namespace: fn.Namespace, Name: "settings"}}
			cache := crfake.NewClientBuilder().WithScheme(scheme())
			secret := &apiv1.Secret{Name: "settings", Namespace: fn.Namespace, UID: "original", ResourceVersion: "rv-a"}
			old := crfake.NewClientBuilder().WithScheme(scheme()).WithObjects(secret.DeepCopy()).Build()
			revision, err := configRevision(t.Context(), old, fn.Namespace, &fn.Spec)
			require.NoError(t, err)
			require.NotEmpty(t, revision)
			pod.Annotations[configRevisionAnnotation] = revision
			switch tc.name {
			case "rotated", "pinned rotated":
				secret.ResourceVersion = "rv-b"
			case "legacy":
				delete(pod.Annotations, configRevisionAnnotation)
			case "replacement":
				secret.UID = "new"
			}
			if tc.name != "deleted" {
				cache.WithObjects(secret)
			}
			if tc.pinned {
				v := &fv1.FunctionVersion{Name: "fn1-v1", Namespace: fn.Namespace, Labels: map[string]string{fv1.VersionFunctionUIDLabel: string(fn.UID)}}
				v.Spec.FunctionName, v.Spec.FunctionUID, v.Spec.FunctionGeneration = fn.Name, fn.UID, fn.Generation
				v.Spec.Snapshot = fn.Spec
				if tc.name == "foreign snapshot" {
					v.Spec.FunctionUID = "other"
				}
				fn.Spec.Secrets = nil
				fn.Generation++
				cache.WithObjects(v)
			}

			gpm := &GenericPoolManager{logger: logr.Discard(), kubernetesClient: k8sfake.NewSimpleClientset(pod),
				crClient: cache.WithObjects(fn).Build(), nsResolver: utils.DefaultNSResolver(),
				instanceID: "new", fsCache: fscache.MakeFunctionServiceCache(logr.Discard())}
			var wg adoptionPass
			gpm.adoptSpecializedPods(t.Context(), &wg, map[string]fv1.Environment{"default/env1": {Name: "env1", Namespace: "default"}})
			wg.Wait()
			_, cached := gpm.fsCache.PodToFsvc.Load(pod.Name)
			assert.Equal(t, tc.keep, cached)
			require.NoError(t, reaper.CleanupPods(t.Context(), gpm.logger, gpm.kubernetesClient, gpm.instanceID, metav1.ListOptions{}))
			after, err := gpm.kubernetesClient.CoreV1().Pods(pod.Namespace).Get(t.Context(), pod.Name, metav1.GetOptions{})
			if tc.keep {
				require.NoError(t, err)
				assert.Equal(t, "new", after.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])
			} else {
				assert.True(t, apierrors.IsNotFound(err))
			}
		})
	}
}

func TestConfigRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	secret := &apiv1.Secret{Namespace: "default", Name: "settings", ResourceVersion: "a"}
	config := &apiv1.ConfigMap{Namespace: "default", Name: "settings", ResourceVersion: "b"}
	cache := crfake.NewClientBuilder().WithScheme(scheme()).WithObjects(secret, config).Build()
	spec := fv1.FunctionSpec{
		EnvFrom: []apiv1.EnvFromSource{{SecretRef: &apiv1.SecretEnvSource{Name: "settings"}}},
		Env:     []apiv1.EnvVar{{ValueFrom: &apiv1.EnvVarSource{ConfigMapKeyRef: &apiv1.ConfigMapKeySelector{Name: "settings"}}}},
	}
	marker := func() string {
		revision, err := configRevision(ctx, cache, "default", &spec)
		require.NoError(t, err)
		return revision
	}
	before := marker()
	assert.Len(t, before, 64)
	spec.Secrets = []fv1.SecretReference{{Name: "settings", Namespace: "default"}}
	spec.ConfigMaps = []fv1.ConfigMapReference{{Name: "settings", Namespace: "default"}}
	assert.Equal(t, before, marker())
	spec.Env = nil
	spec.EnvFrom = nil
	assert.Equal(t, before, marker())
	spec.ConfigMaps = nil
	assert.NotEqual(t, before, marker())
	spec.Secrets = nil
	assert.Empty(t, marker())
}

func TestPoolAdoptionCompleteness(t *testing.T) {
	for _, tc := range []struct{ name, verb, resource string }{
		{"healthy", "", ""},
		{"missing environment", "", ""},
		{"environment list", "list", "environments"},
		{"image deployment list", "list", "deployments"},
		{"pod list", "list", "pods"},
		{"warm pod stamp", "patch", "pods"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := specializedAdoptPod("warm", "default", "fn-uid", "2")
			pod.UID = "pod-uid"
			pod.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] = "previous"
			if tc.name != "missing environment" {
				pod.Labels["managed"] = "true"
			}
			kube := k8sfake.NewSimpleClientset(pod)
			fc := fissionfake.NewSimpleClientset()
			gpm := &GenericPoolManager{
				logger: logr.Discard(), kubernetesClient: kube, fissionClient: fc,
				nsResolver: utils.DefaultNSResolver(), instanceID: "next",
			}
			fail := func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, context.DeadlineExceeded }
			if tc.resource == "environments" {
				fc.PrependReactor(tc.verb, tc.resource, fail)
			} else if tc.verb != "" {
				kube.PrependReactor(tc.verb, tc.resource, fail)
			}
			err := gpm.AdoptExistingResources(t.Context())
			if tc.verb != "" {
				require.ErrorIs(t, err, context.DeadlineExceeded)
				return
			}
			require.NoError(t, err)
			gpm.CleanupOldExecutorObjects(t.Context())
			current, err := kube.CoreV1().Pods("default").Get(t.Context(), pod.Name, metav1.GetOptions{})
			if tc.name == "missing environment" {
				assert.True(t, apierrors.IsNotFound(err))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "next", current.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])
		})
	}
}

func TestRuntimeIdentityBeforeCleanup(t *testing.T) {
	t.Parallel()
	env := fv1.Environment{Name: "env1", Namespace: "default"}
	original := specializedAdoptPod("warm", "default", "fn-uid-1", "3")
	original.UID = "live"
	original.Status.ContainerStatuses[0].Name = env.Name
	original.Status.ContainerStatuses[0].ContainerID = "containerd://original"
	stampRuntime(original.Annotations, original, &env)
	replaced := original.DeepCopy()
	replaced.Status.ContainerStatuses[0].ContainerID = "containerd://replacement"
	for _, tc := range []struct {
		name string
		pod  *apiv1.Pod
		want bool
	}{
		{"original", original, true},
		{"replacement", replaced, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gpm := runAdoptWithEnv(t, tc.pod.DeepCopy(), env)
			after := podAfterAdopt(t, gpm, tc.pod.Namespace, tc.pod.Name)
			assert.Equal(t, tc.want, after.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] == "inst-1", "claim")
			gpm.crClient = crClientK8s(tc.pod.DeepCopy())
			entry := &fscache.FuncSvc{
				Address:           "10.9.9.9:8888",
				KubernetesObjects: []apiv1.ObjectReference{{Kind: "pod", Namespace: tc.pod.Namespace, Name: tc.pod.Name, UID: tc.pod.UID}},
			}
			assert.Equal(t, tc.want, gpm.IsValid(t.Context(), entry), "direct address")
			gpm.enableIstio = true
			assert.Equal(t, tc.want, gpm.IsValid(t.Context(), entry), "service address")
			_, err := gpm.fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 3).ObjectMeta, 1, 1)
			assert.Equal(t, tc.want, err == nil, "adoption")
		})
	}
	t.Run("restart during claim", func(t *testing.T) {
		t.Parallel()
		kc := k8sfake.NewSimpleClientset(original.DeepCopy())
		kc.PrependReactor("patch", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, replaced.DeepCopy(), nil
		})
		gpm := &GenericPoolManager{
			logger: logr.Discard(), kubernetesClient: kc, nsResolver: utils.DefaultNSResolver(),
			instanceID: "new", fsCache: fscache.MakeFunctionServiceCache(logr.Discard()),
		}
		var wg adoptionPass
		gpm.adoptSpecializedPods(t.Context(), &wg, map[string]fv1.Environment{"default/env1": env})
		wg.Wait()
		require.Equal(t, "patch", kc.Actions()[len(kc.Actions())-1].GetVerb())
		_, err := gpm.fsCache.GetFuncSvc(t.Context(), &liveFn("fn-uid-1", 3).ObjectMeta, 1, 1)
		require.Error(t, err)
	})
}
