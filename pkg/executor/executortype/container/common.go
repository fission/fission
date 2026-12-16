// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package container

import (
	"context"
	"errors"

	apiv1 "k8s.io/api/core/v1"
	k8s_err "k8s.io/apimachinery/pkg/api/errors"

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

// cleanupContainer cleans all kubernetes objects related to function
func (cn *Container) cleanupContainer(ctx context.Context, ns string, name string) error {
	var result error

	err := cn.deleteSvc(ctx, ns, name)
	if err != nil && !k8s_err.IsNotFound(err) {
		cn.logger.Error(err, "error deleting service for Container function", "function_name", name,
			"function_namespace", ns)
		result = errors.Join(result, err)
	}

	err = cn.hpaops.DeleteHpa(ctx, ns, name)
	if err != nil && !k8s_err.IsNotFound(err) {
		cn.logger.Error(err, "error deleting HPA for Container function", "function_name", name,
			"function_namespace", ns)
		result = errors.Join(result, err)
	}

	err = cn.deleteDeployment(ctx, ns, name)
	if err != nil && !k8s_err.IsNotFound(err) {
		cn.logger.Error(err, "error deleting deployment for Container function", "function_name", name,
			"function_namespace", ns)
		result = errors.Join(result, err)
	}

	return result
}
