// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package framework

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
)

func TestExecutorPodDuringRestore(t *testing.T) {
	t.Parallel()
	now := metav1.Now()
	sel := map[string]string{"svc": "executor"}
	svc := &corev1.Service{Spec: corev1.ServiceSpec{
		Selector: sel,
		Ports:    []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(8888)}},
	}}
	old := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "a-old", Namespace: "fission", Labels: sel,
			DeletionTimestamp: &now, Finalizers: []string{"test.example/hold"},
		},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
	next := old.DeepCopy()
	next.Name = "b-new"
	next.DeletionTimestamp = nil
	next.Finalizers = nil
	for _, tc := range []struct {
		name  string
		ready corev1.ConditionStatus
	}{{"replacement pending", corev1.ConditionFalse}, {"replacement ready", corev1.ConditionTrue}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			replacement := next.DeepCopy()
			replacement.Status.Conditions[0].Status = tc.ready
			f := executorForward{client: fake.NewClientset(old.DeepCopy(), replacement), namespace: "fission"}
			name, port, err := f.executorPod(t.Context(), svc)
			if tc.ready != corev1.ConditionTrue {
				require.Error(t, err)
				assert.Empty(t, name)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, next.Name, name)
			assert.Equal(t, intstr.FromInt32(8888), port)
		})
	}
}
