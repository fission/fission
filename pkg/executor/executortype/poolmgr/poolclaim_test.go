// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestPoolClaim(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"C1SingleClaim", "C2SameIncarnation"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			warm := &apiv1.Pod{
				Name: "warm", Namespace: "default", UID: "first", ResourceVersion: "1",
				Labels: map[string]string{"managed": "true"},
				Status: apiv1.PodStatus{Phase: apiv1.PodRunning, PodIP: "10.0.0.1",
					ContainerStatuses: []apiv1.ContainerStatus{{Ready: true}}},
			}
			fallback := warm.DeepCopy()
			fallback.Name, fallback.UID, fallback.ResourceVersion = "fallback", "other", "3"
			current := warm.DeepCopy()
			current.ResourceVersion = "2"
			if scenario == "C1SingleClaim" {
				current.Labels["managed"] = "false"
				current.Labels["owner"] = "another"
			} else {
				current.UID = "replacement"
			}
			client := k8sfake.NewSimpleClientset(current, fallback)
			// The fake patch tracker lacks the API server's version check.
			client.PrependReactor("patch", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
				patch := a.(k8stesting.PatchAction)
				var obj metav1.PartialObjectMetadata
				if err := json.Unmarshal(patch.GetPatch(), &obj); err != nil {
					return true, nil, err
				}
				if patch.GetName() == current.Name && obj.ResourceVersion != "" && obj.ResourceVersion != current.ResourceVersion {
					return true, nil, apierrors.NewConflict(apiv1.Resource("pods"), current.Name, fmt.Errorf("stale pod"))
				}
				return false, nil, nil
			})
			q := newReadyPodQueue("")
			defer q.ShutDown()
			q.AddAfter("default/warm", 0)
			q.AddAfter("default/fallback", 0)
			gp := &GenericPool{logger: logr.Discard(), env: newTestEnv(), kubernetesClient: client,
				crClient: crClientK8s(warm, fallback), readyPodQueue: q, podReadyTimeout: time.Second}
			key, chosen, err := gp.snapshot().choosePod(t.Context(), map[string]string{"managed": "false", "owner": "ours"})
			require.NoError(t, err)
			q.Done(key)
			require.Equal(t, fallback.UID, chosen.UID)
			untouched, err := client.CoreV1().Pods(current.Namespace).Get(t.Context(), current.Name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, current.Labels, untouched.Labels)
		})
	}
}
