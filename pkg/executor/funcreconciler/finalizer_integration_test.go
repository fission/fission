// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package funcreconciler

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
)

// During a rolling upgrade the API server can store fields that an older
// executor cannot represent. A finalizer write must leave them intact.
func TestFunctionFinalizerSchemaUpgrade(t *testing.T) {
	data, err := os.ReadFile("../../../crds/v1/fission.io_functions.yaml")
	require.NoError(t, err)
	var crd apiextensions.CustomResourceDefinition
	require.NoError(t, yaml.Unmarshal(data, &crd))
	spec := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
	spec.Properties["futureField"] = apiextensions.JSONSchemaProps{Type: "string"}
	cluster := &envtest.Environment{CRDs: []*apiextensions.CustomResourceDefinition{&crd}}
	cfg, err := cluster.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cluster.Stop()) })
	api, err := client.New(cfg, client.Options{Scheme: scheme.Scheme})
	require.NoError(t, err)
	ctx := t.Context()
	observed := fn("demo", fv1.ExecutorTypePoolmgr, "")
	observed.Spec.Environment = fv1.EnvironmentReference{Name: "go", Namespace: "default"}
	observed.Spec.Package.PackageRef = fv1.PackageRef{Name: "pkg", Namespace: "default", ResourceVersion: "1"}
	require.NoError(t, api.Create(ctx, observed))
	require.NoError(t, api.Patch(ctx, observed, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"futureField":"keep"}}`))))
	key := client.ObjectKeyFromObject(observed)
	other := observed.DeepCopy()
	require.NoError(t, api.Patch(ctx, other, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":["example.org/other"]}}`))))
	require.NotEqual(t, observed.ResourceVersion, other.ResourceVersion)
	r := newReconcilerWith(api, true, &fakeBackend{})
	stale, err := r.updateFinalizerWithRetry(ctx, observed, func(f *fv1.Function) bool { return controllerutil.AddFinalizer(f, functionFinalizer) })
	require.NoError(t, err)
	require.False(t, stale)
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(fv1.SchemeGroupVersion.WithKind("Function"))
	require.NoError(t, api.Get(ctx, key, got))
	assert.ElementsMatch(t, []string{"example.org/other", functionFinalizer}, got.GetFinalizers())
	assert.Equal(t, observed.Generation, got.GetGeneration())
	value, found, err := unstructured.NestedString(got.Object, "spec", "futureField")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "keep", value)
}
