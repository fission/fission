// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package common_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"

	"github.com/fission/fission/test/integration/framework"
)

// TestEnvPoolsizeUpdate exercises an in-place Environment spec change for a
// poolmgr environment: it creates a pool-backed function, updates the
// Environment's poolsize, and asserts the function keeps serving.
//
// This guards the executor's shared Environment reconciler
// (pkg/executor/envreconciler), which replaced the per-executor-type Environment
// reconcilers with one dispatcher. The poolsize bump is a spec change that the
// dispatcher must route to the pool manager's ReconcileEnvironment without
// wedging the pool — a regression there would surface as the function no longer
// serving after the update. The reconciler's newdeploy image-propagation branch
// is covered by unit tests (an in-place runtime-image swap needs a second
// interchangeable image that CI does not provide).
func TestEnvPoolsizeUpdate(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	f := framework.Connect(t)
	image := f.Images().RequireNode(t)

	ns := f.NewTestNamespace(t)
	envName := "nodejs-poolup-" + ns.ID
	fnName := "fn-poolup-" + ns.ID

	ns.CreateEnv(t, ctx, framework.EnvOptions{
		Name: envName, Image: image, Poolsize: 1,
		MinCPU: 20, MaxCPU: 100, MinMemory: 128, MaxMemory: 256,
	})

	codePath := framework.WriteTestData(t, "nodejs/hello/hello.js")
	ns.CreateFunction(t, ctx, framework.FunctionOptions{
		Name: fnName, Env: envName, Code: codePath, ExecutorType: "poolmgr",
	})
	ns.CreateRoute(t, ctx, framework.RouteOptions{Function: fnName, URL: "/" + fnName, Method: "GET"})

	body := f.Router(t).GetEventually(t, ctx, "/"+fnName, framework.BodyContains("hello"))
	require.Contains(t, body, "hello")

	// In-place Environment spec change: the shared reconciler must process this
	// Environment update event and re-reconcile the warm pool.
	ns.CLI(t, ctx, "env", "update", "--name", envName, "--poolsize", "3", "--labels", "team=compute")

	// An already specialized pod can keep serving even if Kubernetes
	// rejected the Deployment update because its selector changed.
	deployments := f.KubeClient().AppsV1().Deployments(ns.Name)
	opts := metav1.ListOptions{LabelSelector: fv1.ENVIRONMENT_NAME + "=" + envName}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		list, err := deployments.List(ctx, opts)
		require.NoError(c, err)
		require.Len(c, list.Items, 1)
		d := list.Items[0]
		require.Equal(c, "compute", d.Spec.Template.Labels["team"])
		require.Equal(c, d.Generation, d.Status.ObservedGeneration)
		require.EqualValues(c, 3, d.Status.UpdatedReplicas)
		require.EqualValues(c, 3, d.Status.ReadyReplicas)
	}, time.Minute, time.Second)

	// The function must keep serving after the env reconcile.
	body = f.Router(t).GetEventually(t, ctx, "/"+fnName, framework.BodyContains("hello"))
	require.Contains(t, body, "hello")

	// Zero disables the pool. A subsequent increase must publish a new queue.
	ns.CLI(t, ctx, "env", "update", "--name", envName, "--poolsize", "0")
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		list, err := deployments.List(ctx, opts)
		require.NoError(c, err)
		require.Empty(c, list.Items)
	}, time.Minute, time.Second)
	ns.CLI(t, ctx, "env", "update", "--name", envName, "--poolsize", "1")
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		list, err := deployments.List(ctx, opts)
		require.NoError(c, err)
		require.Len(c, list.Items, 1)
		require.EqualValues(c, 1, list.Items[0].Status.ReadyReplicas)
	}, time.Minute, time.Second)
	f.Router(t).GetEventually(t, ctx, "/"+fnName, framework.BodyContains("hello"))
}
