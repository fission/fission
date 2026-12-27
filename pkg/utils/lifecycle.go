// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package utils

import (
	apiv1 "k8s.io/api/core/v1"
)

// DrainLifecycle leaves time for SIGTERM handling inside the pod deadline.
// Reserve up to ten seconds, keeping at least half of each multi-second
// grace period for connections to drain. A one-second window is too short
// to split. Native sleep works even for distroless containers.
func DrainLifecycle(gracePeriodSeconds int64) *apiv1.Lifecycle {
	if gracePeriodSeconds < 2 {
		return nil
	}
	shutdown := min(gracePeriodSeconds/2, 10)
	return &apiv1.Lifecycle{
		PreStop: &apiv1.LifecycleHandler{
			Sleep: &apiv1.SleepAction{Seconds: gracePeriodSeconds - shutdown},
		},
	}
}

// ApplyRuntimeDrain fills an absent runtime preStop after all pod merges.
// Preserve custom hooks and avoid mutating an informer-owned lifecycle.
func ApplyRuntimeDrain(pod *apiv1.PodSpec, name string) {
	if pod.TerminationGracePeriodSeconds == nil {
		return
	}
	for i := range pod.Containers {
		c := &pod.Containers[i]
		if c.Name != name {
			continue
		}
		if c.Lifecycle != nil && c.Lifecycle.PreStop != nil {
			return
		}
		drain := DrainLifecycle(*pod.TerminationGracePeriodSeconds)
		if drain == nil {
			return
		}
		if c.Lifecycle == nil {
			c.Lifecycle = drain
		} else {
			c.Lifecycle = c.Lifecycle.DeepCopy()
			c.Lifecycle.PreStop = drain.PreStop
		}
		return
	}
}
