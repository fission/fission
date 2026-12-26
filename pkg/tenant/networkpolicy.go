// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package tenant

import (
	"context"
	"fmt"

	networking "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/fission/fission/pkg/specializepolicy"
)

// The chart owns the policy in the primary namespace. Never adopt, edit
// or delete an existing policy. Owner references retire tenant-created
// policies when their FissionTenant is removed.
func (r *TenantReconciler) ensurePolicy(ctx context.Context, ns string, owner metav1.OwnerReference) error {
	if r.policyReader == nil {
		return nil
	}
	if ns == "" || r.policyNamespace == "" {
		return fmt.Errorf("missing specialization policy namespace")
	}
	key := client.ObjectKey{Namespace: ns, Name: specializepolicy.Name}
	var current networking.NetworkPolicy
	err := r.policyReader.Get(ctx, key, &current)
	if apierrors.IsNotFound(err) {
		desired := &networking.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: ns, OwnerReferences: []metav1.OwnerReference{owner}}, Spec: specializepolicy.Spec(r.policyNamespace)}
		if err := r.client.Create(ctx, desired); err != nil {
			return err
		}
		err = r.policyReader.Get(ctx, key, &current)
	}
	if err != nil {
		return err
	}
	if !specializepolicy.Matches(&current, r.policyNamespace) {
		return fmt.Errorf("conflicting specialization policy %s", key)
	}
	return nil
}
