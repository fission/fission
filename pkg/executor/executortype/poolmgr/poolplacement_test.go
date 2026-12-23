// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils"
)

func TestPoolPlacement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, resource, dedicated, workload string }{
		{"tenant", "team", "functions", "team"},
		{"tenant without override", "team", "", "team"},
		{"separate workload namespace", "default", "functions", "functions"},
		{"default", "default", "", "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			env := &fv1.Environment{Name: "runtime", Namespace: tc.resource, UID: "env"}
			pod := &corev1.Pod{Name: "worker", Namespace: tc.workload, UID: "pod", Labels: getSpecializedPodLabels(env)}
			other := pod.DeepCopy()
			other.Namespace, other.UID = "unrelated", "other"
			gpm := newReaperGpm(t, pod, other)
			t.Cleanup(gpm.poolPodC.spCleanupPodQueue.ShutDown)
			gpm.nsResolver = &utils.NamespaceResolver{FunctionNamespace: tc.dedicated, BuilderNamespace: "builders", DefaultNamespace: "default"}
			gpm.poolPodC.InjectGpm(gpm)
			gpm.poolPodC.cleanupSpecializedPodsForEnv(ctx, env)
			q := gpm.poolPodC.spCleanupPodQueue
			if assert.Equal(t, 1, q.Len()) {
				key, quit := q.Get()
				require.False(t, quit)
				q.Done(key)
				assert.Equal(t, podCleanupKey{ObjectKey: client.ObjectKeyFromObject(pod), UID: pod.UID}, key)
			}
			fn := &fv1.Function{Name: "hello", Namespace: tc.resource, UID: "fn"}
			fn.Spec.Environment.Name = env.Name
			require.NoError(t, gpm.createIstioServiceForFunction(ctx, fn))
			svcs := gpm.kubernetesClient.CoreV1().Services(tc.workload)
			name := utils.GetFunctionIstioServiceName(fn.Name, fn.Namespace)
			_, err := svcs.Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			require.NoError(t, gpm.deleteIstioServiceForFunction(ctx, fn))
			_, err = svcs.Get(ctx, name, metav1.GetOptions{})
			assert.True(t, apierrors.IsNotFound(err))
		})
	}
}

func TestPoolServiceDeletion(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"istio", "replacement", "headless"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			fn := &fv1.Function{Name: "hello", Namespace: "team", UID: "old"}
			fn.Spec.Environment.Namespace = fn.Namespace
			kube := fake.NewClientset()
			gpm := &GenericPoolManager{kubernetesClient: kube, nsResolver: &utils.NamespaceResolver{}}
			name := utils.GetFunctionIstioServiceName(fn.Name, fn.Namespace)
			if kind == "headless" {
				name = functionServiceName(fn)
				require.NoError(t, gpm.ensureFunctionService(ctx, fn))
			} else {
				require.NoError(t, gpm.createIstioServiceForFunction(ctx, fn))
			}
			svcs := kube.CoreV1().Services(fn.Namespace)
			svc, err := svcs.Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			// The fake does not assign API server identity or revision.
			svc.UID, svc.ResourceVersion = "service", "42"
			if kind == "replacement" {
				svc.Spec.Selector[fv1.FUNCTION_UID] = "new"
			}
			svc, err = svcs.Update(ctx, svc, metav1.UpdateOptions{})
			require.NoError(t, err)
			kube.ClearActions()
			if kind == "headless" {
				err = gpm.deleteFunctionService(ctx, fn)
			} else {
				err = gpm.deleteIstioServiceForFunction(ctx, fn)
			}
			require.NoError(t, err)
			var deletes []metav1.DeleteOptions
			for _, a := range kube.Actions() {
				if deletion, ok := a.(k8stesting.DeleteAction); ok && a.GetVerb() == "delete" {
					deletes = append(deletes, deletion.GetDeleteOptions())
				}
			}
			if kind == "replacement" {
				assert.Empty(t, deletes)
				return
			}
			require.Len(t, deletes, 1)
			require.NotNil(t, deletes[0].Preconditions)
			assert.Equal(t, &svc.UID, deletes[0].Preconditions.UID)
			require.NotEmpty(t, svc.ResourceVersion)
			assert.Equal(t, &svc.ResourceVersion, deletes[0].Preconditions.ResourceVersion)
		})
	}
}
