// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package canaryconfig

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/driver/dummy"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func newCanary() *fv1.CanaryConfig {
	return &fv1.CanaryConfig{
		Name: "canary", Namespace: "default",
		Spec: fv1.CanaryConfigSpec{
			Trigger:                 "route",
			NewFunction:             "new",
			OldFunction:             "old",
			WeightIncrement:         10,
			WeightIncrementDuration: "2m",
			FailureThreshold:        10,
		},
		Status: fv1.CanaryConfigStatus{Status: "succeeded"},
	}
}

// setCanaryClient installs a fake clientset as the CLI's default client and
// returns it so the test can read resources back.
func setCanaryClient(objs ...*fv1.CanaryConfig) *fissionfake.Clientset {
	// NewSimpleClientset (legacy tracker) supports Update without an SSA schema;
	// NewClientset fails Update for fission CRs (no applyconfigs generated) with a
	// structured-merge-diff error. See kubernetes/kubernetes#126850.
	rs := make([]runtime.Object, 0, len(objs))
	for _, o := range objs {
		rs = append(rs, o)
	}
	fc := fissionfake.NewSimpleClientset(rs...) //nolint:staticcheck
	cmd.ResetClientsetForTest()
	cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: "default"})
	return fc
}

func TestCanaryUpdateResetsStatusOnChange(t *testing.T) {
	cfg := newCanary()
	cfg.Generation = 2
	cfg.Status.Conditions = []metav1.Condition{
		{Type: fv1.CanaryConfigConditionReady, Status: metav1.ConditionTrue, ObservedGeneration: 1},
		{Type: fv1.CanaryConfigConditionProgressing, Status: metav1.ConditionFalse, ObservedGeneration: 1},
		{Type: "External", Status: metav1.ConditionTrue},
	}
	fc := setCanaryClient(cfg)

	in := dummy.TestFlagSet()
	in.SetString(flagkey.CanaryName, "canary")
	in.SetInt(flagkey.CanaryWeightIncrement, 20) // changed from 10
	in.SetInt(flagkey.CanaryFailureThreshold, 10)
	in.SetString(flagkey.CanaryIncrementInterval, "2m")

	require.NoError(t, Update(in))

	got, err := fc.CoreV1().CanaryConfigs("default").Get(t.Context(), "canary", metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, got.Status.Conditions, 1)
	assert.Equal(t, "External", got.Status.Conditions[0].Type)
	assert.Equal(t, 20, got.Spec.WeightIncrement, "weight increment should be updated")
	assert.Equal(t, fv1.CanaryConfigStatusPending, got.Status.Status,
		"a changed canary config must reset status to pending so the controller re-evaluates")
}

func TestCanaryUpdateNoChangeKeepsStatus(t *testing.T) {
	fc := setCanaryClient(newCanary())

	in := dummy.TestFlagSet()
	in.SetString(flagkey.CanaryName, "canary")
	in.SetInt(flagkey.CanaryWeightIncrement, 10) // same as existing
	in.SetInt(flagkey.CanaryFailureThreshold, 10)
	in.SetString(flagkey.CanaryIncrementInterval, "2m")

	require.NoError(t, Update(in))

	got, err := fc.CoreV1().CanaryConfigs("default").Get(t.Context(), "canary", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "succeeded", got.Status.Status, "no spec change must leave status untouched")
}

func TestCanaryUpdateOnlySetFlagsMutate(t *testing.T) {
	fc := setCanaryClient(newCanary()) // step=10, threshold=10, duration=2m

	in := dummy.TestFlagSet()
	in.SetString(flagkey.CanaryName, "canary")
	in.SetInt(flagkey.CanaryFailureThreshold, 5) // only this flag is provided

	require.NoError(t, Update(in))

	got, err := fc.CoreV1().CanaryConfigs("default").Get(t.Context(), "canary", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, 5, got.Spec.FailureThreshold, "the set flag should change")
	assert.Equal(t, 10, got.Spec.WeightIncrement, "an unset flag must not be clobbered with its default")
	assert.Equal(t, "2m", got.Spec.WeightIncrementDuration, "an unset flag must not be clobbered with its default")
	assert.Equal(t, fv1.CanaryConfigStatusPending, got.Status.Status)
}

func TestCanaryUpdateInvalidIntervalErrors(t *testing.T) {
	setCanaryClient(newCanary())

	in := dummy.TestFlagSet()
	in.SetString(flagkey.CanaryName, "canary")
	in.SetString(flagkey.CanaryIncrementInterval, "not-a-duration")

	require.Error(t, Update(in))
}

func TestCanaryUpdateMissingConfigErrors(t *testing.T) {
	setCanaryClient() // empty clientset

	in := dummy.TestFlagSet()
	in.SetString(flagkey.CanaryName, "absent")
	in.SetString(flagkey.CanaryIncrementInterval, "2m")

	require.Error(t, Update(in))
}

func TestCanaryUpdateConflict(t *testing.T) {
	for _, tc := range []struct {
		name, subresource string
		change            func(*fv1.CanaryConfig)
		wantErr           bool
		wantStatus        string
	}{
		{"spec edit", "", func(c *fv1.CanaryConfig) { c.Spec.FailureThreshold = 5 }, false, "pending"},
		{"converged", "", func(c *fv1.CanaryConfig) { c.Spec.WeightIncrement = 20 }, false, "succeeded"},
		{"replacement", "status", func(c *fv1.CanaryConfig) { c.UID = "new" }, true, "succeeded"},
		{"new generation", "status", func(c *fv1.CanaryConfig) { c.Generation++ }, true, "succeeded"},
		{"abort", "status", func(c *fv1.CanaryConfig) { c.Status.Status = "aborted" }, true, "aborted"},
		{"controller completed", "status", func(c *fv1.CanaryConfig) {
			c.Status.Conditions = []metav1.Condition{{Type: fv1.CanaryConfigConditionReady, ObservedGeneration: c.Generation, Status: metav1.ConditionTrue}}
		}, false, "succeeded"},
		{"metadata", "status", func(c *fv1.CanaryConfig) { c.Labels = map[string]string{"owner": "new"} }, false, "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newCanary()
			cfg.UID = "original"
			cfg.Generation = 2
			fc := setCanaryClient(cfg)
			t.Cleanup(cmd.ResetClientsetForTest)
			conflicted := false
			fc.PrependReactor("update", "canaryconfigs", func(a ktesting.Action) (bool, runtime.Object, error) {
				if conflicted || a.GetSubresource() != tc.subresource {
					return false, nil, nil
				}
				conflicted = true
				gvr := a.GetResource()
				obj, err := fc.Tracker().Get(gvr, cfg.Namespace, cfg.Name)
				require.NoError(t, err)
				live, ok := obj.(*fv1.CanaryConfig)
				require.True(t, ok)
				tc.change(live)
				require.NoError(t, fc.Tracker().Update(gvr, live, cfg.Namespace))
				return true, nil, apierrors.NewConflict(gvr.GroupResource(), cfg.Name, errors.New("concurrent write"))
			})
			in := dummy.TestFlagSetWith(dummy.String(flagkey.CanaryName, cfg.Name), dummy.String(flagkey.Namespace, cfg.Namespace), dummy.Int(flagkey.CanaryWeightIncrement, 20))
			err := Update(in)
			require.True(t, conflicted)
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			got, err := fc.CoreV1().CanaryConfigs(cfg.Namespace).Get(t.Context(), cfg.Name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, tc.wantStatus, got.Status.Status)
			assert.Equal(t, 20, got.Spec.WeightIncrement)
			if tc.name == "spec edit" {
				assert.Equal(t, 5, got.Spec.FailureThreshold)
			}
			if tc.name == "metadata" {
				assert.Equal(t, "new", got.Labels["owner"])
			}
		})
	}
}
