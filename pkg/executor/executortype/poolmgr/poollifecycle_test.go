// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils"
)

func lifecycleManager(t *testing.T, env *fv1.Environment) *GenericPoolManager {
	t.Helper()
	gpm := newReaperGpm(t)
	gpm.nsResolver = &utils.NamespaceResolver{}
	gpm.crClient = crfake.NewClientBuilder().WithScheme(scheme()).WithObjects(env).Build()
	gpm.poolPodC.InjectGpm(gpm)
	done := make(chan struct{})
	go func() {
		defer close(done)
		gpm.service()
	}()
	t.Cleanup(func() {
		close(gpm.requestChannel)
		<-done
		for _, p := range gpm.pools {
			p.readyPodQueue.ShutDown()
			p.cancelPoolCtx()
		}
		gpm.poolPodC.spCleanupPodQueue.ShutDown()
	})
	return gpm
}

func TestPoolLifecycle(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"zero", "disable", "image before plain", "delete"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			env := newTestEnv()
			env.UID, env.ResourceVersion = "env", "1"
			env.Spec.Version, env.Spec.Poolsize = 3, 1
			if scenario == "zero" {
				env.Spec.Poolsize = 0
			}
			gpm := lifecycleManager(t, env)
			fn := &fv1.Function{Name: "fn", Namespace: env.Namespace, UID: "fn"}
			fn.Spec.Environment = fv1.EnvironmentReference{Name: env.Name, Namespace: env.Namespace}
			old, err := gpm.getFunctionEnv(ctx, fn)
			require.NoError(t, err)
			if scenario == "image before plain" {
				oci := &ociPoolSpec{archive: &fv1.OCIArchive{Image: "reg.example/pkg:v1"}}
				image, _, err := gpm.getPool(&request{ctx: ctx, env: old, oci: oci, verifyEnv: true})
				require.NoError(t, err)
				next := env.DeepCopy()
				next.Spec.Runtime.Image = "runtime:next"
				require.NoError(t, gpm.crClient.Update(ctx, next))
				require.NoError(t, gpm.reconcileEnvPool(ctx, next))
				assert.Equal(t, next.Spec.Runtime.Image, image.snapshot().environment.Spec.Runtime.Image)
				current, err := gpm.getFunctionEnv(ctx, fn)
				require.NoError(t, err)
				assert.Equal(t, next.ResourceVersion, current.ResourceVersion)
				_, _, err = gpm.getPool(&request{ctx: ctx, env: old, oci: oci, verifyEnv: true})
				assert.ErrorContains(t, err, "changed during pool lookup")
				return
			}
			require.NoError(t, gpm.reconcileEnvPool(ctx, env))
			switch scenario {
			case "zero":
				require.NoError(t, gpm.reconcileEnvPool(ctx, env))
				_, _, err = gpm.getPool(&request{ctx: ctx, env: old, verifyEnv: true, oci: &ociPoolSpec{archive: &fv1.OCIArchive{Image: "reg.example/pkg:v1"}}})
				assert.ErrorContains(t, err, "pool size zero")
			case "disable":
				next := env.DeepCopy()
				next.Spec.Poolsize = 0
				require.NoError(t, gpm.crClient.Update(ctx, next))
				require.NoError(t, gpm.reconcileEnvPool(ctx, next))
				current, err := gpm.getFunctionEnv(ctx, fn)
				require.NoError(t, err)
				assert.Zero(t, current.Spec.Poolsize)
			case "delete":
				require.NoError(t, gpm.crClient.Delete(ctx, env))
				gpm.cleanupEnvPool(ctx, env)
				_, err := gpm.getFunctionEnv(ctx, fn)
				assert.True(t, apierrors.IsNotFound(err), "a deleted Environment must not survive in the function cache")
			}
			_, _, err = gpm.getPool(&request{ctx: ctx, env: old, verifyEnv: true})
			require.Error(t, err, "a delayed cold start must not create a pool")
			pools, err := gpm.getEnvPools(ctx, env)
			require.NoError(t, err)
			assert.Empty(t, pools)
			deployments, err := gpm.kubernetesClient.AppsV1().Deployments(env.Namespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			assert.Len(t, deployments.Items, 0)
		})
	}
}

func TestPoolLifecycleReplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	old := newTestEnv()
	old.ResourceVersion, old.UID = "1", "old"
	next := old.DeepCopy()
	next.ResourceVersion, next.UID = "2", "new"
	gpm := lifecycleManager(t, next)
	require.NoError(t, gpm.reconcileEnvPool(ctx, old))
	require.NoError(t, gpm.reconcileEnvPool(ctx, next))
	gpm.cleanupEnvPool(ctx, old)
	pools, err := gpm.getEnvPools(ctx, old)
	require.NoError(t, err)
	require.Empty(t, pools)
	pools, err = gpm.getEnvPools(ctx, next)
	require.NoError(t, err)
	require.Len(t, pools, 1)
	_, _, err = gpm.getPool(&request{ctx: ctx, env: old, verifyEnv: true})
	require.ErrorContains(t, err, "changed during pool lookup")
	_, created, err := gpm.getPool(&request{ctx: ctx, env: next, verifyEnv: true})
	require.NoError(t, err)
	assert.False(t, created)
}
