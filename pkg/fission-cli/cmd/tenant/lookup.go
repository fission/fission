// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package tenant

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	typedv1 "github.com/fission/fission/pkg/generated/clientset/versioned/typed/core/v1"
)

// The immutable spec.namespace identifies the onboarded namespace.
// Object names can be unrelated. Never pick a winner by list order.
func lookupTenant(ctx context.Context, tenants typedv1.FissionTenantInterface, namespace string) (*fv1.FissionTenant, error) {
	list, err := tenants.List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("error listing tenants: %w", err)
	}
	var match *fv1.FissionTenant
	for i := range list.Items {
		ft := &list.Items[i]
		if ft.Spec.Namespace != namespace {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("multiple tenants manage namespace %q: %q and %q", namespace, match.Name, ft.Name)
		}
		match = ft
	}
	return match, nil
}
