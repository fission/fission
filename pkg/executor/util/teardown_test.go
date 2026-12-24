// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestTeardownFallback(t *testing.T) {
	t.Parallel()
	selector := labels.Set{"owner": "a"}
	owned := &apiv1.Service{Name: "owned", Namespace: "team", Labels: selector, UID: "first", ResourceVersion: "4"}
	foreign := &apiv1.Service{Name: "foreign", Namespace: "team", Labels: map[string]string{"owner": "b"}, UID: "second", ResourceVersion: "3"}
	dep := &appsv1.Deployment{Name: "uncached", Namespace: "team", Labels: selector, UID: "third", ResourceVersion: "5"}
	client := fake.NewClientset(owned, foreign, dep)
	listErr := errors.New("cannot list services")
	client.PrependReactor("list", "services", func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, listErr })
	err := DeleteFunctionObjects(t.Context(), client, "team", selector.AsSelector(), map[string]struct{}{"owned": {}, "foreign": {}, "gone": {}})
	require.ErrorIs(t, err, listErr)
	var deleted []string
	for _, a := range client.Actions() {
		if action, ok := a.(ktesting.DeleteAction); ok && a.GetVerb() == "delete" {
			deleted = append(deleted, action.GetName())
		}
	}
	assert.ElementsMatch(t, []string{"owned", "uncached"}, deleted)
}

func TestTeardownPreconditions(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"services", "deployments", "horizontalpodautoscalers"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			selector := labels.Set{"owner": "a"}
			meta := metav1.ObjectMeta{Name: "worker", Namespace: "team", UID: "original", ResourceVersion: "9", Labels: selector}
			client := fake.NewClientset(&apiv1.Service{ObjectMeta: meta}, &appsv1.Deployment{ObjectMeta: meta}, &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: meta})
			calls := 0
			client.PrependReactor("delete", kind, func(a ktesting.Action) (bool, runtime.Object, error) {
				calls++
				action, ok := a.(ktesting.DeleteAction)
				require.True(t, ok)
				assert.Equal(t, &metav1.Preconditions{UID: &meta.UID, ResourceVersion: &meta.ResourceVersion}, action.GetDeleteOptions().Preconditions)
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), meta.Name, errors.New("object changed"))
			})
			err := DeleteFunctionObjects(t.Context(), client, "team", selector.AsSelector(), nil)
			require.True(t, apierrors.IsConflict(err), "expected conflict, got %v", err)
			assert.Equal(t, 1, calls, "never retry by name")
		})
	}
}
