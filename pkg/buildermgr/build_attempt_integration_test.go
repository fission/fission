// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package buildermgr

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensions "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fetcher"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

func TestBuildAttemptAPI(t *testing.T) {
	data, err := os.ReadFile("../../crds/v1/fission.io_packages.yaml")
	require.NoError(t, err)
	for _, schema := range []string{"current", "attempt-only", "legacy"} {
		t.Run(schema, func(t *testing.T) {
			var crd apiextensions.CustomResourceDefinition
			require.NoError(t, yaml.Unmarshal(data, &crd))
			fields := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"].Properties
			require.Contains(t, fields, "buildAttemptID")
			require.Contains(t, fields, "buildRequestID")
			if schema != "current" {
				delete(fields, "buildRequestID")
			}
			if schema == "legacy" {
				delete(fields, "buildAttemptID")
			}
			cluster := &envtest.Environment{CRDs: []*apiextensions.CustomResourceDefinition{&crd}}
			cfg, err := cluster.Start()
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, cluster.Stop()) })
			fc, err := versioned.NewForConfig(cfg)
			require.NoError(t, err)
			ctx := t.Context()
			logger := loggerfactory.GetLogger()
			client := fc.CoreV1().Packages("default")
			// The API accepts a DNS subdomain longer than the CLI label limit.
			longName := strings.Repeat(strings.Repeat("a", 63)+".", 3) + strings.Repeat("b", 61)
			longPkg, err := client.Create(ctx, sourcePkg(longName, fv1.BuildStatusPending), metav1.CreateOptions{})
			require.NoError(t, err)
			name := sourceFilename(longPkg.Name)
			assert.LessOrEqual(t, len(name)+len("-abcdef"), 255)
			assert.LessOrEqual(t, len(name)+len(".tmp"), 255)
			assert.NotEqual(t, name, sourceFilename(longPkg.Name))

			pkg, err := client.Create(ctx, sourcePkg("attempt", fv1.BuildStatusPending), metav1.CreateOptions{})
			require.NoError(t, err)
			pkg, err = setInitialBuildStatus(ctx, fc, pkg)
			require.NoError(t, err)
			require.NotNil(t, pkg)
			require.Equal(t, fv1.BuildStatusPending, pkg.Status.BuildStatus)
			if schema == "current" {
				require.NotEmpty(t, pkg.Status.BuildRequestID)
			} else {
				require.Empty(t, pkg.Status.BuildRequestID)
			}
			first, err := updatePackage(ctx, logger, fc, pkg, fv1.BuildStatusRunning, "", nil)
			require.NoError(t, err)
			require.NotNil(t, first)
			require.Equal(t, pkg.Status.BuildRequestID, first.Status.BuildRequestID)
			if schema == "legacy" {
				require.Empty(t, first.Status.BuildAttemptID)
			} else {
				require.NotEmpty(t, first.Status.BuildAttemptID)
			}
			pending, err := updatePackage(ctx, logger, fc, first, fv1.BuildStatusPending, "", nil)
			require.NoError(t, err)
			require.NotNil(t, pending)
			second, err := updatePackage(ctx, logger, fc, pending, fv1.BuildStatusRunning, "", nil)
			require.NoError(t, err)
			require.NotNil(t, second)
			require.Equal(t, pending.Status.BuildRequestID, second.Status.BuildRequestID)
			if schema == "current" {
				require.NotEqual(t, first.Status.BuildRequestID, second.Status.BuildRequestID)
				old, err := currentBuild(ctx, fc, first)
				require.NoError(t, err)
				require.Nil(t, old)
			}
			require.NotEqual(t, first.ResourceVersion, second.ResourceVersion)
			upload := &fetcher.ArchiveUploadResponse{ArchiveDownloadUrl: "http://example/result.zip"}
			stale, err := publishDeployment(ctx, fc, first, upload)
			require.NoError(t, err)
			require.Nil(t, stale)
			published, err := publishDeployment(ctx, fc, second, upload)
			require.NoError(t, err)
			require.NotNil(t, published)
			require.NotEqual(t, second.ResourceVersion, published.ResourceVersion)
			late, err := updatePackage(ctx, logger, fc, first, fv1.BuildStatusFailed, "old", nil)
			require.NoError(t, err)
			require.Nil(t, late)
			done, err := updatePackage(ctx, logger, fc, published, fv1.BuildStatusSucceeded, "", upload)
			require.NoError(t, err)
			require.NotNil(t, done)
			assert.Empty(t, done.Status.BuildAttemptID)
			assert.Equal(t, pending.Status.BuildRequestID, done.Status.BuildRequestID)
			assert.Equal(t, fv1.BuildStatusSucceeded, done.Status.BuildStatus)
			assert.Equal(t, upload.ArchiveDownloadUrl, done.Spec.Deployment.URL)

			// A deployment edit does not change PackageContentHash for
			// source packages. It must still invalidate a pending success.
			third, err := updatePackage(ctx, logger, fc, done, fv1.BuildStatusRunning, "", nil)
			require.NoError(t, err)
			require.NotNil(t, third)
			edit := third.DeepCopy()
			edit.Spec.Deployment.URL = "http://example/replacement.zip"
			_, err = client.Update(ctx, edit, metav1.UpdateOptions{})
			require.NoError(t, err)
			stale, err = updatePackage(ctx, logger, fc, third, fv1.BuildStatusSucceeded, "", upload)
			require.NoError(t, err)
			require.Nil(t, stale, "must not certify a replacement deployment")
		})
	}
}
