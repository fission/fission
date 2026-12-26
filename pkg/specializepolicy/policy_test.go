// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package specializepolicy

import (
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networking "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestSpecializationPolicy(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "team", Labels: map[string]string{"executorType": "poolmgr"}}}
	for _, tc := range []struct {
		name   string
		change func(*networking.NetworkPolicy)
		valid  bool
	}{
		{"matching", func(*networking.NetworkPolicy) {}, true},
		{"wrong namespace", func(p *networking.NetworkPolicy) { p.Namespace = "foreign" }, false},
		{"different release", func(p *networking.NetworkPolicy) { p.Spec = Spec("other") }, false},
		{"unscoped executor", func(p *networking.NetworkPolicy) { p.Spec.Ingress[0].From[0].NamespaceSelector = nil }, false},
		{"router can reach fetcher", func(p *networking.NetworkPolicy) { p.Spec.Ingress[1].Ports = nil }, false},
		{"wrong pods", func(p *networking.NetworkPolicy) { p.Spec.PodSelector = metav1.LabelSelector{} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := &networking.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: Name, Namespace: "team"}, Spec: Spec("release")}
			tc.change(policy)
			c := fake.NewClientset(policy)
			err := Verify(t.Context(), c.NetworkingV1(), pod, "release")
			if !tc.valid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			extra := &networking.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "team"}}
			np := c.NetworkingV1().NetworkPolicies("team")
			extra, err = np.Create(t.Context(), extra, metav1.CreateOptions{})
			require.NoError(t, err)
			require.NoError(t, Verify(t.Context(), c.NetworkingV1(), pod, "release"))
			extra.Spec.Ingress = []networking.NetworkPolicyIngressRule{{}}
			_, err = np.Update(t.Context(), extra, metav1.UpdateOptions{})
			require.NoError(t, err)
			require.ErrorContains(t, Verify(t.Context(), c.NetworkingV1(), pod, "release"), "additional ingress")
		})
	}
}
