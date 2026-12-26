// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package tenant

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	networking "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/fission/fission/pkg/specializepolicy"
)

func TestTenantPolicy(t *testing.T) {
	t.Parallel()
	c := newFakeClient(t)
	ctx := t.Context()
	r := &TenantReconciler{client: c, policyReader: c, policyNamespace: "control"}
	owner := metav1.OwnerReference{APIVersion: "fission.io/v1", Kind: "FissionTenant", Name: "tenant", UID: "uid"}
	key := client.ObjectKey{Name: specializepolicy.Name, Namespace: "late"}
	for range 2 {
		require.NoError(t, r.ensurePolicy(ctx, key.Namespace, owner))
	}
	var p networking.NetworkPolicy
	require.NoError(t, c.Get(ctx, key, &p))
	assert.Equal(t, []metav1.OwnerReference{owner}, p.OwnerReferences)
	assert.True(t, specializepolicy.Matches(&p, "control"))
	p.OwnerReferences = nil
	p.Spec.Ingress = nil
	require.NoError(t, c.Update(ctx, &p))
	require.ErrorContains(t, r.ensurePolicy(ctx, key.Namespace, owner), "conflicting")
	var preserved networking.NetworkPolicy
	require.NoError(t, c.Get(ctx, key, &preserved))
	assert.Empty(t, preserved.OwnerReferences)
	assert.Empty(t, preserved.Spec.Ingress)
}
