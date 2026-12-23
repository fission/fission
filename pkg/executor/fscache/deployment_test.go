// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestHasReadyDeployment(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"healthy", "service deleting", "deployment deleting", "missing service", "missing deployment", "empty address", "HPA only"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			svc := &apiv1.Service{Name: "fn", Namespace: "team", UID: "service"}
			dep := &appsv1.Deployment{Name: "fn", Namespace: "team", UID: "deployment"}
			dep.Status.AvailableReplicas = 1
			entry := &FuncSvc{Address: "fn.team", KubernetesObjects: []apiv1.ObjectReference{
				{Kind: "Service", Namespace: svc.Namespace, Name: svc.Name, UID: svc.UID},
				{Kind: "Deployment", Namespace: dep.Namespace, Name: dep.Name, UID: dep.UID},
				{Kind: "HorizontalPodAutoscaler", Name: dep.Name, Namespace: dep.Namespace},
			}}
			now := metav1.Now()
			switch change {
			case "service deleting":
				svc.DeletionTimestamp = &now
				svc.Finalizers = []string{"example.org/test"}
			case "deployment deleting":
				dep.DeletionTimestamp = &now
				dep.Finalizers = []string{"example.org/test"}
			case "missing service":
				entry.KubernetesObjects = entry.KubernetesObjects[1:]
			case "missing deployment":
				entry.KubernetesObjects = entry.KubernetesObjects[:1]
			case "empty address":
				entry.Address = ""
			case "HPA only":
				entry.KubernetesObjects = entry.KubernetesObjects[2:]
			}
			reader := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(svc, dep).Build()
			assert.Equal(t, change == "healthy", entry.HasReadyDeployment(t.Context(), reader, logr.Discard()))
		})
	}
}
