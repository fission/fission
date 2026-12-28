// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package environment

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/driver/dummy"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func baseEnv() *fv1.Environment {
	return &fv1.Environment{
		Name: "e", Namespace: "default",
		Spec: fv1.EnvironmentSpec{
			Version: 2,
			Runtime: fv1.Runtime{Image: "old-image", Container: &v1.Container{Name: "e"}},
		},
	}
}

func TestUpdateExistingEnvironmentWithCmd(t *testing.T) {
	t.Parallel()

	t.Run("set variables without a runtime container", func(t *testing.T) {
		t.Parallel()
		env := baseEnv()
		env.Spec.Runtime.Container = nil
		in := dummy.TestFlagSet()
		in.SetStringSlice(flagkey.EnvRuntime, []string{"A=1"})
		got, err := updateExistingEnvironmentWithCmd(env, in)
		require.NoError(t, err)
		require.NotNil(t, got.Spec.Runtime.Container)
		assert.Equal(t, []v1.EnvVar{{Name: "A", Value: "1"}}, got.Spec.Runtime.Container.Env)
	})

	t.Run("updates scalar fields", func(t *testing.T) {
		t.Parallel()
		in := dummy.TestFlagSet()
		in.SetString(flagkey.EnvImage, "new-image")
		in.SetInt(flagkey.EnvPoolsize, 5)
		in.SetInt64(flagkey.EnvGracePeriod, int64(42))
		in.SetBool(flagkey.EnvKeeparchive, true)
		in.SetString(flagkey.EnvImagePullSecret, "regcred")

		got, err := updateExistingEnvironmentWithCmd(baseEnv(), in)
		require.NoError(t, err)
		assert.Equal(t, "new-image", got.Spec.Runtime.Image)
		assert.Equal(t, 5, got.Spec.Poolsize)
		require.NotNil(t, got.Spec.TerminationGracePeriod)
		assert.Equal(t, int64(42), *got.Spec.TerminationGracePeriod)
		assert.True(t, got.Spec.KeepArchive)
		assert.Equal(t, "regcred", got.Spec.ImagePullSecret)
	})

	t.Run("explicit zero grace period is preserved, not dropped to the default", func(t *testing.T) {
		t.Parallel()
		in := dummy.TestFlagSet()
		in.SetInt64(flagkey.EnvGracePeriod, int64(0))

		got, err := updateExistingEnvironmentWithCmd(baseEnv(), in)
		require.NoError(t, err)
		// The pointer field is the whole mechanism: a non-nil 0 marshals as
		// `"terminationGracePeriod":0` and the apiserver keeps it, where the
		// previous int64+omitempty dropped it and served back 90.
		require.NotNil(t, got.Spec.TerminationGracePeriod)
		assert.Zero(t, *got.Spec.TerminationGracePeriod)
	})

	t.Run("grace period untouched when the flag is not set", func(t *testing.T) {
		t.Parallel()
		in := dummy.TestFlagSet()
		in.SetString(flagkey.EnvImage, "new-image")

		got, err := updateExistingEnvironmentWithCmd(baseEnv(), in)
		require.NoError(t, err)
		assert.Nil(t, got.Spec.TerminationGracePeriod,
			"an unrelated update must not materialize a grace value the user never set")
	})

	t.Run("runtime env vars parsed", func(t *testing.T) {
		t.Parallel()
		in := dummy.TestFlagSet()
		in.SetStringSlice(flagkey.EnvRuntime, []string{"A=1", "B=2"})
		got, err := updateExistingEnvironmentWithCmd(baseEnv(), in)
		require.NoError(t, err)
		require.Len(t, got.Spec.Runtime.Container.Env, 2)
		assert.Equal(t, "A", got.Spec.Runtime.Container.Env[0].Name)
	})

	t.Run("cpu limit defaults to request when only min set", func(t *testing.T) {
		t.Parallel()
		in := dummy.TestFlagSet()
		in.SetInt(flagkey.RuntimeMincpu, 100)
		got, err := updateExistingEnvironmentWithCmd(baseEnv(), in)
		require.NoError(t, err)
		req := got.Spec.Resources.Requests[v1.ResourceCPU]
		lim := got.Spec.Resources.Limits[v1.ResourceCPU]
		assert.Equal(t, 0, req.Cmp(lim), "limit should default to request")
	})

	t.Run("mincpu greater than maxcpu errors", func(t *testing.T) {
		t.Parallel()
		in := dummy.TestFlagSet()
		in.SetInt(flagkey.RuntimeMincpu, 200)
		in.SetInt(flagkey.RuntimeMaxcpu, 100)
		_, err := updateExistingEnvironmentWithCmd(baseEnv(), in)
		require.Error(t, err)
	})

	t.Run("builder on a v1 environment errors", func(t *testing.T) {
		t.Parallel()
		env := baseEnv()
		env.Spec.Version = 1
		in := dummy.TestFlagSet()
		in.SetString(flagkey.EnvBuilderImage, "builder:latest")
		_, err := updateExistingEnvironmentWithCmd(env, in)
		require.Error(t, err)
	})

	t.Run("runtime class set when flag given", func(t *testing.T) {
		t.Parallel()
		in := dummy.TestFlagSet()
		in.SetString(flagkey.EnvRuntimeClass, "kata")

		got, err := updateExistingEnvironmentWithCmd(baseEnv(), in)
		require.NoError(t, err)
		require.NotNil(t, got.Spec.RuntimeClassName)
		assert.Equal(t, "kata", *got.Spec.RuntimeClassName)
	})

	t.Run("runtime class empty string clears an existing value", func(t *testing.T) {
		t.Parallel()
		env := baseEnv()
		existing := "gvisor"
		env.Spec.RuntimeClassName = &existing

		in := dummy.TestFlagSet()
		in.SetString(flagkey.EnvRuntimeClass, "")

		got, err := updateExistingEnvironmentWithCmd(env, in)
		require.NoError(t, err)
		assert.Nil(t, got.Spec.RuntimeClassName,
			"empty string is the un-opt path and must clear the field, not leave it untouched")
	})

	t.Run("runtime class untouched when the flag is not set", func(t *testing.T) {
		t.Parallel()
		env := baseEnv()
		existing := "gvisor"
		env.Spec.RuntimeClassName = &existing

		in := dummy.TestFlagSet()
		in.SetString(flagkey.EnvImage, "new-image")

		got, err := updateExistingEnvironmentWithCmd(env, in)
		require.NoError(t, err)
		require.NotNil(t, got.Spec.RuntimeClassName)
		assert.Equal(t, "gvisor", *got.Spec.RuntimeClassName)
	})
}

func TestEnvironmentUpdateResources(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		flag      dummy.Flag
		wantCPU   string
		wantError bool
	}{
		{"image only", dummy.String(flagkey.EnvImage, "new-image"), "100m", false},
		{"raise request", dummy.Int(flagkey.RuntimeMincpu, 200), "200m", false},
		{"above existing limit", dummy.Int(flagkey.RuntimeMincpu, 600), "", true},
		{"below existing request", dummy.Int(flagkey.RuntimeMaxcpu, 50), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := baseEnv()
			env.Spec.Resources.Requests = v1.ResourceList{v1.ResourceCPU: resource.MustParse("100m"), v1.ResourceMemory: resource.MustParse("128Mi")}
			env.Spec.Resources.Limits = v1.ResourceList{v1.ResourceCPU: resource.MustParse("500m"), v1.ResourceEphemeralStorage: resource.MustParse("1Gi")}
			want := env.Spec.Resources.DeepCopy()
			got, err := updateExistingEnvironmentWithCmd(env, dummy.TestFlagSetWith(tc.flag))
			if tc.wantError {
				require.Error(t, err)
				assert.Equal(t, *want, env.Spec.Resources)
				return
			}
			require.NoError(t, err)
			want.Requests[v1.ResourceCPU] = resource.MustParse(tc.wantCPU)
			assert.Equal(t, *want, got.Spec.Resources)
		})
	}
}

func TestEnvironmentConflict(t *testing.T) {
	// The CLI clientset is process-wide.
	for _, tc := range []struct {
		name       string
		replace    bool
		lowerLimit bool
		wantErr    string
	}{
		{name: "concurrent pool size"},
		{name: "same name replacement", replace: true, wantErr: "was replaced"},
		{name: "lowered limit", lowerLimit: true, wantErr: "minCPU"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := baseEnv()
			env.UID = "original"
			client := fissionfake.NewClientset(env)
			cmd.ResetClientsetForTest()
			t.Cleanup(cmd.ResetClientsetForTest)
			cmd.SetClientset(cmd.Client{FissionClientSet: client, Namespace: env.Namespace})
			attempts := 0
			client.PrependReactor("update", "environments", func(action ktesting.Action) (bool, runtime.Object, error) {
				attempts++
				if attempts > 1 {
					return false, nil, nil
				}
				next := env.DeepCopy()
				next.Spec.Poolsize = 7
				next.ResourceVersion = "2"
				if tc.replace {
					next.UID = "replacement"
				}
				if tc.lowerLimit {
					next.Spec.Resources.Limits = v1.ResourceList{v1.ResourceCPU: resource.MustParse("50m")}
				}
				gvr := action.GetResource()
				require.NoError(t, client.Tracker().Update(gvr, next, env.Namespace))
				return true, nil, apierrors.NewConflict(gvr.GroupResource(), env.Name, errors.New("changed"))
			})
			in := dummy.TestFlagSetWith(dummy.String(flagkey.EnvName, env.Name), dummy.String(flagkey.Namespace, env.Namespace), dummy.String(flagkey.EnvImage, "new-image"))
			in.SetInt(flagkey.RuntimeMincpu, 100)
			err := Update(in)
			got, getErr := client.CoreV1().Environments(env.Namespace).Get(t.Context(), env.Name, metav1.GetOptions{})
			require.NoError(t, getErr)
			assert.Equal(t, 7, got.Spec.Poolsize)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Equal(t, 1, attempts)
				assert.Equal(t, "old-image", got.Spec.Runtime.Image)
			} else {
				require.NoError(t, err)
				assert.Equal(t, 2, attempts)
				assert.Equal(t, "new-image", got.Spec.Runtime.Image)
			}
		})
	}
}
