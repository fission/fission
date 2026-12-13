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

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

func TestPoolClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ scenario, hash string }{
		{"C1SingleClaim", ""},
		{"C2SameIncarnation", ""},
		{"wrong environment", "image"},
		{"wrong image", "image"},
		{"image in plain queue", ""},
		{"plain in image queue", "image"},
		{"empty hash in plain queue", ""},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv()
			env.UID = "env"
			warm := warmPod("warm", string(env.UID), apiv1.PodRunning, "true")
			warm.UID, warm.ResourceVersion = "first", "1"
			warm.Status.PodIP = "10.0.0.1"
			warm.Status.ContainerStatuses = []apiv1.ContainerStatus{{Ready: true}}
			if tc.hash != "" {
				warm.Labels[fv1.POOL_OCI_IMAGE_HASH] = tc.hash
			}
			fallback := warm.DeepCopy()
			fallback.Name, fallback.UID, fallback.ResourceVersion = "fallback", "other", "3"
			current := warm.DeepCopy()
			switch tc.scenario {
			case "C1SingleClaim":
				current.ResourceVersion = "2"
				current.Labels["managed"] = "false"
				current.Labels["owner"] = "another"
			case "C2SameIncarnation":
				current.ResourceVersion = "2"
				current.UID = "replacement"
			case "wrong environment":
				warm.Labels[fv1.ENVIRONMENT_UID] = "another"
				current = warm.DeepCopy()
			case "wrong image", "image in plain queue":
				warm.Labels[fv1.POOL_OCI_IMAGE_HASH] = "another"
				current = warm.DeepCopy()
			case "empty hash in plain queue":
				warm.Labels[fv1.POOL_OCI_IMAGE_HASH] = ""
				current = warm.DeepCopy()
			case "plain in image queue":
				delete(warm.Labels, fv1.POOL_OCI_IMAGE_HASH)
				current = warm.DeepCopy()
			}
			client := k8sfake.NewSimpleClientset(current, fallback)
			// The fake patch tracker lacks the API server's version check.
			client.PrependReactor("patch", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
				// SAFETY: client-go dispatches only patch actions for pods to this reactor.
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
			gp := &GenericPool{logger: logr.Discard(), env: env, fnNamespace: warm.Namespace, ociImageHash: tc.hash, kubernetesClient: client,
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
