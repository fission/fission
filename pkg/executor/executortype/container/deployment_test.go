// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package container

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/executor/fscache"
	"github.com/fission/fission/pkg/executor/util"
	hpautils "github.com/fission/fission/pkg/executor/util/hpa"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

func newTestContainer() *Container {
	return &Container{
		logger:                 loggerfactory.GetLogger(),
		kubernetesClient:       fake.NewClientset(),
		runtimeImagePullPolicy: apiv1.PullIfNotPresent,
	}
}

func newTestContainerFunction() *fv1.Function {
	grace := int64(30)
	return &fv1.Function{
		Name: "ctr-fn", Namespace: "default",
		Spec: fv1.FunctionSpec{
			InvokeStrategy: fv1.InvokeStrategy{
				ExecutionStrategy: fv1.ExecutionStrategy{ExecutorType: fv1.ExecutorTypeContainer, MinScale: 1, MaxScale: 3},
			},
			PodSpec: &apiv1.PodSpec{
				TerminationGracePeriodSeconds: &grace,
				Containers: []apiv1.Container{
					{Name: "ctr-fn", Image: "example/app:latest"},
				},
			},
		},
	}
}

func findContainer(pod apiv1.PodSpec, name string) *apiv1.Container {
	for i := range pod.Containers {
		if pod.Containers[i].Name == name {
			return &pod.Containers[i]
		}
	}
	return nil
}

func TestContainerGetDeploymentSpec(t *testing.T) {
	t.Run("builds a deployment from the function pod spec", func(t *testing.T) {
		cn := newTestContainer()
		fn := newTestContainerFunction()
		replicas := int32(1)

		deployment, err := cn.getDeploymentSpec(t.Context(), fn, &replicas, "ctr-fn", "default",
			map[string]string{"app": "ctr"}, map[string]string{"note": "x"})
		require.NoError(t, err)

		assert.Equal(t, "ctr-fn", deployment.Name)
		assert.Equal(t, map[string]string{"app": "ctr"}, deployment.Labels)
		assert.Equal(t, map[string]string{"note": "x"}, deployment.Annotations)
		require.NotNil(t, deployment.Spec.Replicas)
		assert.Equal(t, int32(1), *deployment.Spec.Replicas)
		assert.Equal(t, map[string]string{"app": "ctr"}, deployment.Spec.Selector.MatchLabels)
		require.NotNil(t, deployment.Spec.RevisionHistoryLimit)
		assert.Equal(t, int32(0), *deployment.Spec.RevisionHistoryLimit)
		assert.Equal(t, appsv1.RollingUpdateDeploymentStrategyType, deployment.Spec.Strategy.Type)

		pod := deployment.Spec.Template.Spec
		ctr := findContainer(pod, "ctr-fn")
		require.NotNil(t, ctr, "user container must be present")
		assert.Equal(t, "example/app:latest", ctr.Image)
		assert.Equal(t, apiv1.PullIfNotPresent, ctr.ImagePullPolicy)
		require.NotNil(t, pod.TerminationGracePeriodSeconds)
		assert.Equal(t, int64(30), *pod.TerminationGracePeriodSeconds)
		require.NotNil(t, ctr.Lifecycle)
		require.NotNil(t, ctr.Lifecycle.PreStop)
		require.NotNil(t, ctr.Lifecycle.PreStop.Sleep)
		assert.Equal(t, int64(20), ctr.Lifecycle.PreStop.Sleep.Seconds)
	})

	t.Run("nil targetReplicas falls back to MinScale", func(t *testing.T) {
		cn := newTestContainer()
		fn := newTestContainerFunction()
		fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = 2

		deployment, err := cn.getDeploymentSpec(t.Context(), fn, nil, "ctr-fn", "default", nil, nil)
		require.NoError(t, err)
		require.NotNil(t, deployment.Spec.Replicas)
		assert.Equal(t, int32(2), *deployment.Spec.Replicas)
	})

	t.Run("nil TerminationGracePeriodSeconds falls back to the default", func(t *testing.T) {
		cn := newTestContainer()
		fn := newTestContainerFunction()
		fn.Spec.PodSpec.TerminationGracePeriodSeconds = nil
		replicas := int32(1)

		deployment, err := cn.getDeploymentSpec(t.Context(), fn, &replicas, "ctr-fn", "default", nil, nil)
		require.NoError(t, err)

		pod := deployment.Spec.Template.Spec
		require.NotNil(t, pod.TerminationGracePeriodSeconds)
		assert.Equal(t, int64(6*60), *pod.TerminationGracePeriodSeconds)
	})

	t.Run("nil PodSpec returns an error instead of panicking", func(t *testing.T) {
		cn := newTestContainer()
		fn := newTestContainerFunction()
		fn.Spec.PodSpec = nil
		replicas := int32(1)

		_, err := cn.getDeploymentSpec(t.Context(), fn, &replicas, "ctr-fn", "default", nil, nil)
		require.Error(t, err)
	})

	t.Run("istio disables sidecar injection", func(t *testing.T) {
		cn := newTestContainer()
		cn.useIstio = true
		fn := newTestContainerFunction()
		replicas := int32(1)

		deployment, err := cn.getDeploymentSpec(t.Context(), fn, &replicas, "ctr-fn", "default", nil, nil)
		require.NoError(t, err)
		assert.Equal(t, "false", deployment.Spec.Template.Annotations["sidecar.istio.io/inject"])
	})

	t.Run("owner references are added when enabled", func(t *testing.T) {
		cn := newTestContainer()
		cn.enableOwnerReferences = true
		fn := newTestContainerFunction()
		replicas := int32(1)

		deployment, err := cn.getDeploymentSpec(t.Context(), fn, &replicas, "ctr-fn", "default", nil, nil)
		require.NoError(t, err)
		require.Len(t, deployment.OwnerReferences, 1)
		assert.Equal(t, "Function", deployment.OwnerReferences[0].Kind)
		assert.Equal(t, "ctr-fn", deployment.OwnerReferences[0].Name)
	})
}

// TestContainerFnDeleteCacheMiss verifies that deleting a function whose fsvc
// is absent from the in-memory cache (never specialized, evicted, or executor
// restarted) does not error out — it must fall back to the deterministic
// computed object name and clean up the backing objects instead of leaking
// them.
func TestContainerFnDeleteCacheMiss(t *testing.T) {
	logger := loggerfactory.GetLogger()
	cn := &Container{
		logger:           logger,
		kubernetesClient: fake.NewClientset(),
		fsCache:          fscache.MakeFunctionServiceCache(logger),
		nsResolver:       utils.DefaultNSResolver(),
		hpaops:           hpautils.NewHpaOperations(logger, fake.NewClientset(), "test-instance"),
	}

	fn := newTestContainerFunction()
	fn.UID = "abcdef01-2345-6789-abcd-ef0123456789"

	// fsCache is intentionally left empty so ListByFunctionUID finds nothing.
	require.NoError(t, cn.fnDelete(t.Context(), fn),
		"fnDelete must tolerate a cache miss and clean up by computed name")
}

// TestContainerFnCreateDeletionGuard verifies the authoritative re-read at the
// top of fnCreate refuses to create backing objects for a Function that the
// router presented but which is gone or being deleted in the cluster. Without
// this guard an in-flight create can race the delete teardown and re-create the
// Deployment/Service/HPA after teardown removed them, leaking objects whose
// owning Function CR is already gone.
func TestContainerFnCreateDeletionGuard(t *testing.T) {
	t.Parallel()

	const liveUID = "abcdef01-2345-6789-abcd-ef0123456789"

	tests := []struct {
		name string
		// stored is the Function in the authoritative store (fake
		// fissionClient); nil means the function is absent.
		stored *fv1.Function
	}{
		{
			name:   "function absent from fissionClient",
			stored: nil,
		},
		{
			name: "function present but being deleted",
			stored: func() *fv1.Function {
				fn := newTestContainerFunction()
				fn.UID = liveUID
				fn.DeletionTimestamp = &metav1.Time{Time: time.Now()}
				fn.Finalizers = []string{"fission.io/test"}
				return fn
			}(),
		},
		{
			name: "function present but with a different UID",
			stored: func() *fv1.Function {
				fn := newTestContainerFunction()
				fn.UID = "00000000-0000-0000-0000-000000000000"
				return fn
			}(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logger := loggerfactory.GetLogger()
			kubeClient := fake.NewClientset()
			fissionClient := fissionfake.NewSimpleClientset()
			if tc.stored != nil {
				fissionClient = fissionfake.NewSimpleClientset(tc.stored)
			}
			caaf := &Container{
				logger:           logger,
				kubernetesClient: kubeClient,
				fissionClient:    fissionClient,
				fsCache:          fscache.MakeFunctionServiceCache(logger),
				nsResolver:       utils.DefaultNSResolver(),
				hpaops:           hpautils.NewHpaOperations(logger, kubeClient, "test-instance"),
			}

			// The Function the router presents looks alive (no DeletionTimestamp).
			fn := newTestContainerFunction()
			fn.UID = liveUID

			_, err := caaf.fnCreate(t.Context(), fn)
			require.Error(t, err, "fnCreate must refuse a gone/deleting function")
			assert.True(t, ferror.IsNotFound(err),
				"guard must surface a ferror NotFound, got: %v", err)

			deploys, listErr := kubeClient.AppsV1().Deployments(metav1.NamespaceAll).List(t.Context(), metav1.ListOptions{})
			require.NoError(t, listErr)
			assert.Empty(t, deploys.Items,
				"no Deployment must be created when the function is gone/deleting")
		})
	}
}

// TestContainerFnCreateGuardPass verifies the guard lets a live, matching
// Function proceed past the re-read. We do not stand up a full happy-path
// (running pods); proving the guard passed is enough: fnCreate proceeds to
// create the backing objects and then fails waiting for the deployment to
// become available once the bounded context expires — a DeadlineExceeded
// error, which is not a ferror NotFound.
func TestContainerFnCreateGuardPass(t *testing.T) {
	t.Parallel()

	// A container function needs exactly one container port for the Service to
	// be created, so the create path can proceed past the guard to the
	// deployment wait.
	withPort := func(fn *fv1.Function) *fv1.Function {
		fn.Spec.PodSpec.Containers[0].Ports = []apiv1.ContainerPort{{ContainerPort: 8080}}
		return fn
	}

	live := withPort(newTestContainerFunction())
	live.UID = "abcdef01-2345-6789-abcd-ef0123456789"

	logger := loggerfactory.GetLogger()
	kubeClient := fake.NewClientset()
	caaf := &Container{
		logger:           logger,
		kubernetesClient: kubeClient,
		fissionClient:    fissionfake.NewSimpleClientset(live),
		fsCache:          fscache.MakeFunctionServiceCache(logger),
		nsResolver:       utils.DefaultNSResolver(),
		hpaops:           hpautils.NewHpaOperations(logger, kubeClient, "test-instance"),
	}

	fn := withPort(newTestContainerFunction())
	fn.UID = live.UID

	// Bound the context so the (never-ready, no real pods) deployment wait
	// returns promptly instead of blocking the default specialization timeout.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	_, err := caaf.fnCreate(ctx, fn)
	require.Error(t, err, "expected fnCreate to fail past the guard waiting for the deployment")
	assert.False(t, ferror.IsNotFound(err),
		"guard must have passed; the error should come from the deployment wait, not the guard. got: %v", err)
	// The non-NotFound error proves the guard passed: fnCreate proceeded past
	// the re-read into createOrGetDeployment and only failed at the bounded
	// deployment-readiness wait ("context deadline exceeded").
	assert.ErrorIs(t, err, context.DeadlineExceeded,
		"guard-pass should fail at the deployment wait, got: %v", err)
}

func TestContainerGetResources(t *testing.T) {
	cn := newTestContainer()
	fn := newTestContainerFunction()
	// no resource requests/limits set -> maps initialised, not nil
	res := cn.getResources(fn)
	assert.NotNil(t, res.Requests)
	assert.NotNil(t, res.Limits)
}

// TestContainerScaleFromZeroWaitsForAvailability covers the scale-to-zero race
// reported in #3183. On the scale-from-zero path the deployment status can
// still describe the pod the idle reaper is tearing down, either because it
// was read before the scale request or because the controller has not written
// a status for that request yet. A caller that trusts such a status reports
// success while the Service has no endpoint and the router forwards into it.
func TestContainerScaleFromZeroWaitsForAvailability(t *testing.T) {
	t.Parallel()

	// Generation of the spec after the scale request.
	const generation = 2

	tests := []struct {
		name string
		// status is the deployment status served by the nth read, 1-based.
		status func(read int) appsv1.DeploymentStatus
	}{
		{
			// The copy createOrGetDeployment read before scaling up.
			name: "pre-scale read still counts the terminating pod",
			status: func(read int) appsv1.DeploymentStatus {
				available := int32(0)
				if read == 1 {
					available = 1
				}
				return appsv1.DeploymentStatus{ObservedGeneration: generation, AvailableReplicas: available}
			},
		},
		{
			// Status is written asynchronously by the deployment controller, so
			// every read up to the deadline can still describe the generation
			// before the scale request.
			name: "status has not caught up with the scale request",
			status: func(int) appsv1.DeploymentStatus {
				return appsv1.DeploymentStatus{ObservedGeneration: generation - 1, AvailableReplicas: 1}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fn := newTestContainerFunction()
			fn.Spec.PodSpec.Containers[0].Ports = []apiv1.ContainerPort{{ContainerPort: 8080}}
			fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = 0

			ns := utils.DefaultNSResolver().GetFunctionNS(fn.Namespace)
			zero := int32(0)
			scaledIn := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "ctr-fn",
					Namespace:   ns,
					Generation:  generation,
					Annotations: map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: "test-instance"},
				},
				Spec: appsv1.DeploymentSpec{Replicas: &zero},
			}

			kubeClient := fake.NewClientset(scaledIn)
			var reads int
			kubeClient.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				depl := scaledIn.DeepCopy()
				reads++
				depl.Status = tt.status(reads)
				return true, depl, nil
			})
			// The fake clientset has no built-in scale subresource for deployments.
			kubeClient.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
				if action.GetSubresource() != "scale" {
					return false, nil, nil
				}
				// SAFETY: this reactor is registered for "update" and returns early unless the subresource is scale, so the action is an UpdateAction.
				return true, action.(k8stesting.UpdateAction).GetObject(), nil
			})

			cn := &Container{
				logger:                 loggerfactory.GetLogger(),
				kubernetesClient:       kubeClient,
				instanceID:             "test-instance",
				nsResolver:             utils.DefaultNSResolver(),
				runtimeImagePullPolicy: apiv1.PullIfNotPresent,
			}

			// The deployment never becomes available in the fake cluster, so a
			// correct implementation runs the readiness wait out to this deadline.
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			_, _, err := cn.createOrGetDeployment(ctx, fn, "ctr-fn", map[string]string{"app": "ctr"}, nil, ns)
			require.Error(t, err, "scale-from-zero must not report success while no replica is available")
			assert.ErrorIs(t, err, context.DeadlineExceeded,
				"expected the readiness wait to run to its deadline, got: %v", err)
			assert.ErrorIs(t, err, util.ErrDeploymentWaitTimeout,
				"an existing-deployment wait timeout must not trigger the destroy path")
		})
	}
}

// TestContainerWaitTimeoutClassification covers the branch the caller-context
// tests above cannot reach: the wait's OWN timeout expiring. With a caller
// context that never expires, the readiness wait runs out its
// specializationTimeout window and returns the ErrDeploymentNotAvailable
// sentinel; on an existing deployment that error must be wrapped in
// ErrDeploymentWaitTimeout so destroyOnCreateError leaves the deployment
// standing, while a timeout on the create path stays unwrapped and still
// cleans up the half-created objects. The synctest bubble advances the
// virtual clock through the window instantly.
func TestContainerWaitTimeoutClassification(t *testing.T) {
	// Generation of the spec after the scale request.
	const generation = 2

	t.Run("existing deployment's wait timeout is non-destructive", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fn := newTestContainerFunction()
			fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = 0

			ns := utils.DefaultNSResolver().GetFunctionNS(fn.Namespace)
			zero := int32(0)
			scaledIn := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "ctr-fn",
					Namespace:   ns,
					Generation:  generation,
					Annotations: map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: "test-instance"},
				},
				Spec: appsv1.DeploymentSpec{Replicas: &zero},
			}

			kubeClient := fake.NewClientset(scaledIn)
			// The status never catches up with the scale request, so the wait
			// can only end at its own deadline.
			kubeClient.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				depl := scaledIn.DeepCopy()
				depl.Status = appsv1.DeploymentStatus{ObservedGeneration: generation - 1, AvailableReplicas: 1}
				return true, depl, nil
			})
			// The fake clientset has no built-in scale subresource for deployments.
			kubeClient.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
				if action.GetSubresource() != "scale" {
					return false, nil, nil
				}
				// SAFETY: this reactor is registered for "update" and returns early unless the subresource is scale, so the action is an UpdateAction.
				return true, action.(k8stesting.UpdateAction).GetObject(), nil
			})

			cn := &Container{
				logger:                 loggerfactory.GetLogger(),
				kubernetesClient:       kubeClient,
				instanceID:             "test-instance",
				nsResolver:             utils.DefaultNSResolver(),
				runtimeImagePullPolicy: apiv1.PullIfNotPresent,
			}

			// The caller context carries no deadline: only the wait's own
			// window can end the loop.
			_, _, err := cn.createOrGetDeployment(t.Context(), fn, "ctr-fn", map[string]string{"app": "ctr"}, nil, ns)
			require.Error(t, err)
			assert.ErrorIs(t, err, util.ErrDeploymentNotAvailable,
				"the wait's own timeout must surface the sentinel, not a context error")
			assert.ErrorIs(t, err, util.ErrDeploymentWaitTimeout,
				"an existing-deployment wait timeout must be wrapped for the destroy path")
			assert.False(t, destroyOnCreateError(err),
				"a wait timeout on an existing deployment must not trigger cleanup")
		})
	})

	t.Run("create path's wait timeout stays destructive", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fn := newTestContainerFunction()
			cn := newTestContainer()

			// No pre-existing deployment: createOrGetDeployment creates one,
			// and the readiness wait for it can only end at its own deadline.
			_, _, err := cn.createOrGetDeployment(t.Context(), fn, "ctr-fn", map[string]string{"app": "ctr"}, nil, "default")
			require.Error(t, err)
			assert.ErrorIs(t, err, util.ErrDeploymentNotAvailable,
				"the wait's own timeout must surface the sentinel, not a context error")
			assert.NotErrorIs(t, err, util.ErrDeploymentWaitTimeout,
				"a create-path timeout must stay unwrapped: the objects are half-created")
			assert.True(t, destroyOnCreateError(err),
				"a create-path timeout must still trigger cleanup")
		})
	})
}

func TestAdoptConfigRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mgr := newTestContainer()
	mgr.instanceID = "next"
	fn := newTestContainerFunction()
	fn.UID = "owner"

	fn.Spec.EnvFrom = []apiv1.EnvFromSource{{ConfigMapRef: &apiv1.ConfigMapEnvSource{Name: "settings"}}}
	labels := map[string]string{fv1.FUNCTION_UID: string(fn.UID)}
	annotations := map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: mgr.instanceID}
	cm := &apiv1.ConfigMap{Name: "settings", Namespace: fn.Namespace, ResourceVersion: "revision"}
	mgr.kubernetesClient = fake.NewSimpleClientset(cm)
	desired, err := mgr.getDeploymentSpec(ctx, fn, nil, fn.Name, fn.Namespace, labels, annotations)
	require.NoError(t, err)
	digest := desired.Spec.Template.Annotations[util.ConfigRevisionAnnotation]
	require.NotEmpty(t, digest)

	old := desired.DeepCopy()
	old.Namespace = fn.Namespace
	old.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] = "previous"
	old.Spec.Template.Annotations = map[string]string{"keep": "yes", util.ConfigRevisionAnnotation: "outdated"}
	mgr.kubernetesClient = fake.NewSimpleClientset(cm, old)
	got, _, err := mgr.createOrGetDeployment(ctx, fn, fn.Name, labels, annotations, fn.Namespace)
	require.NoError(t, err)
	assert.Equal(t, digest, got.Spec.Template.Annotations[util.ConfigRevisionAnnotation])
	assert.Equal(t, "yes", got.Spec.Template.Annotations["keep"])
}

func TestContainerResourceIsolation(t *testing.T) {
	t.Parallel()
	fn := newTestContainerFunction()
	fn.Spec.Resources.Requests = apiv1.ResourceList{apiv1.ResourceCPU: resource.MustParse("200m")}
	fn.Spec.Resources.Limits = apiv1.ResourceList{apiv1.ResourceMemory: resource.MustParse("128Mi")}
	before := fn.DeepCopy()
	got := newTestContainer().getResources(fn)
	delete(got.Requests, apiv1.ResourceCPU)
	delete(got.Limits, apiv1.ResourceMemory)
	assert.Equal(t, before.Spec.Resources, fn.Spec.Resources)
}

func TestDeploymentCreateRaceTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		mgr := newTestContainer()
		mgr.instanceID = "executor"
		winner := &appsv1.Deployment{Name: "worker", Namespace: "default", UID: "winner", Annotations: map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: mgr.instanceID}}
		winner.Spec.Replicas = new(int32(1))
		client := fake.NewClientset(winner)
		mgr.kubernetesClient = client
		first := true
		client.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if first {
				first = false
				return true, nil, apierrors.NewNotFound(a.GetResource().GroupResource(), winner.Name)
			}
			return false, nil, nil
		})
		_, createdUID, err := mgr.createOrGetDeployment(t.Context(), newTestContainerFunction(), winner.Name, nil, winner.Annotations, winner.Namespace)
		require.ErrorIs(t, err, util.ErrDeploymentNotAvailable)
		assert.Empty(t, createdUID)
		assert.ErrorIs(t, err, util.ErrDeploymentWaitTimeout)
		assert.False(t, destroyOnCreateError(err), "a losing create must never remove the winner on timeout")
	})
}

func TestCreateRollbackOwnership(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"service read", "deployment create", "readiness timeout"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				mgr := newTestContainer()
				fn := newTestContainerFunction()
				fn.Spec.PodSpec.Containers[0].Ports = []apiv1.ContainerPort{{ContainerPort: 8080}}
				fn.UID = "abcdef01-2345-6789-abcd-ef0123456789"
				mgr.nsResolver = utils.DefaultNSResolver()
				mgr.fissionClient = fissionfake.NewSimpleClientset(fn)
				client := fake.NewClientset()
				mgr.kubernetesClient = client
				mgr.hpaops = hpautils.NewHpaOperations(mgr.logger, client, "executor")
				fail := func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewTimeoutError("API unavailable", 1)
				}
				switch failure {
				case "service read":
					client.PrependReactor("get", "services", fail)
				case "deployment create":
					ns := mgr.nsResolver.GetFunctionNS(fn.Namespace)
					_, err := client.CoreV1().Services(ns).Create(t.Context(), &apiv1.Service{Name: mgr.getObjName(fn), Namespace: ns, UID: "prior"}, metav1.CreateOptions{})
					require.NoError(t, err)
					client.PrependReactor("create", "deployments", fail)
				case "readiness timeout":
					client.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
						action, ok := a.(k8stesting.CreateAction)
						require.True(t, ok)
						obj, ok := action.GetObject().(metav1.Object)
						require.True(t, ok)
						switch a.GetResource().Resource {
						case "services":
							obj.SetUID("created-service")
						case "deployments":
							obj.SetUID("created-deployment")
						}
						return false, nil, nil
					})
				}
				_, err := mgr.fnCreate(t.Context(), fn)
				require.Error(t, err)
				synctest.Wait()
				if failure == "readiness timeout" {
					require.ErrorIs(t, err, util.ErrDeploymentNotAvailable)
				} else {
					require.ErrorContains(t, err, "API unavailable")
				}
				var deleted []string
				for _, a := range client.Actions() {
					if a.GetVerb() != "delete" {
						continue
					}
					kind := a.GetResource().Resource
					deleted = append(deleted, kind)
					action, ok := a.(k8stesting.DeleteAction)
					require.True(t, ok)
					opts := action.GetDeleteOptions()
					if assert.NotNil(t, opts.Preconditions, kind) && assert.NotNil(t, opts.Preconditions.UID, kind) {
						assert.Equal(t, map[string]string{"services": "created-service", "deployments": "created-deployment"}[kind], string(*opts.Preconditions.UID))
					}
				}
				if failure == "readiness timeout" {
					assert.ElementsMatch(t, []string{"services", "deployments"}, deleted)
				} else {
					assert.Empty(t, deleted)
				}
			})
		})
	}
}
