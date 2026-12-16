// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"errors"

	"github.com/go-logr/logr"
	apiv1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// CreateOrAdoptService ensures the desired Service exists in its namespace.
//
// If a Service with the same name already exists but is not managed by this
// executor instance — its EXECUTOR_INSTANCEID annotation doesn't match, or it
// lacks the RFC-0002 managed-by label (an orphan created before RFC-0002) — it
// is adopted in place by overwriting the managed metadata and the relevant spec
// fields so the EndpointSlice controller mirrors the managed-by label onto its
// slices and the router's label-filtered informer sees them. Otherwise the
// desired Service is created, tolerating a racing AlreadyExists by re-reading
// the winner.
//
// created reports whether the not-found/create path was taken, so the caller
// can emit its own create span event (the newdeploy and container managers use
// different event names). desired must be fully populated by the caller.
//
// Shared by the newdeploy and container managers, whose per-function Service
// adoption logic was otherwise byte-identical.
func CreateOrAdoptService(ctx context.Context, kubeClient kubernetes.Interface, logger logr.Logger, instanceID, namespace string, desired *apiv1.Service) (*apiv1.Service, bool, error) {
	services := kubeClient.CoreV1().Services(namespace)
	svc, err := services.Get(ctx, desired.Name, metav1.GetOptions{})
	createPath := k8serrors.IsNotFound(err)
	if createPath {
		svc, err = services.Create(ctx, desired, metav1.CreateOptions{})
		if err == nil {
			return svc, true, nil
		}
		if k8serrors.IsAlreadyExists(err) {
			// The winner needs the same validation and adoption as an initial hit.
			svc, err = services.Get(ctx, desired.Name, metav1.GetOptions{})
			// A failed read after AlreadyExists gives us no authority to delete the winner.
			if err != nil {
				return nil, false, k8serrors.NewConflict(apiv1.Resource("services"), desired.Name, err)
			}
		}
	}
	if err != nil {
		return nil, false, err
	}
	if svc.DeletionTimestamp != nil {
		return nil, false, k8serrors.NewConflict(apiv1.Resource("services"), svc.Name, errors.New("service is terminating"))
	}
	if svc.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] == instanceID &&
		svc.Labels[fv1.MANAGED_BY_LABEL] == fv1.MANAGED_BY_VALUE {
		return svc, createPath, nil
	}
	svc.Annotations = desired.Annotations
	svc.Labels = desired.Labels
	svc.OwnerReferences = desired.OwnerReferences
	svc.Spec.Ports = desired.Spec.Ports
	svc.Spec.Selector = desired.Spec.Selector
	svc.Spec.Type = desired.Spec.Type
	svc, err = services.Update(ctx, svc, metav1.UpdateOptions{})
	if k8serrors.IsNotFound(err) || (createPath && err != nil) {
		return nil, false, k8serrors.NewConflict(apiv1.Resource("services"), desired.Name, err)
	}
	if err != nil {
		logger.Error(err, "error adopting service", "service", desired.Name, "ns", namespace)
		return nil, false, err
	}
	return svc, createPath, nil
}
