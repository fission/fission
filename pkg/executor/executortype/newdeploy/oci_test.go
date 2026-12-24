// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package newdeploy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestDeployImplicitPackageNamespace(t *testing.T) {
	t.Parallel()
	fn := &fv1.Function{Name: "fn", Namespace: "team"}
	fn.Spec.Package.PackageRef.Name = "pkg"
	pkg := &fv1.Package{Name: "pkg", Namespace: "team"}
	pkg.Spec.Deployment = fv1.Archive{Type: fv1.ArchiveTypeOCI, OCI: &fv1.OCIArchive{Image: "registry/team:v1"}}
	other := pkg.DeepCopy()
	other.Namespace = "default"
	other.Spec.Deployment.OCI.Image = "registry/default:v1"
	deploy := &NewDeploy{imageVolumeOK: true, fissionClient: fissionfake.NewSimpleClientset(pkg, other)}
	got, err := deploy.getFunctionOCIArchive(t.Context(), fn)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "registry/team:v1", got.Image)
	assert.Empty(t, fn.Spec.Package.PackageRef.Namespace)
}
