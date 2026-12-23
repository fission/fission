// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package mqtrigger

import (
	"os"
	"path/filepath"
	"testing"

	kedaClient "github.com/kedacore/keda/v2/pkg/generated/clientset/versioned"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

// TestScalerAPI uses the CRDs in the pinned KEDA module's config/crd/bases.
func TestScalerAPI(t *testing.T) {
	dir := os.Getenv("KEDA_CRD_DIR")
	if dir == "" {
		t.Skip("set KEDA_CRD_DIR to the KEDA config/crd/bases directory")
	}
	t.Setenv("KAFKA_IMAGE", "example.invalid/connector:test")
	cluster := &envtest.Environment{
		UseExistingCluster:    ptr.To(false),
		ErrorIfCRDPathMissing: true,
		CRDDirectoryPaths: []string{
			filepath.Join(dir, "keda.sh_scaledobjects.yaml"),
			filepath.Join(dir, "keda.sh_triggerauthentications.yaml"),
		},
	}
	cfg, err := cluster.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cluster.Stop()) })
	kube, err := kubernetes.NewForConfig(cfg)
	require.NoError(t, err)
	kc, err := kedaClient.NewForConfig(cfg)
	require.NoError(t, err)
	tr := mqtForKind("orders", MqtKindKeda)
	tr.Spec.Metadata = map[string]string{"topic": "first"}
	ctx := t.Context()
	reconcile := func() error {
		return reconcileKedaObjects(ctx, loggerfactory.GetLogger(), kc, kube, tr, "http://router.fission")
	}
	require.NoError(t, reconcile())
	deployments := kube.AppsV1().Deployments(tr.Namespace)
	scalers := kc.KedaV1alpha1().ScaledObjects(tr.Namespace)
	first, err := deployments.Get(ctx, tr.Name, metav1.GetOptions{})
	require.NoError(t, err)
	tr.Spec.Metadata["topic"] = "second"
	require.NoError(t, reconcile())
	so, err := scalers.Get(ctx, tr.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "second", so.Spec.Triggers[0].Metadata["topic"])
	// A stale rollback must fail even when the UID is unchanged.
	err = removeResource(ctx, deployments, first)
	require.True(t, apierrors.IsConflict(err), "stale delete returned %v", err)
	// Simulate the scheduled request with an unchanged trigger cache.
	cache := crfake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(tr).Build()
	r := newScalerReconciler(loggerfactory.GetLogger(), cache, kc, kube, "http://router.fission")
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(tr)}
	res, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.Positive(t, res.RequeueAfter)
	require.NoError(t, deployments.Delete(ctx, tr.Name, metav1.DeleteOptions{}))
	res, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.Positive(t, res.RequeueAfter)
	repaired, err := deployments.Get(ctx, tr.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.NotEqual(t, first.UID, repaired.UID)
	assert.Equal(t, first.OwnerReferences, repaired.OwnerReferences)
	tr.UID = "new-trigger"
	require.Error(t, reconcile())
	current, err := deployments.Get(ctx, tr.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, repaired.UID, current.UID)
	assert.Equal(t, first.OwnerReferences, current.OwnerReferences)
}
