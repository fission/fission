// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package newdeploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	fetcherConfig "github.com/fission/fission/pkg/fetcher/config"
	fClient "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/loggerfactory"
	"github.com/fission/fission/pkg/utils/uuid"
)

const (
	defaultNamespace  string = "default"
	functionNamespace string = "fission-function"
	builderNamespace  string = "fission-builder"
	envName           string = "newdeploy-test-env"
	functionName      string = "newdeploy-test-func"
	configmapName     string = "newdeploy-test-configmap"
)

func TestRefreshFuncPods(t *testing.T) {
	os.Setenv("DEBUG_ENV", "true")
	mgr := &errgroup.Group{}
	t.Cleanup(func() { _ = mgr.Wait() })
	logger := loggerfactory.GetLogger()
	kubernetesClient := fake.NewClientset()
	// Hitting issue https://github.com/kubernetes/kubernetes/issues/126850
	// so using NewSimpleClientset instead of NewClientset here, until that is resolved.
	fissionClient := fClient.NewSimpleClientset() // nolint:staticcheck

	ctx := t.Context()

	fetcherConfig, err := fetcherConfig.MakeFetcherConfig("/userfunc")
	require.NoError(t, err, "Error creating fetcher config")

	executor, err := MakeNewDeploy(ctx, logger, fissionClient, kubernetesClient, fetcherConfig, "test", nil)
	require.NoError(t, err, "new deploy manager creation failed")

	// SAFETY: MakeNewDeploy returns a *NewDeploy behind the executortype interface.
	ndm := executor.(*NewDeploy)

	nsResolver := utils.NamespaceResolver{
		FunctionNamespace: functionNamespace,
		BuilderNamespace:  builderNamespace,
		DefaultNamespace:  defaultNamespace,
	}
	ndm.nsResolver = &nsResolver

	// Deployment/Service reads now go through the Manager cache (IsValid only,
	// which this test doesn't exercise); createFunction/RefreshFuncPods below use
	// the kubernetesClient directly, so no informer factory is needed here.

	envSpec := &fv1.Environment{
		Name:      envName,
		Namespace: defaultNamespace,
		UID:       "83c82da2-81e9-4ebd-867e-f383e65e603f",
		Spec: fv1.EnvironmentSpec{
			Version: 1,
			Runtime: fv1.Runtime{
				Image: "gcr.io/xyz",
			},
		},
	}

	_, err = fissionClient.CoreV1().Environments(defaultNamespace).Create(ctx, envSpec, metav1.CreateOptions{})
	require.NoError(t, err, "creating environment failed")

	envRes, err := fissionClient.CoreV1().Environments(defaultNamespace).Get(ctx, envName, metav1.GetOptions{})
	require.NoError(t, err, "getting environment failed")
	require.Equal(t, envRes.Name, envName)

	funcSpec := fv1.Function{
		Name:      functionName,
		Namespace: defaultNamespace,
		UID:       uuid.NewUUID(),
		Spec: fv1.FunctionSpec{
			Environment: fv1.EnvironmentReference{
				Name:      envName,
				Namespace: defaultNamespace,
			},
			InvokeStrategy: fv1.InvokeStrategy{
				ExecutionStrategy: fv1.ExecutionStrategy{
					ExecutorType: fv1.ExecutorTypeNewdeploy,
				},
			},
		},
	}
	_, err = fissionClient.CoreV1().Functions(defaultNamespace).Create(ctx, &funcSpec, metav1.CreateOptions{})
	require.NoError(t, err, "creating function failed ")

	funcRes, err := fissionClient.CoreV1().Functions(defaultNamespace).Get(ctx, functionName, metav1.GetOptions{})
	require.NoError(t, err, "Error getting function")
	require.Equal(t, funcRes.Name, functionName)

	// The Function watch is a controller-runtime reconciler now, which needs a
	// Manager and is not running in this unit test. Drive createFunction directly
	// (in a goroutine, as the old informer AddFunc handler did) so the deployment
	// gets created. createFunction then blocks in waitForDeploy (the fake
	// Deployment never reports AvailableReplicas), so give the goroutine its own
	// cancelable context and cancel it once the Deployment exists — which is all
	// this test waits for — so it exits promptly instead of sitting until
	// SpecializationTimeout and logging after the test has moved on.
	createCtx, cancelCreate := context.WithCancel(ctx)
	t.Cleanup(cancelCreate)
	go func() {
		if _, err := ndm.createFunction(createCtx, funcRes); err != nil {
			logger.Error(err, "error creating function in test")
		}
	}()

	ctx2, cancel2 := context.WithCancel(t.Context())
	wait.Until(func() {
		t.Log("Checking for deployment")
		ret, err := kubernetesClient.AppsV1().Deployments(functionNamespace).List(ctx2, metav1.ListOptions{})
		require.NoError(t, err, "Error getting deployment")
		if len(ret.Items) > 0 {
			t.Log("Deployment created", ret.Items[0].Name)
			cancel2()
		}
	}, time.Second*2, ctx2.Done())
	cancelCreate() // deployment exists; stop the createFunction goroutine's waitForDeploy

	err = BuildConfigMap(ctx, kubernetesClient, defaultNamespace, configmapName, map[string]string{
		"test-key": "test-value",
	})
	require.NoError(t, err, "Error building configmap")

	t.Log("Adding configmap to function")
	funcRes.Spec.ConfigMaps = []fv1.ConfigMapReference{
		{
			Name:      configmapName,
			Namespace: defaultNamespace,
		},
	}
	_, err = fissionClient.CoreV1().Functions(defaultNamespace).Update(ctx, funcRes, metav1.UpdateOptions{})
	require.NoError(t, err, "Error updating function")
	funcRes, err = fissionClient.CoreV1().Functions(defaultNamespace).Get(ctx, functionName, metav1.GetOptions{})
	require.NoError(t, err, "Error getting function")
	require.Greater(t, len(funcRes.Spec.ConfigMaps), 0)

	err = ndm.RefreshFuncPods(ctx, logger, *funcRes)
	require.NoError(t, err, "Error refreshing function pods")

	funcLabels := ndm.getDeployLabels(funcRes.ObjectMeta, envRes.ObjectMeta)

	dep, err := kubernetesClient.AppsV1().Deployments(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		LabelSelector: labels.Set(funcLabels).AsSelector().String(),
	})

	require.NoError(t, err, "Error getting deployment")
	require.Equal(t, len(dep.Items), 1)

	cm, err := kubernetesClient.CoreV1().ConfigMaps(defaultNamespace).Get(ctx, configmapName, metav1.GetOptions{})
	require.NoError(t, err, "Error getting configmap")
	require.Equal(t, cm.Name, configmapName)
	updatedDepl := dep.Items[0]
	resourceVersionMatch := false
	require.Equal(t, len(updatedDepl.Spec.Template.Spec.Containers), 2)
	for _, v := range updatedDepl.Spec.Template.Spec.Containers {
		if v.Name == envName {
			require.Greater(t, len(v.Env), 0)
			for _, env := range v.Env {
				if env.Name == fv1.ResourceVersionCount {
					require.Equal(t, env.Value, cm.ResourceVersion)
					resourceVersionMatch = true
				}
			}
		}
	}
	require.True(t, resourceVersionMatch)
}

func FakeResourceVersion() string {
	return fmt.Sprint(time.Now().Nanosecond())[:6]
}

func BuildConfigMap(ctx context.Context, kubernetesClient *fake.Clientset, namespace, name string, data map[string]string) error {
	testConfigMap := apiv1.ConfigMap{
		Kind:            "ConfigMap",
		APIVersion:      "v1",
		Name:            name,
		Namespace:       namespace,
		ResourceVersion: FakeResourceVersion(),
		Data:            data,
	}
	_, err := kubernetesClient.CoreV1().ConfigMaps(namespace).Create(ctx, &testConfigMap, metav1.CreateOptions{})
	return err
}

func TestImageUpdateImplicitEnvironment(t *testing.T) {
	t.Parallel()
	fn := &fv1.Function{Name: "hello", Namespace: "team"}
	fn.Spec.Environment.Name = "go"
	fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeNewdeploy
	fc := fClient.NewClientset(fn)
	deploy := &NewDeploy{logger: loggerfactory.GetLogger(), fissionClient: fc}
	got, err := deploy.getEnvFunctions(t.Context(), &metav1.ObjectMeta{Name: "go", Namespace: "team"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, fn.Name, got[0].Name)
}

func TestEnvironmentListFailure(t *testing.T) {
	t.Parallel()
	fc := fClient.NewClientset()
	listErr := errors.New("list unavailable")
	fc.PrependReactor("list", "functions", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, listErr
	})
	deploy := &NewDeploy{logger: loggerfactory.GetLogger(), fissionClient: fc}
	env := &fv1.Environment{Name: "go", Namespace: "team"}
	env.Spec.Runtime.Image = "registry/go:v2"
	old := env.DeepCopy()
	old.Spec.Runtime.Image = "registry/go:v1"
	_, err := deploy.ReconcileEnvironment(t.Context(), old, env)
	require.ErrorIs(t, err, listErr)
}

func TestEnvironmentRepoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*fv1.Function)
	}{
		{"repoint", func(f *fv1.Function) { f.Spec.Environment.Name = "python" }},
		{"replace", func(f *fv1.Function) { f.UID = "new" }},
		{"delete", func(f *fv1.Function) { now := metav1.Now(); f.DeletionTimestamp = &now }},
		{"switch executor", func(f *fv1.Function) { f.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypePoolmgr }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fn := &fv1.Function{Name: "hello", Namespace: "team", UID: "old"}
			fn.Spec.Environment = fv1.EnvironmentReference{Name: "go", Namespace: "team"}
			fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeNewdeploy
			fc := fClient.NewClientset(fn)
			read := false
			fc.PrependReactor("get", "functions", func(ktesting.Action) (bool, runtime.Object, error) {
				read = true
				live := fn.DeepCopy()
				tc.edit(live)
				return true, live, nil
			})
			deploy := &NewDeploy{logger: loggerfactory.GetLogger(), fissionClient: fc}
			require.NoError(t, deploy.updateEnvFunctions(t.Context(), &fv1.Environment{Name: "go", Namespace: "team"}))
			require.True(t, read)
		})
	}
}

func TestLookupImplicitEnvironment(t *testing.T) {
	t.Parallel()
	env := &fv1.Environment{Name: "go", Namespace: "team", UID: "local"}
	other := &fv1.Environment{Name: "go", Namespace: "default", UID: "other"}
	fc := fClient.NewClientset(env, other)
	deploy := &NewDeploy{fissionClient: fc}
	fn := &fv1.Function{Namespace: "team"}
	fn.Spec.Environment.Name = "go"
	got, err := deploy.functionEnvironment(t.Context(), fn)
	require.NoError(t, err)
	require.Equal(t, env.UID, got.UID)
	require.Empty(t, fn.Spec.Environment.Namespace)
	fn.Spec.Environment.Namespace = "default"
	_, err = deploy.functionEnvironment(t.Context(), fn)
	require.ErrorContains(t, err, "cross-namespace")
	require.Len(t, fc.Actions(), 1)
}
