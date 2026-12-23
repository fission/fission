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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/test/integration/framework"
)

// TestTimeTriggerDynamicTenant changes the cluster-wide tenant set.
// Stage a trigger before onboarding and delete it while watches ignore it.
func TestTimeTriggerDynamicTenant(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)

	f := framework.Connect(t)
	if !f.DynamicNamespacesEnabled(t, ctx) {
		t.Skip("requires dynamic tenancy")
	}
	image := f.Images().RequireNode(t)

	ns := f.NewTestNamespaceIn(t, ctx, "timer-replay-"+framework.RandomID())
	envName := "nodejs-tt-" + ns.ID
	fnName := "fn-tt-" + ns.ID
	ttName := "tt-" + ns.ID

	triggers := f.FissionClient().CoreV1().TimeTriggers(ns.Name)
	tt := &fv1.TimeTrigger{Name: ttName, Namespace: ns.Name,
		Spec: fv1.TimeTriggerSpec{
			Cron: "@every 4s", Method: "POST",
			FunctionReference: fv1.FunctionReference{Type: fv1.FunctionReferenceTypeFunctionName, Name: fnName},
		},
	}
	_, err := triggers.Create(ctx, tt, metav1.CreateOptions{})
	require.NoError(t, err)
	ns.EnableTenant(t, ctx)
	f.WaitForTenantReady(t, ctx, ns.Name)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		current, err := triggers.Get(ctx, ttName, metav1.GetOptions{})
		require.NoError(c, err)
		assert.True(c, meta.IsStatusConditionTrue(current.Status.Conditions, fv1.TimeTriggerConditionScheduled))
	}, time.Minute, time.Second)

	ns.DisableTenant(t, ctx)
	f.WaitForTenantOffboarded(t, ctx, ns.Name)
	require.NoError(t, triggers.Delete(ctx, ttName, metav1.DeleteOptions{}))
	ns.EnableTenant(t, ctx)
	f.WaitForTenantReady(t, ctx, ns.Name)

	// Only now create the target so no logs can predate reactivation.
	ns.CreateEnv(t, ctx, framework.EnvOptions{
		Name: envName, Image: image,
		MinCPU: 20, MaxCPU: 100, MinMemory: 128, MaxMemory: 256,
	})
	path := framework.WriteTestData(t, "nodejs/log/log.js")
	ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: fnName, Env: envName, Code: path})
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for range 15 {
		<-tick.C
		logs, err := ns.FunctionLogsE(t, ctx, fnName)
		require.NoError(t, err)
		require.NotContains(t, logs, "log test", "deleted timer fired after tenant was re-enabled")
	}
	// A new schedule with the same name must still work.
	ns.CreateTimeTrigger(t, ctx, framework.TimeTriggerOptions{Name: ttName, Function: fnName, Cron: "@every 4s"})
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		logs, err := ns.FunctionLogsE(t, ctx, fnName)
		require.NoError(c, err)
		assert.Contains(c, logs, "log test", "replacement schedule must fire")
	}, time.Minute, time.Second)
}
