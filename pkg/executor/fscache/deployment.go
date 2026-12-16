// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"context"
	"strings"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/fission/fission/pkg/executor/util"
)

// HasReadyDeployment verifies the backing objects of a container or newdeploy
// entry. A new object can reuse a name while the cache still holds the old UID.
func (svc *FuncSvc) HasReadyDeployment(ctx context.Context, reader client.Reader, logger logr.Logger) bool {
	if svc == nil || strings.TrimSpace(svc.Address) == "" {
		return false
	}
	var foundService, foundDeployment bool
	for _, ref := range svc.KubernetesObjects {
		var obj client.Object
		switch strings.ToLower(ref.Kind) {
		case "service":
			obj = &apiv1.Service{}
			foundService = true
		case "deployment":
			obj = &appsv1.Deployment{}
			foundDeployment = true
		default:
			continue
		}
		key := client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}
		if err := reader.Get(ctx, key, obj); err != nil {
			if !apierrors.IsNotFound(err) {
				logger.Error(err, "error validating cached function resource", "kind", ref.Kind, "object", key)
			}
			return false
		}
		if obj.GetUID() != ref.UID || obj.GetDeletionTimestamp() != nil {
			return false
		}
		if dep, ok := obj.(*appsv1.Deployment); ok && !util.DeploymentAvailable(dep, 1) {
			return false
		}
	}
	return foundService && foundDeployment
}
