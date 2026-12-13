// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils"
)

func TestImageDeploymentAdoption(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"idle", "busy", "attach before", "attach after", "replace", "new owner", "retry"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			gpm := newReaperGpm(t)
			gpm.nsResolver = &utils.NamespaceResolver{}
			gpm.nsResolver.SetTenants(map[string]string{"default": "default"})
			gpm.requestChannel = make(chan *request, 1)
			env := newTestEnv()
			env.Namespace, env.UID, env.ResourceVersion = "default", "env-uid-env", "1"
			oci := &ociPoolSpec{archive: &fv1.OCIArchive{Image: "reg.example/pkg:v1"}}
			hash := ociPoolHash(oci)
			d := &appsv1.Deployment{Name: getPoolName(env, hash), Namespace: env.Namespace, UID: "original", ResourceVersion: "5",
				Labels:      map[string]string{fv1.EXECUTOR_TYPE: string(fv1.ExecutorTypePoolmgr), fv1.ENVIRONMENT_UID: string(env.UID), fv1.POOL_OCI_IMAGE_HASH: hash},
				Annotations: map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: "old"}}
			kube := fake.NewSimpleClientset(d)
			gpm.kubernetesClient = kube
			deps := kube.AppsV1().Deployments(env.Namespace)
			var wg sync.WaitGroup
			gpm.adoptPerImagePoolDeployments(ctx, &wg)
			wg.Wait()
			require.Len(t, gpm.requestChannel, 1)
			req := <-gpm.requestChannel
			require.Equal(t, TRACK_IMAGE_POOL, req.requestType)
			live, err := deps.Get(ctx, d.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, gpm.instanceID, live.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL])

			attach := func() {
				ch := make(chan *response, 1)
				gpm.handleGetPool(&request{ctx: ctx, env: env, oci: oci, responseChannel: ch})
				resp := <-ch
				require.NoError(t, resp.error)
				require.Equal(t, d.UID, resp.pool.deployment.UID)
				t.Cleanup(resp.pool.readyPodQueue.ShutDown)
				t.Cleanup(resp.pool.cancelPoolCtx)
			}
			if scenario == "attach before" {
				attach()
			}
			image := *req.image
			gpm.trackImageDeployment(image)
			if scenario == "attach after" {
				attach()
			}
			if scenario == "attach before" || scenario == "attach after" {
				require.Empty(t, gpm.unattachedImages)
				return
			}
			scan := func() { gpm.handleReapIdlePools(&request{ctx: ctx}) }
			scan()
			require.Contains(t, gpm.unattachedImages, d.UID, "a fresh adoption must get the idle window")
			image.since = time.Now().Add(-time.Hour)
			gpm.unattachedImages[d.UID] = image
			switch scenario {
			case "busy":
				require.NoError(t, gpm.crClient.Create(ctx, poolPod("serving", hash, "false", corev1.PodRunning)))
			case "new owner":
				live.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] = "next"
				_, err = deps.Update(ctx, live, metav1.UpdateOptions{})
				require.NoError(t, err)
			case "replace":
				require.NoError(t, deps.Delete(ctx, d.Name, metav1.DeleteOptions{}))
				live.UID = "other"
				_, err = deps.Create(ctx, live, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			attempts := 0
			kube.PrependReactor("delete", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
				attempts++
				// SAFETY: client-go dispatches only delete actions for deployments to this reactor.
				opts := a.(k8stesting.DeleteAction).GetDeleteOptions()
				require.NotNil(t, opts.Preconditions)
				assert.Equal(t, &d.UID, opts.Preconditions.UID)
				assert.Equal(t, &live.ResourceVersion, opts.Preconditions.ResourceVersion)
				if scenario == "retry" && attempts == 1 {
					return true, nil, errors.New("unavailable")
				}
				return false, nil, nil
			})
			scan()
			if scenario == "retry" {
				require.Contains(t, gpm.unattachedImages, d.UID)
				scan()
				assert.Equal(t, 2, attempts)
			}
			_, err = deps.Get(ctx, d.Name, metav1.GetOptions{})
			if scenario == "idle" || scenario == "retry" {
				require.True(t, apierrors.IsNotFound(err))
			} else {
				require.NoError(t, err)
				assert.Zero(t, attempts)
			}
			_, pending := gpm.unattachedImages[d.UID]
			assert.Equal(t, scenario == "busy", pending)
		})
	}
}

func TestPoolDeploymentTerminating(t *testing.T) {
	t.Parallel()
	gp, kube := deploymentFixture(t)
	d := gp.deployment.DeepCopy()
	d.DeletionTimestamp = new(metav1.Now())
	kube.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, d, nil
	})
	gp.deployment = nil
	require.ErrorContains(t, gp.createPoolDeployment(t.Context(), gp.env), "terminating")
	assert.Nil(t, gp.deployment)
}

func TestImagePoolDeleteRetry(t *testing.T) {
	t.Parallel()
	for _, reattach := range []bool{false, true} {
		name := "retry"
		if reattach {
			name = "reattach"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			gpm := newReaperGpm(t)
			gpm.nsResolver = &utils.NamespaceResolver{}
			oci := &ociPoolSpec{archive: &fv1.OCIArchive{Image: "reg.example/pkg:v1"}}
			key := addTestPool(t, gpm, "env", ociPoolHash(oci), time.Hour)
			pool := gpm.pools[key]
			pool.instanceID = gpm.instanceID
			env := newTestEnv()
			env.UID, env.Namespace, env.ResourceVersion = pool.env.UID, pool.fnNamespace, "10"
			pool.env = env
			d := &appsv1.Deployment{ObjectMeta: pool.genDeploymentMeta(env)}
			d.Namespace, d.UID, d.ResourceVersion = pool.fnNamespace, "original", "5"
			pool.deployment = d
			kube := fake.NewSimpleClientset(d)
			pool.kubernetesClient = kube
			gpm.kubernetesClient = kube
			attempts := 0
			kube.PrependReactor("delete", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				attempts++
				if attempts == 1 {
					return true, nil, errors.New("temporary outage")
				}
				return false, nil, nil
			})
			gpm.handleReapIdlePools(&request{ctx: ctx})
			require.NotContains(t, gpm.pools, key)
			require.Equal(t, 1, attempts)
			require.Contains(t, gpm.unattachedImages, d.UID)
			if reattach {
				ch := make(chan *response, 1)
				gpm.handleGetPool(&request{ctx: ctx, env: env, oci: oci, responseChannel: ch})
				resp := <-ch
				require.NoError(t, resp.error)
				t.Cleanup(resp.pool.readyPodQueue.ShutDown)
				t.Cleanup(resp.pool.cancelPoolCtx)
				assert.NotSame(t, pool.readyPodQueue, resp.pool.readyPodQueue)
			}
			gpm.handleReapIdlePools(&request{ctx: ctx})
			assert.Empty(t, gpm.unattachedImages)
			_, err := kube.AppsV1().Deployments(d.Namespace).Get(ctx, d.Name, metav1.GetOptions{})
			if reattach {
				require.NoError(t, err)
				assert.Equal(t, 1, attempts)
			} else {
				assert.Equal(t, 2, attempts)
				assert.True(t, apierrors.IsNotFound(err))
			}
		})
	}
}
