// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package utils

import (
	"math"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
)

func TestDrainLifecycle(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ grace, sleep int64 }{
		{-1, 0}, {0, 0}, {1, 0}, {2, 1}, {3, 2}, {5, 3}, {19, 10}, {20, 10}, {21, 11},
		{90, 80}, {360, 350}, {math.MaxInt64, math.MaxInt64 - 10},
	} {
		t.Run(strconv.FormatInt(tc.grace, 10), func(t *testing.T) {
			t.Parallel()
			lc := DrainLifecycle(tc.grace)
			if tc.sleep == 0 {
				require.Nil(t, lc)
				return
			}
			require.NotNil(t, lc)
			require.NotNil(t, lc.PreStop)
			require.NotNil(t, lc.PreStop.Sleep)
			assert.Nil(t, lc.PreStop.Exec)
			assert.Equal(t, tc.sleep, lc.PreStop.Sleep.Seconds)
		})
	}
}

func TestApplyRuntimeDrain(t *testing.T) {
	t.Parallel()
	existing := &apiv1.Lifecycle{PostStart: &apiv1.LifecycleHandler{Exec: &apiv1.ExecAction{Command: []string{"start"}}}}
	pod := &apiv1.PodSpec{
		TerminationGracePeriodSeconds: new(int64(90)),
		Containers:                    []apiv1.Container{{Name: "other"}, {Name: "runtime", Lifecycle: existing}},
	}
	ApplyRuntimeDrain(pod, "runtime")
	assert.Nil(t, pod.Containers[0].Lifecycle)
	assert.Nil(t, existing.PreStop)
	lc := pod.Containers[1].Lifecycle
	require.NotNil(t, lc)
	assert.Equal(t, existing.PostStart, lc.PostStart)
	require.NotNil(t, lc.PreStop)
	require.NotNil(t, lc.PreStop.Sleep)
	assert.Equal(t, int64(80), lc.PreStop.Sleep.Seconds)

	custom := &apiv1.LifecycleHandler{Exec: &apiv1.ExecAction{Command: []string{"drain"}}}
	lc.PreStop = custom
	ApplyRuntimeDrain(pod, "runtime")
	assert.Same(t, custom, pod.Containers[1].Lifecycle.PreStop)
}
