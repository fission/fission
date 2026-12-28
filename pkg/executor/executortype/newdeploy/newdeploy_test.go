// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package newdeploy

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/executor/fscache"
	"github.com/fission/fission/pkg/executor/util"
	hpautils "github.com/fission/fission/pkg/executor/util/hpa"
	fetcherConfig "github.com/fission/fission/pkg/fetcher/config"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

const envCName = "newdeploy-test-env"

// newTestNewDeploy returns a minimal NewDeploy wired up for unit tests of
// getDeploymentSpec.
func newTestNewDeploy(t *testing.T) *NewDeploy {
	t.Helper()
	cfg, err := fetcherConfig.MakeFetcherConfig("/userfunc")
	require.NoError(t, err)
	return &NewDeploy{
		logger:           loggerfactory.GetLogger(),
		kubernetesClient: fake.NewSimpleClientset(),
		fetcherConfig:    cfg,
	}
}

func newTestNewDeployEnv() *fv1.Environment {
	return &fv1.Environment{
		Name:      envCName,
		Namespace: "default",
		Spec: fv1.EnvironmentSpec{
			Version: 1,
			Runtime: fv1.Runtime{
				Image: "fission/test-env:latest",
			},
		},
	}
}

func newTestNewDeployFunction() *fv1.Function {
	return &fv1.Function{
		Name:      "newdeploy-test-fn",
		Namespace: "default",
		Spec: fv1.FunctionSpec{
			Environment: fv1.EnvironmentReference{
				Name:      envCName,
				Namespace: "default",
			},
			Package: fv1.FunctionPackageRef{
				PackageRef: fv1.PackageRef{
					Namespace:       "default",
					Name:            "pkg-1",
					ResourceVersion: "1",
				},
			},
			InvokeStrategy: fv1.InvokeStrategy{
				ExecutionStrategy: fv1.ExecutionStrategy{
					ExecutorType: fv1.ExecutorTypeNewdeploy,
				},
			},
		},
	}
}

// TestMainContainerName covers RuntimeContainerName, the helper shared by the
// deployment-spec builder and the HPA call site. The updateFunction path relies
// on its error branch to refuse rewriting the ContainerResource metric to a
// container that does not exist in the pod spec.
func TestMainContainerName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		mutate  func(env *fv1.Environment)
		want    string
		wantErr bool
	}{
		{
			name:   "defaults to env name when no custom runtime container",
			mutate: func(*fv1.Environment) {},
			want:   envCName,
		},
		{
			name: "uses custom runtime container without pod spec",
			mutate: func(env *fv1.Environment) {
				env.Spec.Runtime.Container = &apiv1.Container{Name: "custom-runtime"}
				env.Spec.Runtime.PodSpec = nil
			},
			want: "custom-runtime",
		},
		{
			name: "uses custom runtime container name present in pod spec",
			mutate: func(env *fv1.Environment) {
				env.Spec.Runtime.Container = &apiv1.Container{Name: "custom-runtime"}
				env.Spec.Runtime.PodSpec = &apiv1.PodSpec{
					Containers: []apiv1.Container{{Name: "custom-runtime"}},
				}
			},
			want: "custom-runtime",
		},
		{
			name: "errors when custom runtime container absent from pod spec",
			mutate: func(env *fv1.Environment) {
				env.Spec.Runtime.Container = &apiv1.Container{Name: "custom-runtime"}
				env.Spec.Runtime.PodSpec = &apiv1.PodSpec{
					Containers: []apiv1.Container{{Name: "some-other-container"}},
				}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newTestNewDeployEnv()
			tc.mutate(env)

			got, err := util.RuntimeContainerName(env)
			if tc.wantErr {
				require.Error(t, err)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestNewDeployFnDeleteCacheMiss verifies that deleting a function whose fsvc
// is absent from the in-memory cache (never specialized, evicted, or executor
// restarted) does not error out — it must fall back to the deterministic
// computed object name and clean up the backing objects instead of leaking
// them.
func TestNewDeployFnDeleteCacheMiss(t *testing.T) {
	logger := loggerfactory.GetLogger()
	deploy := &NewDeploy{
		logger:           logger,
		kubernetesClient: fake.NewSimpleClientset(),
		fsCache:          fscache.MakeFunctionServiceCache(logger),
		nsResolver:       utils.DefaultNSResolver(),
		hpaops:           hpautils.NewHpaOperations(logger, fake.NewSimpleClientset(), "test-instance"),
	}

	fn := newTestNewDeployFunction()
	fn.UID = "abcdef01-2345-6789-abcd-ef0123456789"

	// fsCache is intentionally left empty so ListByFunctionUID finds nothing.
	require.NoError(t, deploy.fnDelete(t.Context(), fn),
		"fnDelete must tolerate a cache miss and clean up by computed name")
}

// TestNewDeployFnCreateDeletionGuard verifies the authoritative re-read at the
// top of fnCreate refuses to create backing objects for a Function that the
// router presented but which is gone or being deleted in the cluster. Without
// this guard an in-flight create can race the delete teardown and re-create the
// Deployment/Service/HPA after teardown removed them, leaking objects whose
// owning Function CR is already gone.
func TestNewDeployFnCreateDeletionGuard(t *testing.T) {
	t.Parallel()

	const liveUID = "abcdef01-2345-6789-abcd-ef0123456789"

	tests := []struct {
		name string
		// stored is the Function in the authoritative store (fake
		// fissionClient); nil means the function is absent.
		stored *fv1.Function
	}{
		{
			name:   "function absent from fissionClient",
			stored: nil,
		},
		{
			name: "function present but being deleted",
			stored: func() *fv1.Function {
				fn := newTestNewDeployFunction()
				fn.UID = liveUID
				fn.DeletionTimestamp = &metav1.Time{Time: time.Now()}
				fn.Finalizers = []string{"fission.io/test"}
				return fn
			}(),
		},
		{
			name: "function present but with a different UID",
			stored: func() *fv1.Function {
				fn := newTestNewDeployFunction()
				fn.UID = "00000000-0000-0000-0000-000000000000"
				return fn
			}(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logger := loggerfactory.GetLogger()
			kubeClient := fake.NewSimpleClientset()
			fissionClient := fissionfake.NewSimpleClientset()
			if tc.stored != nil {
				fissionClient = fissionfake.NewSimpleClientset(tc.stored)
			}
			deploy := &NewDeploy{
				logger:           logger,
				kubernetesClient: kubeClient,
				fissionClient:    fissionClient,
				fsCache:          fscache.MakeFunctionServiceCache(logger),
				nsResolver:       utils.DefaultNSResolver(),
				hpaops:           hpautils.NewHpaOperations(logger, kubeClient, "test-instance"),
			}

			// The Function the router presents looks alive (no DeletionTimestamp).
			fn := newTestNewDeployFunction()
			fn.UID = liveUID

			_, err := deploy.fnCreate(t.Context(), fn)
			require.Error(t, err, "fnCreate must refuse a gone/deleting function")
			assert.True(t, ferror.IsNotFound(err),
				"guard must surface a ferror NotFound, got: %v", err)

			deploys, listErr := kubeClient.AppsV1().Deployments(metav1.NamespaceAll).List(t.Context(), metav1.ListOptions{})
			require.NoError(t, listErr)
			assert.Empty(t, deploys.Items,
				"no Deployment must be created when the function is gone/deleting")
		})
	}
}

// TestNewDeployFnCreateGuardPass verifies the guard lets a live, matching
// Function proceed past the re-read. We do not stand up a full happy-path
// (Environment, package, pods); proving the guard passed is enough: fnCreate
// fails later on the missing Environment with a non-NotFound error (a k8s
// NotFound from the apiserver lookup, which is not a ferror NotFound).
func TestNewDeployFnCreateGuardPass(t *testing.T) {
	t.Parallel()

	live := newTestNewDeployFunction()
	live.UID = "abcdef01-2345-6789-abcd-ef0123456789"

	logger := loggerfactory.GetLogger()
	kubeClient := fake.NewSimpleClientset()
	deploy := &NewDeploy{
		logger:           logger,
		kubernetesClient: kubeClient,
		fissionClient:    fissionfake.NewSimpleClientset(live),
		fsCache:          fscache.MakeFunctionServiceCache(logger),
		nsResolver:       utils.DefaultNSResolver(),
		hpaops:           hpautils.NewHpaOperations(logger, kubeClient, "test-instance"),
	}

	fn := newTestNewDeployFunction()
	fn.UID = live.UID

	_, err := deploy.fnCreate(t.Context(), fn)
	require.Error(t, err, "expected fnCreate to fail past the guard on the missing Environment")
	assert.False(t, ferror.IsNotFound(err),
		"guard must have passed; the error should come from the missing Environment lookup, not the guard. got: %v", err)
}

// TestNewDeployPodSpecDoesNotAutomountTokenInUserContainer asserts the
// security-advisory-5 invariant for the new-deploy backend: the
// fission-fetcher SA token is only mounted inside the fetcher container,
// never in the user-code container.
func TestNewDeployPodSpecDoesNotAutomountTokenInUserContainer(t *testing.T) {
	deploy := newTestNewDeploy(t)
	env := newTestNewDeployEnv()
	fn := newTestNewDeployFunction()
	ctx := t.Context()

	replicas := int32(1)
	deployment, err := deploy.getDeploymentSpec(
		ctx, fn, env, &replicas,
		"newdeploy-test-fn",
		"default",
		map[string]string{"app": "newdeploy-test"},
		map[string]string{},
	)
	require.NoError(t, err)
	pod := deployment.Spec.Template

	require.NotNil(t, pod.Spec.AutomountServiceAccountToken,
		"pod-level AutomountServiceAccountToken must be explicitly set, not nil")
	assert.False(t, *pod.Spec.AutomountServiceAccountToken,
		"pod-level AutomountServiceAccountToken must be false to keep the user container clean")
	assert.Equal(t, fv1.FissionFetcherSA, pod.Spec.ServiceAccountName)

	var projected *apiv1.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == util.FetcherSATokenVolumeName {
			projected = &pod.Spec.Volumes[i]
			break
		}
	}
	require.NotNil(t, projected, "projected SA token volume %q must exist", util.FetcherSATokenVolumeName)
	require.NotNil(t, projected.Projected, "%q must be a projected volume", util.FetcherSATokenVolumeName)
	var hasToken, hasCA, hasNS bool
	for _, src := range projected.Projected.Sources {
		switch {
		case src.ServiceAccountToken != nil:
			hasToken = true
			assert.Equal(t, "token", src.ServiceAccountToken.Path)
		case src.ConfigMap != nil:
			hasCA = src.ConfigMap.Name == "kube-root-ca.crt"
		case src.DownwardAPI != nil:
			hasNS = true
		}
	}
	assert.True(t, hasToken, "projected volume must include a ServiceAccountToken source")
	assert.True(t, hasCA, "projected volume must include the kube-root-ca.crt ConfigMap")
	assert.True(t, hasNS, "projected volume must include a namespace DownwardAPI source")

	var fetcher, user *apiv1.Container
	for i := range pod.Spec.Containers {
		switch pod.Spec.Containers[i].Name {
		case util.FetcherContainerName:
			fetcher = &pod.Spec.Containers[i]
		case envCName:
			user = &pod.Spec.Containers[i]
		}
	}
	require.NotNil(t, fetcher, "fetcher container must be present")
	require.NotNil(t, user, "user (env) container must be present")

	hasProjectedTokenMount := false
	for _, vm := range fetcher.VolumeMounts {
		if vm.MountPath == util.FetcherSATokenMountPath {
			hasProjectedTokenMount = true
			assert.Equal(t, util.FetcherSATokenVolumeName, vm.Name,
				"fetcher SA token mount must be backed by the projected volume")
			assert.True(t, vm.ReadOnly, "fetcher SA token mount must be read-only")
		}
	}
	assert.True(t, hasProjectedTokenMount,
		"fetcher must mount its own SA token via projected volume")

	for _, vm := range user.VolumeMounts {
		assert.NotEqual(t, util.FetcherSATokenMountPath, vm.MountPath,
			"user container must not have any volume mount at the SA token path")
	}
}

// TestNewDeployPodSpecRuntimePodSpecCannotReEnableAutomount asserts that an
// environment whose Spec.Runtime.PodSpec sets AutomountServiceAccountToken=true
// cannot override the security-advisory-5 invariant on the new-deploy
// backend. See GHSA-85g2-pmrx-r49q.
func TestNewDeployPodSpecRuntimePodSpecCannotReEnableAutomount(t *testing.T) {
	deploy := newTestNewDeploy(t)
	env := newTestNewDeployEnv()
	env.Spec.Runtime.PodSpec = &apiv1.PodSpec{
		AutomountServiceAccountToken: new(true),
	}
	fn := newTestNewDeployFunction()
	ctx := t.Context()

	replicas := int32(1)
	deployment, err := deploy.getDeploymentSpec(
		ctx, fn, env, &replicas,
		"newdeploy-test-fn",
		"default",
		map[string]string{"app": "newdeploy-test"},
		map[string]string{},
	)
	require.NoError(t, err)
	pod := deployment.Spec.Template

	require.NotNil(t, pod.Spec.AutomountServiceAccountToken,
		"pod-level AutomountServiceAccountToken must be explicitly set, not nil")
	assert.False(t, *pod.Spec.AutomountServiceAccountToken,
		"env.Spec.Runtime.PodSpec must not be able to re-enable auto-mount of the SA token")
}

// TestNewDeployPodSpecRuntimePodSpecCannotIntroduceDuplicateSATokenMount
// pins the Copilot-flagged invariant from PR #3366: an env author who supplies
// env.Spec.Runtime.PodSpec.Containers = [{name: "fetcher", volumeMounts:
// [{mountPath: <SA token path>}]}] must not cause the final fetcher container
// to end up with two mounts at the SA token path, which kubelet would reject
// as a duplicate. The mount-enforcement helper must run AFTER the merge so
// any user-supplied mount at that path is stripped before the projected
// volume is added back. See GHSA-85g2-pmrx-r49q.
func TestNewDeployPodSpecRuntimePodSpecCannotIntroduceDuplicateSATokenMount(t *testing.T) {
	deploy := newTestNewDeploy(t)
	env := newTestNewDeployEnv()
	env.Spec.Runtime.PodSpec = &apiv1.PodSpec{
		Containers: []apiv1.Container{
			{
				Name: util.FetcherContainerName,
				VolumeMounts: []apiv1.VolumeMount{
					{
						Name:      "evil-sa-mount",
						MountPath: util.FetcherSATokenMountPath,
					},
				},
			},
		},
	}
	fn := newTestNewDeployFunction()
	ctx := t.Context()

	replicas := int32(1)
	deployment, err := deploy.getDeploymentSpec(
		ctx, fn, env, &replicas,
		"newdeploy-test-fn",
		"default",
		map[string]string{"app": "newdeploy-test"},
		map[string]string{},
	)
	require.NoError(t, err)
	pod := deployment.Spec.Template

	var fetcher *apiv1.Container
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name == util.FetcherContainerName {
			fetcher = &pod.Spec.Containers[i]
			break
		}
	}
	require.NotNil(t, fetcher, "fetcher container must be present")

	mountsAtSAPath := 0
	var mountVolumeName string
	for _, vm := range fetcher.VolumeMounts {
		if vm.MountPath == util.FetcherSATokenMountPath {
			mountsAtSAPath++
			mountVolumeName = vm.Name
		}
	}
	assert.Equal(t, 1, mountsAtSAPath,
		"fetcher container must have exactly one mount at the SA token path; user-supplied mount at the same path must be stripped by MountFetcherSATokenOnFetcher")
	assert.Equal(t, util.FetcherSATokenVolumeName, mountVolumeName,
		"the surviving mount must be backed by the projected SA token volume, not the user-supplied one")
}

// TestGetDeploymentSpecRuntimeClassFieldOnly asserts that
// env.Spec.RuntimeClassName reaches the pod template's RuntimeClassName when
// NO env.Spec.Runtime.PodSpec is set at all — the common case, and the one
// that would silently pass if ApplyEnvRuntimeClass were wired inside the
// "if env.Spec.Runtime.PodSpec != nil" block instead of unconditionally.
func TestGetDeploymentSpecRuntimeClassFieldOnly(t *testing.T) {
	deploy := newTestNewDeploy(t)
	env := newTestNewDeployEnv()
	env.Spec.RuntimeClassName = new("gvisor")
	require.Nil(t, env.Spec.Runtime.PodSpec, "this test must exercise the no-PodSpec path")
	fn := newTestNewDeployFunction()
	ctx := t.Context()

	replicas := int32(1)
	deployment, err := deploy.getDeploymentSpec(
		ctx, fn, env, &replicas,
		"newdeploy-test-fn",
		"default",
		map[string]string{"app": "newdeploy-test"},
		map[string]string{},
	)
	require.NoError(t, err)

	require.NotNil(t, deployment.Spec.Template.Spec.RuntimeClassName)
	assert.Equal(t, "gvisor", *deployment.Spec.Template.Spec.RuntimeClassName)
}

// TestGetDeploymentSpecRuntimeClassNilWhenUnset asserts that an env with no
// RuntimeClassName leaves the pod template's RuntimeClassName nil.
func TestGetDeploymentSpecRuntimeClassNilWhenUnset(t *testing.T) {
	deploy := newTestNewDeploy(t)
	env := newTestNewDeployEnv()
	fn := newTestNewDeployFunction()
	ctx := t.Context()

	replicas := int32(1)
	deployment, err := deploy.getDeploymentSpec(
		ctx, fn, env, &replicas,
		"newdeploy-test-fn",
		"default",
		map[string]string{"app": "newdeploy-test"},
		map[string]string{},
	)
	require.NoError(t, err)

	assert.Nil(t, deployment.Spec.Template.Spec.RuntimeClassName)
}

// TestGetDeploymentSpecRuntimeClassPodSpecOverridesField pins the precedence
// rule: when both env.Spec.RuntimeClassName and env.Spec.Runtime.PodSpec.
// RuntimeClassName are set to different values, the PodSpec's value wins.
func TestGetDeploymentSpecRuntimeClassPodSpecOverridesField(t *testing.T) {
	deploy := newTestNewDeploy(t)
	env := newTestNewDeployEnv()
	env.Spec.RuntimeClassName = new("gvisor")
	env.Spec.Runtime.PodSpec = &apiv1.PodSpec{
		RuntimeClassName: new("kata"),
	}
	fn := newTestNewDeployFunction()
	ctx := t.Context()

	replicas := int32(1)
	deployment, err := deploy.getDeploymentSpec(
		ctx, fn, env, &replicas,
		"newdeploy-test-fn",
		"default",
		map[string]string{"app": "newdeploy-test"},
		map[string]string{},
	)
	require.NoError(t, err)

	require.NotNil(t, deployment.Spec.Template.Spec.RuntimeClassName)
	assert.Equal(t, "kata", *deployment.Spec.Template.Spec.RuntimeClassName,
		"env.Spec.Runtime.PodSpec.RuntimeClassName must win over env.Spec.RuntimeClassName")
}

func ociTestPackage(deployment fv1.Archive) *fv1.Package {
	return &fv1.Package{
		Name: "pkg-1", Namespace: "default",
		Spec: fv1.PackageSpec{Deployment: deployment},
	}
}

// newTestOCINewDeploy wires a NewDeploy whose fissionClient holds pkg and
// whose image-volume gate is set as given.
func newTestOCINewDeploy(t *testing.T, pkg *fv1.Package, imageVolumeOK bool) *NewDeploy {
	t.Helper()
	deploy := newTestNewDeploy(t)
	deploy.fissionClient = fissionfake.NewSimpleClientset(pkg)
	deploy.imageVolumeOK = imageVolumeOK
	return deploy
}

// TestGetDeploymentSpecOCIImageVolume asserts the newdeploy Path B pod shape:
// the fetcher container STAYS (it materializes secrets and drives the load),
// and the package image mounts read-only at the fetcher's store path on both
// containers, so the fetcher's exists-early-exit skips the pull.
func TestGetDeploymentSpecOCIImageVolume(t *testing.T) {
	t.Parallel()
	oci := &fv1.OCIArchive{
		Image:            "registry.example.com/code/hello:v1",
		ImagePullSecrets: []apiv1.LocalObjectReference{{Name: "regcred"}},
	}
	deploy := newTestOCINewDeploy(t, ociTestPackage(fv1.Archive{Type: fv1.ArchiveTypeOCI, OCI: oci}), true)
	env := newTestNewDeployEnv()
	env.Spec.Version = 2
	fn := newTestNewDeployFunction()

	dep, err := deploy.getDeploymentSpec(t.Context(), fn, env, nil,
		"nd-oci", "default", map[string]string{"a": "b"}, map[string]string{})
	require.NoError(t, err)
	pod := dep.Spec.Template

	// Both containers present: env runtime + fetcher.
	var fetcher, user *apiv1.Container
	for i := range pod.Spec.Containers {
		switch pod.Spec.Containers[i].Name {
		case util.FetcherContainerName:
			fetcher = &pod.Spec.Containers[i]
		case envCName:
			user = &pod.Spec.Containers[i]
		}
	}
	require.NotNil(t, fetcher, "newdeploy Path B keeps the fetcher container")
	require.NotNil(t, user)

	// Image volume present.
	var imgVol *apiv1.Volume
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Image != nil {
			imgVol = &pod.Spec.Volumes[i]
		}
	}
	require.NotNil(t, imgVol, "an image volume must be present")
	assert.Equal(t, oci.Image, imgVol.Image.Reference)
	assert.Equal(t, apiv1.PullIfNotPresent, imgVol.Image.PullPolicy)

	// Mounted read-only at the fetcher's store path on BOTH containers.
	wantPath := deploy.fetcherConfig.SharedMountPath() + "/" + fetcherConfig.TargetFilenameDeployArchive
	for _, c := range []*apiv1.Container{fetcher, user} {
		var mount *apiv1.VolumeMount
		for i := range c.VolumeMounts {
			if c.VolumeMounts[i].Name == imgVol.Name {
				mount = &c.VolumeMounts[i]
			}
		}
		require.NotNilf(t, mount, "container %s must mount the image volume", c.Name)
		assert.Equal(t, wantPath, mount.MountPath)
		assert.True(t, mount.ReadOnly)
	}

	// Pull secrets reach the pod; fetcher SA token mount intact; automount off.
	assert.Contains(t, pod.Spec.ImagePullSecrets, apiv1.LocalObjectReference{Name: "regcred"})
	hasSAToken := false
	for _, vm := range fetcher.VolumeMounts {
		if vm.MountPath == util.FetcherSATokenMountPath {
			hasSAToken = true
		}
	}
	assert.True(t, hasSAToken, "fetcher keeps its projected SA token mount")
	require.NotNil(t, pod.Spec.AutomountServiceAccountToken)
	assert.False(t, *pod.Spec.AutomountServiceAccountToken)
}

// TestGetDeploymentSpecOCIGateOff asserts Path A behavior when the gate is
// off: no image volume; the fetcher pulls instead.
func TestGetDeploymentSpecOCIGateOff(t *testing.T) {
	t.Parallel()
	oci := &fv1.OCIArchive{Image: "registry.example.com/code/hello:v1"}
	deploy := newTestOCINewDeploy(t, ociTestPackage(fv1.Archive{Type: fv1.ArchiveTypeOCI, OCI: oci}), false)
	env := newTestNewDeployEnv()
	env.Spec.Version = 2
	fn := newTestNewDeployFunction()

	dep, err := deploy.getDeploymentSpec(t.Context(), fn, env, nil,
		"nd-oci-off", "default", map[string]string{"a": "b"}, map[string]string{})
	require.NoError(t, err)
	for _, v := range dep.Spec.Template.Spec.Volumes {
		assert.Nil(t, v.Image, "gate off must not produce an image volume")
	}
}

// TestGetDeploymentSpecNonOCIUnchanged is the parity guard for tarball
// packages with the gate ON: nothing about their pods changes.
func TestGetDeploymentSpecNonOCIUnchanged(t *testing.T) {
	t.Parallel()
	deploy := newTestOCINewDeploy(t, ociTestPackage(fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: "http://example.com/a.zip"}), true)
	env := newTestNewDeployEnv()
	env.Spec.Version = 2
	fn := newTestNewDeployFunction()

	dep, err := deploy.getDeploymentSpec(t.Context(), fn, env, nil,
		"nd-tarball", "default", map[string]string{"a": "b"}, map[string]string{})
	require.NoError(t, err)
	for _, v := range dep.Spec.Template.Spec.Volumes {
		assert.Nil(t, v.Image, "tarball packages must not grow an image volume")
	}
	assert.Empty(t, dep.Spec.Template.Spec.ImagePullSecrets)
}

// TestNewDeployScaleFromZeroWaitsForAvailability is the newdeploy side of the
// scale-to-zero race reported in #3183. On the scale-from-zero path the
// deployment status can still describe the pod the idle reaper is tearing
// down, either because it was read before the scale request or because the
// controller has not written a status for that request yet. A caller that
// trusts such a status reports success while the Service has no endpoint and
// the router forwards into it.
func TestNewDeployScaleFromZeroWaitsForAvailability(t *testing.T) {
	t.Parallel()

	// Generation of the spec after the scale request.
	const generation = 2

	tests := []struct {
		name string
		// status is the deployment status served by the nth read, 1-based.
		status func(read int) appsv1.DeploymentStatus
	}{
		{
			// The copy createOrGetDeployment read before scaling up.
			name: "pre-scale read still counts the terminating pod",
			status: func(read int) appsv1.DeploymentStatus {
				available := int32(0)
				if read == 1 {
					available = 1
				}
				return appsv1.DeploymentStatus{ObservedGeneration: generation, AvailableReplicas: available}
			},
		},
		{
			// Status is written asynchronously by the deployment controller, so
			// every read up to the deadline can still describe the generation
			// before the scale request.
			name: "status has not caught up with the scale request",
			status: func(int) appsv1.DeploymentStatus {
				return appsv1.DeploymentStatus{ObservedGeneration: generation - 1, AvailableReplicas: 1}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env := newTestNewDeployEnv()
			fn := newTestNewDeployFunction()
			fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = 0

			ns := utils.DefaultNSResolver().GetFunctionNS(fn.Namespace)
			zero := int32(0)
			scaledIn := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "newdeploy-test-fn",
					Namespace:   ns,
					Generation:  generation,
					Annotations: map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: "test-instance"},
				},
				Spec: appsv1.DeploymentSpec{Replicas: &zero},
			}

			kubeClient := fake.NewClientset(scaledIn)
			var reads int
			kubeClient.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				depl := scaledIn.DeepCopy()
				reads++
				depl.Status = tc.status(reads)
				return true, depl, nil
			})
			// The fake clientset has no built-in scale subresource for deployments.
			kubeClient.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
				if action.GetSubresource() != "scale" {
					return false, nil, nil
				}
				// SAFETY: this reactor is registered for "update" and returns early unless the subresource is scale, so the action is an UpdateAction.
				return true, action.(k8stesting.UpdateAction).GetObject(), nil
			})

			deploy := newTestNewDeploy(t)
			deploy.kubernetesClient = kubeClient
			deploy.instanceID = "test-instance"

			// The deployment never becomes available in the fake cluster, so a
			// correct implementation runs the readiness wait out to this deadline.
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			_, _, err := deploy.createOrGetDeployment(ctx, fn, env, "newdeploy-test-fn",
				map[string]string{"app": "newdeploy-test"}, map[string]string{}, ns)
			require.Error(t, err, "scale-from-zero must not report success while no replica is available")
			assert.ErrorIs(t, err, context.DeadlineExceeded,
				"expected the readiness wait to run to its deadline, got: %v", err)
			assert.ErrorIs(t, err, util.ErrDeploymentWaitTimeout,
				"an existing-deployment wait timeout must not trigger the destroy path")
		})
	}
}

// TestNewDeployWaitTimeoutClassification is the newdeploy side of
// TestContainerWaitTimeoutClassification: it covers the branch the
// caller-context test above cannot reach, the wait's OWN timeout expiring.
// With a caller context that never expires, the readiness wait runs out its
// specializationTimeout window and returns the ErrDeploymentNotAvailable
// sentinel; on an existing deployment that error must be wrapped in
// ErrDeploymentWaitTimeout so destroyOnCreateError leaves the deployment
// standing, while a timeout on the create path stays unwrapped and still
// cleans up the half-created objects. The synctest bubble advances the
// virtual clock through the window instantly.
func TestNewDeployWaitTimeoutClassification(t *testing.T) {
	// Generation of the spec after the scale request.
	const generation = 2

	t.Run("existing deployment's wait timeout is non-destructive", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			env := newTestNewDeployEnv()
			fn := newTestNewDeployFunction()
			fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale = 0

			ns := utils.DefaultNSResolver().GetFunctionNS(fn.Namespace)
			zero := int32(0)
			scaledIn := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "newdeploy-test-fn",
					Namespace:   ns,
					Generation:  generation,
					Annotations: map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: "test-instance"},
				},
				Spec: appsv1.DeploymentSpec{Replicas: &zero},
			}

			kubeClient := fake.NewClientset(scaledIn)
			// The status never catches up with the scale request, so the wait
			// can only end at its own deadline.
			kubeClient.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
				depl := scaledIn.DeepCopy()
				depl.Status = appsv1.DeploymentStatus{ObservedGeneration: generation - 1, AvailableReplicas: 1}
				return true, depl, nil
			})
			// The fake clientset has no built-in scale subresource for deployments.
			kubeClient.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
				if action.GetSubresource() != "scale" {
					return false, nil, nil
				}
				// SAFETY: this reactor is registered for "update" and returns early unless the subresource is scale, so the action is an UpdateAction.
				return true, action.(k8stesting.UpdateAction).GetObject(), nil
			})

			deploy := newTestNewDeploy(t)
			deploy.kubernetesClient = kubeClient
			deploy.instanceID = "test-instance"

			// The caller context carries no deadline: only the wait's own
			// window can end the loop.
			_, _, err := deploy.createOrGetDeployment(t.Context(), fn, env, "newdeploy-test-fn",
				map[string]string{"app": "newdeploy-test"}, map[string]string{}, ns)
			require.Error(t, err)
			assert.ErrorIs(t, err, util.ErrDeploymentNotAvailable,
				"the wait's own timeout must surface the sentinel, not a context error")
			assert.ErrorIs(t, err, util.ErrDeploymentWaitTimeout,
				"an existing-deployment wait timeout must be wrapped for the destroy path")
			assert.False(t, destroyOnCreateError(err),
				"a wait timeout on an existing deployment must not trigger cleanup")
		})
	})

	t.Run("create path's wait timeout stays destructive", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			env := newTestNewDeployEnv()
			fn := newTestNewDeployFunction()
			deploy := newTestNewDeploy(t)

			// No pre-existing deployment: createOrGetDeployment creates one,
			// and the readiness wait for it can only end at its own deadline.
			_, _, err := deploy.createOrGetDeployment(t.Context(), fn, env, "newdeploy-test-fn",
				map[string]string{"app": "newdeploy-test"}, map[string]string{}, "default")
			require.Error(t, err)
			assert.ErrorIs(t, err, util.ErrDeploymentNotAvailable,
				"the wait's own timeout must surface the sentinel, not a context error")
			assert.NotErrorIs(t, err, util.ErrDeploymentWaitTimeout,
				"a create-path timeout must stay unwrapped: the objects are half-created")
			assert.True(t, destroyOnCreateError(err),
				"a create-path timeout must still trigger cleanup")
		})
	})
}

func TestRefreshRuntimeConfig(t *testing.T) {
	t.Parallel()
	for _, custom := range []bool{false, true} {
		name := "selected image"
		if custom {
			name = "custom name"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			mgr := newTestNewDeploy(t)
			mgr.nsResolver = &utils.NamespaceResolver{}
			env := newTestNewDeployEnv()
			env.UID = "environment"
			runtimeName := env.Name
			if custom {
				runtimeName = "worker"
				env.Spec.Runtime.Container = &apiv1.Container{Name: runtimeName}
				env.Spec.Runtime.PodSpec = &apiv1.PodSpec{Containers: []apiv1.Container{{Name: runtimeName}}}
			}
			mgr.fissionClient = fissionfake.NewSimpleClientset(env)
			fn := newTestNewDeployFunction()
			fn.UID = "function"
			fn.Spec.ConfigMaps = []fv1.ConfigMapReference{{Namespace: fn.Namespace, Name: "options"}}
			dep := &appsv1.Deployment{Name: "worker", Namespace: fn.Namespace, UID: "deployment", ResourceVersion: "7", Labels: mgr.getDeployLabels(fn.ObjectMeta, env.ObjectMeta)}
			dep.Spec.Template.Spec.Containers = []apiv1.Container{
				{Name: "sidecar", Image: "helper"},
				{Name: runtimeName, Image: "selected", Env: []apiv1.EnvVar{{Name: fv1.ResourceVersionCount, Value: "1"}}},
			}
			cm := &apiv1.ConfigMap{Namespace: fn.Namespace, Name: "options", ResourceVersion: "31"}
			mgr.kubernetesClient = fake.NewSimpleClientset(dep, cm)
			require.NoError(t, mgr.RefreshFuncPods(ctx, mgr.logger, *fn))
			got, err := mgr.kubernetesClient.AppsV1().Deployments(fn.Namespace).Get(ctx, dep.Name, metav1.GetOptions{})
			require.NoError(t, err)
			dep.Spec.Template.Spec.Containers[1].Env[0].Value = "31"
			assert.Equal(t, dep.Spec.Template.Spec.Containers, got.Spec.Template.Spec.Containers)
		})
	}
}

func TestAdoptConfigRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mgr := newTestNewDeploy(t)
	mgr.instanceID = "next"
	fn := newTestNewDeployFunction()
	fn.UID = "owner"
	env := newTestNewDeployEnv()
	env.Annotations = map[string]string{"keep": "yes"}
	env.Labels = map[string]string{"env": "original"}
	fn.Spec.EnvFrom = []apiv1.EnvFromSource{{ConfigMapRef: &apiv1.ConfigMapEnvSource{Name: "settings"}}}
	labels := map[string]string{fv1.FUNCTION_UID: string(fn.UID)}
	annotations := map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: mgr.instanceID}
	cm := &apiv1.ConfigMap{Name: "settings", Namespace: fn.Namespace, ResourceVersion: "revision"}
	mgr.kubernetesClient = fake.NewSimpleClientset(cm)
	desired, err := mgr.getDeploymentSpec(ctx, fn, env, nil, fn.Name, fn.Namespace, labels, annotations)
	require.NoError(t, err)
	digest := desired.Spec.Template.Annotations[util.ConfigRevisionAnnotation]
	require.NotEmpty(t, digest)
	assert.Equal(t, map[string]string{"keep": "yes"}, env.Annotations)
	assert.Equal(t, map[string]string{"env": "original"}, env.Labels)
	old := desired.DeepCopy()
	old.Namespace = fn.Namespace
	old.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] = "previous"
	old.Spec.Template.Annotations = map[string]string{"keep": "yes", util.ConfigRevisionAnnotation: "outdated"}
	mgr.kubernetesClient = fake.NewSimpleClientset(cm, old)
	got, _, err := mgr.createOrGetDeployment(ctx, fn, env, fn.Name, labels, annotations, fn.Namespace)
	require.NoError(t, err)
	assert.Equal(t, digest, got.Spec.Template.Annotations[util.ConfigRevisionAnnotation])
	assert.Equal(t, "yes", got.Spec.Template.Annotations["keep"])
}

func TestNewDeployResourceIsolation(t *testing.T) {
	t.Parallel()
	mgr := newTestNewDeploy(t)
	env := newTestNewDeployEnv()
	env.Spec.Resources.Requests = apiv1.ResourceList{apiv1.ResourceCPU: resource.MustParse("100m")}
	env.Spec.Resources.Limits = apiv1.ResourceList{apiv1.ResourceMemory: resource.MustParse("128Mi")}
	before := env.DeepCopy()
	first := newTestNewDeployFunction()
	first.Spec.Resources.Requests = apiv1.ResourceList{apiv1.ResourceCPU: resource.MustParse("500m")}
	first.Spec.Resources.Limits = apiv1.ResourceList{apiv1.ResourceMemory: resource.MustParse("512Mi")}
	got := mgr.getResources(env, first)
	assert.Equal(t, first.Spec.Resources, got)
	assert.Equal(t, before.Spec.Resources, env.Spec.Resources)
	second := newTestNewDeployFunction()
	assert.Equal(t, before.Spec.Resources, mgr.getResources(env, second))
	delete(got.Requests, apiv1.ResourceCPU)
	assert.Equal(t, before.Spec.Resources, env.Spec.Resources)
}

func TestDeploymentCreateRaceTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		mgr := newTestNewDeploy(t)
		mgr.instanceID = "executor"
		winner := &appsv1.Deployment{Name: "worker", Namespace: "default", UID: "winner", Annotations: map[string]string{fv1.EXECUTOR_INSTANCEID_LABEL: mgr.instanceID}}
		winner.Spec.Replicas = new(int32(1))
		client := fake.NewClientset(winner)
		mgr.kubernetesClient = client
		first := true
		client.PrependReactor("get", "deployments", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if first {
				first = false
				return true, nil, apierrors.NewNotFound(a.GetResource().GroupResource(), winner.Name)
			}
			return false, nil, nil
		})
		_, createdUID, err := mgr.createOrGetDeployment(t.Context(), newTestNewDeployFunction(), newTestNewDeployEnv(), winner.Name, nil, winner.Annotations, winner.Namespace)
		require.ErrorIs(t, err, util.ErrDeploymentNotAvailable)
		assert.Empty(t, createdUID)
		assert.ErrorIs(t, err, util.ErrDeploymentWaitTimeout)
		assert.False(t, destroyOnCreateError(err), "a losing create must never remove the winner on timeout")
	})
}

func TestCreateRollbackOwnership(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"service read", "deployment create", "readiness timeout"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				mgr := newTestNewDeploy(t)
				fn := newTestNewDeployFunction()

				fn.UID = "abcdef01-2345-6789-abcd-ef0123456789"
				mgr.nsResolver = utils.DefaultNSResolver()
				mgr.fissionClient = fissionfake.NewSimpleClientset(fn, newTestNewDeployEnv())
				client := fake.NewClientset()
				mgr.kubernetesClient = client
				mgr.hpaops = hpautils.NewHpaOperations(mgr.logger, client, "executor")
				fail := func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewTimeoutError("API unavailable", 1)
				}
				switch failure {
				case "service read":
					client.PrependReactor("get", "services", fail)
				case "deployment create":
					ns := mgr.nsResolver.GetFunctionNS(fn.Namespace)
					_, err := client.CoreV1().Services(ns).Create(t.Context(), &apiv1.Service{Name: mgr.getObjName(fn), Namespace: ns, UID: "prior"}, metav1.CreateOptions{})
					require.NoError(t, err)
					client.PrependReactor("create", "deployments", fail)
				case "readiness timeout":
					client.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
						action, ok := a.(k8stesting.CreateAction)
						require.True(t, ok)
						obj, ok := action.GetObject().(metav1.Object)
						require.True(t, ok)
						switch a.GetResource().Resource {
						case "services":
							obj.SetUID("created-service")
						case "deployments":
							obj.SetUID("created-deployment")
						}
						return false, nil, nil
					})
				}
				_, err := mgr.fnCreate(t.Context(), fn)
				require.Error(t, err)
				synctest.Wait()
				if failure == "readiness timeout" {
					require.ErrorIs(t, err, util.ErrDeploymentNotAvailable)
				} else {
					require.ErrorContains(t, err, "API unavailable")
				}
				var deleted []string
				for _, a := range client.Actions() {
					if a.GetVerb() != "delete" {
						continue
					}
					kind := a.GetResource().Resource
					deleted = append(deleted, kind)
					action, ok := a.(k8stesting.DeleteAction)
					require.True(t, ok)
					opts := action.GetDeleteOptions()
					if assert.NotNil(t, opts.Preconditions, kind) && assert.NotNil(t, opts.Preconditions.UID, kind) {
						assert.Equal(t, map[string]string{"services": "created-service", "deployments": "created-deployment"}[kind], string(*opts.Preconditions.UID))
					}
				}
				if failure == "readiness timeout" {
					assert.ElementsMatch(t, []string{"services", "deployments"}, deleted)
				} else {
					assert.Empty(t, deleted)
				}
			})
		})
	}
}

// A runtime pod override is merged after the fetcher is added. Both
// generated hooks must use the same final deadline.
func TestPodGraceOverride(t *testing.T) {
	t.Parallel()
	deploy := newTestNewDeploy(t)
	env := newTestNewDeployEnv()
	env.Spec.TerminationGracePeriod = new(int64(90))
	env.Spec.Runtime.PodSpec = &apiv1.PodSpec{TerminationGracePeriodSeconds: new(int64(6))}
	fn := newTestNewDeployFunction()
	dep, err := deploy.getDeploymentSpec(t.Context(), fn, env, nil, fn.Name, fn.Namespace, nil, nil)
	require.NoError(t, err)
	pod := dep.Spec.Template.Spec
	require.Equal(t, int64(6), *pod.TerminationGracePeriodSeconds)
	require.Len(t, pod.Containers, 2)
	for _, c := range pod.Containers {
		require.NotNil(t, c.Lifecycle)
		require.NotNil(t, c.Lifecycle.PreStop)
		require.NotNil(t, c.Lifecycle.PreStop.Sleep)
		assert.Equal(t, int64(3), c.Lifecycle.PreStop.Sleep.Seconds, c.Name)
	}
}
