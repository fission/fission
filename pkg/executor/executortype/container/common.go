// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package container

import (
	apiv1 "k8s.io/api/core/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// getResources returns a private copy so pod customization cannot mutate the function.
func (cn *Container) getResources(fn *fv1.Function) apiv1.ResourceRequirements {
	resources := fn.Spec.Resources.DeepCopy()
	if resources.Requests == nil {
		resources.Requests = apiv1.ResourceList{}
	}
	if resources.Limits == nil {
		resources.Limits = apiv1.ResourceList{}
	}
	return *resources
}
