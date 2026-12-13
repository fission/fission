// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package serial_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/test/integration/framework"
)

// TestKubernetesWatchTriggerDynamicTenant changes the cluster-wide tenant set.
// Stage a trigger before onboarding and delete it while watches ignore it.
func TestKubernetesWatchTriggerDynamicTenant(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)

	f := framework.Connect(t)
	if !f.DynamicNamespacesEnabled(t, ctx) {
		t.Skip("requires dynamic tenancy")
	}
	image := f.Images().RequireNode(t)

	ns := f.NewTestNamespaceIn(t, ctx, "watch-replay-"+framework.RandomID())
	envName := "nodejs-kw-" + ns.ID
	fnName := "fn-kw-" + ns.ID
	watchName := "kw-" + ns.ID

	triggers := f.FissionClient().CoreV1().KubernetesWatchTriggers(ns.Name)
	w := &fv1.KubernetesWatchTrigger{Name: watchName, Namespace: ns.Name,
		Spec: fv1.KubernetesWatchTriggerSpec{
			Type: "SERVICE", Namespace: ns.Name,
			FunctionReference: fv1.FunctionReference{Type: fv1.FunctionReferenceTypeFunctionName, Name: fnName},
		},
	}
	_, err := triggers.Create(ctx, w, metav1.CreateOptions{})
	require.NoError(t, err)
	ns.EnableTenant(t, ctx)
	f.WaitForTenantReady(t, ctx, ns.Name)
	waitSubscribed := func() {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			current, err := triggers.Get(ctx, watchName, metav1.GetOptions{})
			require.NoError(c, err)
			assert.True(c, meta.IsStatusConditionTrue(current.Status.Conditions, fv1.KubernetesWatchTriggerConditionSubscribed))
		}, time.Minute, time.Second)
	}
	waitSubscribed()
	ns.DisableTenant(t, ctx)
	f.WaitForTenantOffboarded(t, ctx, ns.Name)
	// Kubernetes does not revoke an already open stream when a binding disappears.
	bindings := f.KubeClient().RbacV1().RoleBindings(ns.Name)
	_, err = bindings.Get(ctx, "fission-kubewatcher-watch", metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "watch binding must be removed on offboarding, got %v", err)
	require.NoError(t, triggers.Delete(ctx, watchName, metav1.DeleteOptions{}))
	ns.EnableTenant(t, ctx)
	f.WaitForTenantReady(t, ctx, ns.Name)

	// Only now create the target so no logs can predate reactivation.
	ns.CreateEnv(t, ctx, framework.EnvOptions{
		Name: envName, Image: image,
		MinCPU: 20, MaxCPU: 100, MinMemory: 128, MaxMemory: 256,
	})
	path := framework.WriteTestData(t, "nodejs/log/log.js")
	ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: fnName, Env: envName, Code: path})
	ns.CreateService(t, ctx, "before-"+ns.ID)
	assertSilent := func(seconds int, message string) {
		t.Helper()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for range seconds {
			<-tick.C
			logs, err := ns.FunctionLogsE(t, ctx, fnName)
			require.NoError(t, err)
			require.NotContains(t, logs, "log test", message)
		}
	}
	assertSilent(15, "deleted watch fired after tenant was re-enabled")

	// The replacement should fire only when the Service enters the selected set.
	w.Spec.LabelSelector = map[string]string{"app": "selected"}
	_, err = triggers.Create(ctx, w, metav1.CreateOptions{})
	require.NoError(t, err)
	waitSubscribed()
	name := "after-" + ns.ID
	ns.CreateService(t, ctx, name)
	assertSilent(10, "unlabelled service triggered a watch")
	services := f.KubeClient().CoreV1().Services(ns.Name)
	svc, err := services.Get(ctx, name, metav1.GetOptions{})
	require.NoError(t, err)
	if svc.Labels == nil {
		svc.Labels = map[string]string{}
	}
	svc.Labels["app"] = "selected"
	_, err = services.Update(ctx, svc, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		logs, err := ns.FunctionLogsE(t, ctx, fnName)
		require.NoError(c, err)
		assert.Contains(c, logs, "log test", "replacement watch must fire")
	}, time.Minute, time.Second)
	require.NoError(t, triggers.Delete(ctx, watchName, metav1.DeleteOptions{}))
}
