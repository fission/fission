// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package v1

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

// Fake clients do not apply CRD pruning. Check the schemas installed by users.
func TestGeneratedCRDsPreserveRawJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		resource string
		path     []string
	}{
		{"workflowruns", []string{"spec", "input"}},
		{"workflowruns", []string{"status", "output"}},
		{"functions", []string{"spec", "tool", "inputSchema"}},
		{"functionversions", []string{"spec", "snapshot", "tool", "inputSchema"}},
	} {
		t.Run(tc.resource+"/"+tc.path[len(tc.path)-1], func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile("../../../../crds/v1/fission.io_" + tc.resource + ".yaml")
			require.NoError(t, err)
			var crd apiextensionsv1.CustomResourceDefinition
			require.NoError(t, yaml.Unmarshal(data, &crd))
			require.NotEmpty(t, crd.Spec.Versions)
			schema := crd.Spec.Versions[0].Schema
			require.NotNil(t, schema)
			require.NotNil(t, schema.OpenAPIV3Schema)
			field := *schema.OpenAPIV3Schema
			for _, name := range tc.path {
				require.Contains(t, field.Properties, name)
				field = field.Properties[name]
			}
			assert.Empty(t, field.Type, "a fixed type rejects other JSON values")
			require.NotNil(t, field.XPreserveUnknownFields)
			assert.True(t, *field.XPreserveUnknownFields, "the API server must retain nested keys")
		})
	}
}
