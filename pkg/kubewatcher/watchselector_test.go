// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package kubewatcher

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

func TestWatchLabelSelector(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"POD", "SERVICE", "REPLICATIONCONTROLLER", "JOB"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			kc := fake.NewClientset()
			var selectors []labels.Selector
			kc.PrependWatchReactor("*", func(a clienttesting.Action) (bool, watch.Interface, error) {
				// SAFETY: PrependWatchReactor receives only client-go WatchAction values.
				selectors = append(selectors, a.(clienttesting.WatchAction).GetWatchRestrictions().Labels)
				return true, watch.NewRaceFreeFake(), nil
			})
			w := &fv1.KubernetesWatchTrigger{Namespace: "team", Spec: fv1.KubernetesWatchTriggerSpec{
				Type: kind, LabelSelector: map[string]string{"app": "web", "example.org/tier": "edge"},
			}}
			for _, rv := range []string{"", "42"} {
				stream, err := createKubernetesWatch(t.Context(), kc, w, rv)
				require.NoError(t, err)
				stream.Stop()
			}
			require.Len(t, selectors, 2)
			for _, sel := range selectors {
				assert.True(t, sel.Matches(labels.Set{"app": "web", "example.org/tier": "edge", "extra": "ok"}))
				assert.False(t, sel.Matches(labels.Set{"app": "web"}), "missing label must not match")
				assert.False(t, sel.Matches(labels.Set{"app": "other", "example.org/tier": "edge"}), "different label must not match")
			}
			w.Spec.LabelSelector = nil
			stream, err := createKubernetesWatch(t.Context(), kc, w, "")
			require.NoError(t, err)
			stream.Stop()
			require.Len(t, selectors, 3)
			assert.True(t, selectors[2].Empty())
			w.Spec.LabelSelector = map[string]string{"app": "bad,value"}
			_, err = createKubernetesWatch(t.Context(), kc, w, "")
			require.ErrorContains(t, err, "invalid watch label selector")
			assert.Len(t, selectors, 3, "invalid selectors must fail before opening a watch")
		})
	}
}
