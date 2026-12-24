// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package framework

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestExecutorEnvRestore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		present bool
		value   string
	}{
		{name: "absent"},
		{name: "empty", present: true},
		{name: "quantity", present: true, value: "32Mi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &Framework{}
			dep := &appsv1.Deployment{}
			dep.Name = executorDeploymentName
			dep.Namespace = f.FissionNamespace()
			dep.Spec.Strategy.Type = appsv1.RollingUpdateDeploymentStrategyType
			env := []corev1.EnvVar{{Name: "OTHER", Value: "preserve"}}
			const key = "FETCHER_MINMEM"
			if tc.present {
				env = append(env, corev1.EnvVar{Name: key, Value: tc.value})
			}
			dep.Spec.Template.Spec.Containers = []corev1.Container{{Name: executorContainerName, Env: env}}
			dep.Status = appsv1.DeploymentStatus{Replicas: 1, AvailableReplicas: 1, UpdatedReplicas: 1}
			f.kubeClient = fake.NewClientset(dep)
			_, restore := f.SetExecutorEnv(t, t.Context(), key, "17Mi")
			restore()
			got, err := f.kubeClient.AppsV1().Deployments(dep.Namespace).Get(t.Context(), dep.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, dep.Spec.Strategy, got.Spec.Strategy)
			assert.ElementsMatch(t, env, got.Spec.Template.Spec.Containers[0].Env)
		})
	}
}
