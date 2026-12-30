// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package functionalias

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func newAlias() *fv1.FunctionAlias {
	return &fv1.FunctionAlias{
		Name: "prod", Namespace: "default",
		Spec: fv1.FunctionAliasSpec{
			FunctionName: "hello",
			Version:      "hello-v1",
		},
	}
}

// setAliasClient installs a fake clientset as the CLI's default client and
// returns it so the test can read resources back. NewSimpleClientset (legacy
// tracker) supports Update without an SSA schema; NewClientset fails Update
// for fission CRs (no applyconfigs generated) — see canaryconfig's identical
// helper for the upstream issue reference.
func setAliasClient(objs ...*fv1.FunctionAlias) versioned.Interface {
	rs := make([]runtime.Object, 0, len(objs))
	for _, o := range objs {
		rs = append(rs, o)
	}
	fc := fissionfake.NewSimpleClientset(rs...) //nolint:staticcheck
	cmd.ResetClientsetForTest()
	cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: "default"})
	return fc
}

func TestAliasUpdateOnlySetFlagsMutate(t *testing.T) {
	fc := setAliasClient(newAlias()) // version=hello-v1

	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, "prod")
	// no other flags set

	require.NoError(t, Update(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "hello-v1", got.Spec.Version, "an unset flag must not clobber the existing target")
	assert.Nil(t, got.Spec.Weight)
}

func TestAliasUpdateVersionClearsPackageDigest(t *testing.T) {
	alias := newAlias()
	alias.Spec.Version = ""
	alias.Spec.PackageDigest = "sha256:" + fixedDigest()
	fc := setAliasClient(alias)

	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, "prod")
	in.SetString(flagkey.AliasVersion, "hello-v2")

	require.NoError(t, Update(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "hello-v2", got.Spec.Version)
	assert.Empty(t, got.Spec.PackageDigest, "setting --version must clear a previously set --package-digest (XOR pin)")
}

func TestAliasUpdatePackageDigestClearsVersion(t *testing.T) {
	fc := setAliasClient(newAlias()) // version=hello-v1, no digest

	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, "prod")
	digest := "sha256:" + fixedDigest()
	in.SetString(flagkey.AliasPackageDigest, digest)

	require.NoError(t, Update(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, digest, got.Spec.PackageDigest)
	assert.Empty(t, got.Spec.Version, "setting --package-digest must clear a previously set --version (XOR pin)")
}

func TestAliasUpdateWeightAndSecondaryVersion(t *testing.T) {
	fc := setAliasClient(newAlias())

	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, "prod")
	in.SetInt(flagkey.AliasWeight, 80)
	in.SetString(flagkey.AliasSecondaryVersion, "hello-v2")

	require.NoError(t, Update(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, got.Spec.Weight)
	assert.Equal(t, 80, *got.Spec.Weight)
	assert.Equal(t, "hello-v2", got.Spec.SecondaryVersion)
}

func TestAliasUpdateClearWeightDropsSplit(t *testing.T) {
	alias := newAlias()
	alias.Spec.Weight = new(50)
	alias.Spec.SecondaryVersion = "hello-v2"
	fc := setAliasClient(alias)

	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, "prod")
	in.SetBool(flagkey.AliasClearWeight, true)

	require.NoError(t, Update(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Nil(t, got.Spec.Weight)
	assert.Empty(t, got.Spec.SecondaryVersion)
}

func TestAliasUpdateClearWeightWinsOverWeightInSameCall(t *testing.T) {
	fc := setAliasClient(newAlias())

	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, "prod")
	in.SetInt(flagkey.AliasWeight, 30)
	in.SetString(flagkey.AliasSecondaryVersion, "hello-v2")
	in.SetBool(flagkey.AliasClearWeight, true)

	require.NoError(t, Update(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Nil(t, got.Spec.Weight, "--clear-weight must win over --weight passed in the same call")
	assert.Empty(t, got.Spec.SecondaryVersion)
}

func TestAliasUpdateMissingAliasErrors(t *testing.T) {
	setAliasClient() // empty clientset

	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, "absent")

	require.Error(t, Update(in))
}

func TestAliasUpdateWaitSucceedsWhenAlreadyResolved(t *testing.T) {
	alias := newAlias() // version=hello-v1
	alias.Status.Conditions = []metav1.Condition{
		{Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionTrue, Reason: fv1.FunctionAliasReasonResolved},
	}
	alias.Status.ResolvedVersion = "hello-v1"
	setAliasClient(alias)

	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, "prod")
	in.SetString(flagkey.AliasVersion, "hello-v1") // no-op change, resolver already converged
	in.SetBool(flagkey.AliasWait, true)
	in.SetDuration(flagkey.WaitTimeout, time.Second)

	require.NoError(t, Update(in))
}

func TestAliasUpdateWaitTimesOutWhenUnresolved(t *testing.T) {
	alias := newAlias()
	alias.Status.Conditions = []metav1.Condition{
		{Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionFalse, Reason: fv1.FunctionAliasReasonVersionNotFound},
	}
	setAliasClient(alias)

	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, "prod")
	in.SetString(flagkey.AliasVersion, "hello-v2")
	in.SetBool(flagkey.AliasWait, true)
	in.SetDuration(flagkey.WaitTimeout, 20*time.Millisecond)

	err := Update(in)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timed out")
}

func fixedDigest() string {
	return "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcd"
}

func TestAliasWaitAfterWrite(t *testing.T) {
	for _, change := range []string{"stale", "replacement", "repoint", "deleting", "missing version", "deleted", "converged"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				alias := resolvedAlias("hello-v1")
				alias.UID = "original"
				alias.Generation = 1
				alias.Status.Conditions[0].ObservedGeneration = 1
				fc := fissionfake.NewSimpleClientset(alias) //nolint:staticcheck
				cmd.ResetClientsetForTest()
				cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: alias.Namespace})
				var saved *fv1.FunctionAlias
				fc.PrependReactor("update", "functionaliases", func(a ktesting.Action) (bool, runtime.Object, error) {
					action, ok := a.(ktesting.UpdateAction)
					require.True(t, ok)
					obj, ok := action.GetObject().(*fv1.FunctionAlias)
					require.True(t, ok)
					saved = obj.DeepCopy()
					saved.Generation++
					return true, saved.DeepCopy(), nil
				})
				polls := 0
				fc.PrependReactor("get", "functionaliases", func(a ktesting.Action) (bool, runtime.Object, error) {
					if saved == nil {
						return false, nil, nil
					}
					polls++
					if change == "deleted" {
						return true, nil, apierrors.NewNotFound(a.GetResource().GroupResource(), saved.Name)
					}
					next := saved.DeepCopy()
					if change == "stale" || (change == "converged" && polls == 1) {
						return true, next, nil
					}
					switch change {
					case "replacement":
						next.UID = "replacement"
					case "repoint":
						next.Generation++
					case "deleting":
						now := metav1.Now()
						next.DeletionTimestamp = &now
					case "missing version":
						next.Status.ResolvedVersion = ""
					default:
						next.Status.ResolvedVersion = "hello-v2"
					}
					next.Status.Conditions[0].ObservedGeneration = next.Generation
					return true, next, nil
				})
				in := dummy.TestFlagSet()
				in.SetString(flagkey.AliasName, "prod")
				in.SetString(flagkey.AliasPackageDigest, "sha256:"+strings.Repeat("b", 64))
				in.SetBool(flagkey.AliasWait, true)
				in.SetDuration(flagkey.WaitTimeout, 3*time.Second)
				err := Update(in)
				switch change {
				case "converged":
					require.NoError(t, err)
					assert.Equal(t, 2, polls)
				case "stale", "missing version":
					require.ErrorContains(t, err, "timed out")
				default:
					require.Error(t, err)
					assert.Equal(t, 1, polls)
				}
			})
		})
	}
}

func TestAliasUpdateConflict(t *testing.T) {
	original := newAlias()
	original.UID = "first"
	original.ResourceVersion = "one"
	fc := fissionfake.NewSimpleClientset(original) //nolint:staticcheck
	cmd.ResetClientsetForTest()
	cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: original.Namespace})
	writes := 0
	fc.PrependReactor("update", "functionaliases", func(a ktesting.Action) (bool, runtime.Object, error) {
		writes++
		if writes != 1 {
			return false, nil, nil
		}
		next := original.DeepCopy()
		next.UID = "second"
		next.ResourceVersion = "two"
		require.NoError(t, fc.Tracker().Update(a.GetResource(), next, next.Namespace))
		return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), next.Name, errors.New("replaced"))
	})
	in := dummy.TestFlagSet()
	in.SetString(flagkey.AliasName, original.Name)
	in.SetString(flagkey.AliasVersion, "hello-v2")
	require.ErrorContains(t, Update(in), "replaced")
	assert.Equal(t, 1, writes)
}
