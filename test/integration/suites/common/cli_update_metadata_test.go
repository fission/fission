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

	"github.com/fission/fission/test/integration/framework"
)

// TestEnvUpdatePreservesLabels verifies that partial updates preserve
// unrelated labels and resource bounds on the stored Environment.
func TestEnvUpdatePreservesLabels(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	f := framework.Connect(t)
	ns := f.NewTestNamespace(t)

	envName := "env-labels-" + ns.ID
	// The image is only stored on the CR (no pull happens until a function uses
	// the env), so a placeholder keeps this test image-independent and fast.
	ns.CreateEnv(t, ctx, framework.EnvOptions{Name: envName, Image: "fission/python-env", MinCPU: 50, MaxCPU: 250, MinMemory: 64, MaxMemory: 128})
	envs := f.FissionClient().CoreV1().Environments(ns.Name)

	// A --labels update must persist on the CR.
	ns.CLI(t, ctx, "env", "update", "--name", envName, "--labels", "rfc=retry,team=fission")
	env, err := envs.Get(ctx, envName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "retry", env.Labels["rfc"], "env update --labels must persist on the CR")
	assert.Equal(t, "fission", env.Labels["team"], "env update --labels must persist on the CR")

	// A later update that does not mention labels must leave them intact —
	// proving the mutate doesn't clobber metadata it wasn't asked to change.
	ns.CLI(t, ctx, "env", "update", "--name", envName, "--graceperiod", "30", "--mincpu", "100")
	env, err = envs.Get(ctx, envName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "retry", env.Labels["rfc"], "a non-label update must preserve existing labels")
	assert.Equal(t, "fission", env.Labels["team"], "a non-label update must preserve existing labels")
	assert.Equal(t, int64(100), env.Spec.Resources.Requests.Cpu().MilliValue())
	assert.Equal(t, int64(250), env.Spec.Resources.Limits.Cpu().MilliValue())
	assert.Equal(t, int64(64<<20), env.Spec.Resources.Requests.Memory().Value())
	assert.Equal(t, int64(128<<20), env.Spec.Resources.Limits.Memory().Value())
}
