// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	k8sTypes "k8s.io/apimachinery/pkg/types"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestPoolKeyEmptyImageMatchesEnvUID(t *testing.T) {
	t.Parallel()
	// Backward-compat guard: for non-OCI pools the key must be byte-for-byte
	// the env UID, exactly as before per-image pools existed.
	uid := k8sTypes.UID("0fdd76f6-b2b5-4b3e-8a52-6c3ca60aa006")
	assert.Equal(t, string(uid), poolKey(uid, ""))
	assert.Equal(t, string(uid)+"/abc123", poolKey(uid, "abc123"))
}

func TestOCIPoolHashStable(t *testing.T) {
	t.Parallel()
	base := &ociPoolSpec{archive: &fv1.OCIArchive{Image: "registry.example.com/code/hello:v1"}}
	assert.Equal(t, ociPoolHash(base), ociPoolHash(base), "hash must be deterministic")
	assert.Len(t, ociPoolHash(base), 16)
	assert.Empty(t, ociPoolHash(nil), "nil spec means the plain pool")
	assert.Empty(t, ociPoolHash(&ociPoolSpec{}), "nil archive means the plain pool")

	// Every pod-spec-affecting field must contribute to the pool identity:
	// two specs that would produce different pods must never share a pool
	// (e.g. one image holding several functions under different sub-paths,
	// or — RFC-0012 — a secrets-using function needing the fetcher-retained
	// variant of the same image).
	variants := []*ociPoolSpec{
		{archive: &fv1.OCIArchive{Image: "registry.example.com/code/hello:v2"}},
		{archive: &fv1.OCIArchive{Image: "registry.example.com/code/hello:v1", SubPath: "app"}},
		{archive: &fv1.OCIArchive{Image: "registry.example.com/code/hello:v1", Digest: "sha256:" + strings.Repeat("a", 64)}},
		{archive: &fv1.OCIArchive{Image: "registry.example.com/code/hello:v1", ImagePullSecrets: []apiv1.LocalObjectReference{{Name: "regcred"}}}},
		{archive: &fv1.OCIArchive{Image: "registry.example.com/code/hello:v1"}, fetcherVariant: true},
	}
	for _, v := range variants {
		assert.NotEqualf(t, ociPoolHash(base), ociPoolHash(v), "variant %+v must key its own pool", v)
	}
}

func ociEligibilityFixtures(envVersion int, secrets []fv1.SecretReference, cfgmaps []fv1.ConfigMapReference, deployment fv1.Archive) (*fv1.Function, *fv1.Environment, *fv1.Package) {
	pkg := &fv1.Package{
		Name: "pkg", Namespace: "fn-ns",
		Spec: fv1.PackageSpec{Deployment: deployment},
	}
	fn := &fv1.Function{
		Name: "fn", Namespace: "fn-ns",
		Spec: fv1.FunctionSpec{
			Package: fv1.FunctionPackageRef{
				PackageRef: fv1.PackageRef{Name: "pkg", Namespace: "fn-ns"},
			},
			Secrets:    secrets,
			ConfigMaps: cfgmaps,
		},
	}
	env := &fv1.Environment{
		Name: "env", Namespace: "fn-ns",
		Spec: fv1.EnvironmentSpec{Version: envVersion},
	}
	return fn, env, pkg
}

func TestGetFunctionOCIPoolEligibility(t *testing.T) {
	t.Parallel()
	ociArchive := fv1.Archive{Type: fv1.ArchiveTypeOCI, OCI: &fv1.OCIArchive{Image: "reg.example.com/code:v1"}}
	urlArchive := fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: "http://example.com/a.zip"}

	cases := []struct {
		name        string
		envVersion  int
		keepArchive bool
		secrets     []fv1.SecretReference
		cfgmaps     []fv1.ConfigMapReference
		deployment  fv1.Archive
		want        bool
		wantFetcher bool
	}{
		{name: "oci package on v2 env rides B-direct", envVersion: 2, deployment: ociArchive, want: true},
		{name: "non-oci package", envVersion: 2, deployment: urlArchive, want: false},
		{name: "env v1 needs Path A", envVersion: 1, deployment: ociArchive, want: false},
		{name: "KeepArchive env needs Path A (archive FILE expected; OCI is a directory)", envVersion: 2, keepArchive: true, deployment: ociArchive, want: false},
		{name: "secrets ride B-fetcher", envVersion: 2, secrets: []fv1.SecretReference{{Name: "s"}}, deployment: ociArchive, want: true, wantFetcher: true},
		{name: "configmaps ride B-fetcher", envVersion: 2, cfgmaps: []fv1.ConfigMapReference{{Name: "c"}}, deployment: ociArchive, want: true, wantFetcher: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fn, env, pkg := ociEligibilityFixtures(tc.envVersion, tc.secrets, tc.cfgmaps, tc.deployment)
			env.Spec.KeepArchive = tc.keepArchive
			gpm := &GenericPoolManager{
				logger:        logr.Discard(),
				fissionClient: fissionfake.NewSimpleClientset(pkg),
			}
			got, err := gpm.getFunctionOCIPool(t.Context(), fn, env)
			require.NoError(t, err)
			if tc.want {
				require.NotNil(t, got)
				assert.Equal(t, "reg.example.com/code:v1", got.archive.Image)
				assert.Equal(t, tc.wantFetcher, got.fetcherVariant)
			} else {
				assert.Nil(t, got)
			}
		})
	}
}

func TestGetFunctionOCIArchiveInfiniteEnvFallsBack(t *testing.T) {
	t.Parallel()
	// Infinite-functions-per-container envs store code at per-function
	// paths; a shared per-image mount cannot serve them.
	ociArchive := fv1.Archive{Type: fv1.ArchiveTypeOCI, OCI: &fv1.OCIArchive{Image: "reg.example.com/code:v1"}}
	fn, env, pkg := ociEligibilityFixtures(2, nil, nil, ociArchive)
	env.Spec.AllowedFunctionsPerContainer = fv1.AllowedFunctionsPerContainerInfinite
	gpm := &GenericPoolManager{
		logger:        logr.Discard(),
		fissionClient: fissionfake.NewSimpleClientset(pkg),
	}
	got, err := gpm.getFunctionOCIPool(t.Context(), fn, env)
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestGetFunctionOCIArchiveMissingPackage(t *testing.T) {
	t.Parallel()
	fn, env, _ := ociEligibilityFixtures(2, nil, nil, fv1.Archive{})
	gpm := &GenericPoolManager{
		logger:        logr.Discard(),
		fissionClient: fissionfake.NewSimpleClientset(),
	}
	got, err := gpm.getFunctionOCIPool(t.Context(), fn, env)
	require.NoError(t, err, "a deleted package must fall back to Path A (the fetcher reports it precisely)")
	assert.Nil(t, got)
}

func TestPoolImplicitPackageNamespace(t *testing.T) {
	t.Parallel()
	fn, env, pkg := ociEligibilityFixtures(2, nil, nil, fv1.Archive{Type: fv1.ArchiveTypeOCI, OCI: &fv1.OCIArchive{Image: "registry/team:v1"}})
	fn.Spec.Package.PackageRef.Namespace = ""
	other := pkg.DeepCopy()
	other.Namespace = "default"
	other.Spec.Deployment.OCI.Image = "registry/other:v1"
	gpm := &GenericPoolManager{logger: logr.Discard(), fissionClient: fissionfake.NewSimpleClientset(pkg, other)}
	pool, err := gpm.getFunctionOCIPool(t.Context(), fn, env)
	require.NoError(t, err)
	require.NotNil(t, pool)
	assert.Equal(t, "registry/team:v1", pool.archive.Image)
	assert.Empty(t, fn.Spec.Package.PackageRef.Namespace)
}

func TestPoolEnvRequiresOCIFetcher(t *testing.T) {
	t.Parallel()
	fn, env, pkg := ociEligibilityFixtures(2, nil, nil, fv1.Archive{Type: fv1.ArchiveTypeOCI, OCI: &fv1.OCIArchive{Image: "reg.example.com/code:v1"}})
	fn.Spec.EnvFrom = []apiv1.EnvFromSource{{SecretRef: &apiv1.SecretEnvSource{Name: "settings"}}}
	gpm := &GenericPoolManager{logger: logr.Discard(), fissionClient: fissionfake.NewSimpleClientset(pkg)}
	pool, err := gpm.getFunctionOCIPool(t.Context(), fn, env)
	require.NoError(t, err)
	require.NotNil(t, pool)
	assert.True(t, pool.fetcherVariant)
}

func TestPoolEnvRechecksLiveCapability(t *testing.T) {
	t.Setenv("FISSION_POOLMGR_ENV", "true")
	t.Setenv(fv1.InternalAuthSecretEnv, t.Name())
	fn, env, _ := ociEligibilityFixtures(2, nil, nil, fv1.Archive{})
	fn.Spec.Environment = fv1.EnvironmentReference{Name: env.Name, Namespace: env.Namespace}
	fn.Spec.Env = []apiv1.EnvVar{{Name: "MODE", Value: "on"}}
	env.Annotations = map[string]string{fv1.PoolEnvAnnotation: "v1"}
	require.NoError(t, fn.Spec.ValidatePoolEnv(env, fn.Namespace))
	live := env.DeepCopy()
	live.Annotations = nil
	gp := poolSnapshot{GenericPool: &GenericPool{logger: logr.Discard(), fissionClient: fissionfake.NewSimpleClientset(live)}, environment: env}
	pod := &apiv1.Pod{Status: apiv1.PodStatus{PodIP: "127.0.0.1"}}
	require.ErrorContains(t, gp.doSpecializePod(t.Context(), pod, fn), "specialize-env")
}
