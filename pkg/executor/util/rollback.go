// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"time"

	"github.com/go-logr/logr"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// RollbackCreate removes only objects created by this specialization.
// An empty UID means the worker did not create the object. The autoscaler
// is the last create, so it never needs rollback on a failed step.
func RollbackCreate(ctx context.Context, kube kubernetes.Interface, logger logr.Logger, namespace, name string, serviceUID, deploymentUID types.UID) {
	// A readiness deadline can already have expired when rollback starts.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	report := func(kind string, err error) {
		if err != nil && !k8serrors.IsNotFound(err) && !k8serrors.IsConflict(err) {
			logger.Error(err, "failed to roll back function creation", "kind", kind, "namespace", namespace, "name", name)
		}
	}
	if serviceUID != "" {
		report("Service", kube.CoreV1().Services(namespace).Delete(ctx, name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &serviceUID},
		}))
	}
	if deploymentUID != "" {
		propagation := metav1.DeletePropagationBackground
		report("Deployment", kube.AppsV1().Deployments(namespace).Delete(ctx, name, metav1.DeleteOptions{
			Preconditions:     &metav1.Preconditions{UID: &deploymentUID},
			PropagationPolicy: &propagation,
		}))
	}
}
