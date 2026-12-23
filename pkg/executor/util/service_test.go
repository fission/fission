// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// desiredService builds the Service a caller would hand to CreateOrAdoptService:
// managed-by label set, instanceID annotation set, a concrete selector/ports.
func desiredService(name, instanceID string) *apiv1.Service {
	return &apiv1.Service{
		Name: name,
		Labels: map[string]string{
			fv1.MANAGED_BY_LABEL: fv1.MANAGED_BY_VALUE,
			"app":                "desired",
		},
		Annotations: map[string]string{
			fv1.EXECUTOR_INSTANCEID_LABEL: instanceID,
		},
		Spec: apiv1.ServiceSpec{
			Selector: map[string]string{"fn": name},
			Type:     apiv1.ServiceTypeClusterIP,
			Ports:    []apiv1.ServicePort{{Name: "http-env", Port: 80}},
		},
	}
}

func TestCreateOrAdoptService(t *testing.T) {
	t.Parallel()
	const ns, name, instanceID = "fission", "fn-svc", "inst-1"

	t.Run("creates when absent", func(t *testing.T) {
		t.Parallel()
		client := fake.NewClientset()
		got, created, err := CreateOrAdoptService(t.Context(), client, logr.Discard(), instanceID, ns, desiredService(name, instanceID))
		require.NoError(t, err)
		assert.True(t, created, "absent service should take the create path")
		require.NotNil(t, got)
		assert.Equal(t, name, got.Name)
		assert.Equal(t, fv1.MANAGED_BY_VALUE, got.Labels[fv1.MANAGED_BY_LABEL])
	})

	t.Run("no drift returns existing untouched", func(t *testing.T) {
		t.Parallel()
		existing := desiredService(name, instanceID) // already managed by this instance
		existing.Namespace = ns
		existing.Labels["sentinel"] = "keep" // adoption would replace Labels wholesale
		client := fake.NewClientset(existing)

		got, created, err := CreateOrAdoptService(t.Context(), client, logr.Discard(), instanceID, ns, desiredService(name, instanceID))
		require.NoError(t, err)
		assert.False(t, created, "an in-sync service must not be (re)created")
		require.NotNil(t, got)
		assert.Equal(t, "keep", got.Labels["sentinel"], "no-drift path must not overwrite the live object")
	})

	t.Run("adopts orphan missing managed-by label", func(t *testing.T) {
		t.Parallel()
		orphan := &apiv1.Service{
			Name: name, Namespace: ns,
			Labels:      map[string]string{"app": "old"}, // no managed-by label -> orphan
			Annotations: map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: instanceID},
			Spec:        apiv1.ServiceSpec{Selector: map[string]string{"fn": "stale"}, Type: apiv1.ServiceTypeClusterIP},
		}
		client := fake.NewClientset(orphan)

		got, created, err := CreateOrAdoptService(t.Context(), client, logr.Discard(), instanceID, ns, desiredService(name, instanceID))
		require.NoError(t, err)
		assert.False(t, created, "adoption is an Update, not a Create")
		require.NotNil(t, got)
		assert.Equal(t, fv1.MANAGED_BY_VALUE, got.Labels[fv1.MANAGED_BY_LABEL], "orphan should gain the managed-by label")
		assert.Equal(t, map[string]string{"fn": name}, got.Spec.Selector, "spec selector should be overwritten from desired")
	})

	t.Run("adopts service owned by a different instance", func(t *testing.T) {
		t.Parallel()
		orphan := desiredService(name, "other-instance") // managed-by set, but foreign instance id
		orphan.Namespace = ns
		orphan.Spec.Selector = map[string]string{"fn": "stale"}
		client := fake.NewClientset(orphan)

		got, created, err := CreateOrAdoptService(t.Context(), client, logr.Discard(), instanceID, ns, desiredService(name, instanceID))
		require.NoError(t, err)
		assert.False(t, created)
		require.NotNil(t, got)
		assert.Equal(t, map[string]string{"fn": name}, got.Spec.Selector, "foreign-instance service should be re-adopted to desired spec")
	})
}

func TestServiceCreationRace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		race, terminating bool
		failure           string
	}{
		{name: "deleting service", terminating: true},
		{name: "deleting winner", race: true, terminating: true},
		{name: "winner needs adoption", race: true},
		{name: "winner read timeout", race: true, failure: "get"},
		{name: "winner adoption timeout", race: true, failure: "update"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := desiredService("worker", "previous")
			svc.Namespace = "team"
			svc.UID = "winner"
			svc.Spec.Selector = map[string]string{"fn": "outdated"}
			if tc.terminating {
				now := metav1.Now()
				svc.DeletionTimestamp = &now
				svc.Finalizers = []string{"example.org/test"}
			}
			client := fake.NewClientset(svc)
			if tc.race {
				if tc.failure != "" {
					client.PrependReactor(tc.failure, "services", func(ktesting.Action) (bool, runtime.Object, error) {
						return true, nil, apierrors.NewTimeoutError("API timeout", 1)
					})
				}
				first := true
				client.PrependReactor("get", "services", func(a ktesting.Action) (bool, runtime.Object, error) {
					if first {
						first = false
						return true, nil, apierrors.NewNotFound(a.GetResource().GroupResource(), svc.Name)
					}
					return false, nil, nil
				})
			}
			want := desiredService(svc.Name, "next")
			got, created, err := CreateOrAdoptService(t.Context(), client, logr.Discard(), "next", svc.Namespace, want)
			if tc.failure != "" {
				require.Error(t, err)
				assert.True(t, apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err), "unsafe cleanup after %s: %v", tc.failure, err)
				assert.ErrorContains(t, err, "API timeout")
				assert.Nil(t, got)
				return
			}
			if tc.terminating {
				assert.True(t, apierrors.IsConflict(err), "expected non-destructive conflict, got %v", err)
				assert.Nil(t, got)
				for _, a := range client.Actions() {
					assert.NotEqual(t, "update", a.GetVerb())
				}
				return
			}
			require.NoError(t, err)
			assert.False(t, created, "a losing worker does not own the Service")
			assert.Equal(t, svc.UID, got.UID)
			assert.Equal(t, want.Spec.Selector, got.Spec.Selector)
			assert.Equal(t, want.Annotations, got.Annotations)
		})
	}
}
