// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package function

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/driver/dummy"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

// aliasForRollback is name-pinned at hello-v3, with a two-entry History
// (most recent last, per the FunctionAliasStatus.History contract) recording
// hello-v1 then hello-v2 as prior targets — so a bare `fn rollback` (no
// --to) lands on hello-v2.
func aliasForRollback() *fv1.FunctionAlias {
	return &fv1.FunctionAlias{
		Name: "prod", Namespace: "default",
		Spec: fv1.FunctionAliasSpec{
			FunctionName: "hello",
			Version:      "hello-v3",
		},
		Status: fv1.FunctionAliasStatus{
			ResolvedVersion: "hello-v3",
			History: []fv1.AliasTargetRecord{
				{Version: "hello-v1", SwitchedAt: metav1.Now()},
				{Version: "hello-v2", SwitchedAt: metav1.Now()},
			},
		},
	}
}

func setRollbackClient(objs ...runtime.Object) *fissionfake.Clientset {
	fc := fissionfake.NewSimpleClientset(objs...) //nolint:staticcheck
	cmd.ResetClientsetForTest()
	cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: "default"})
	return fc
}

func rollbackFlags(fnName, aliasName string) dummy.Cli {
	in := dummy.TestFlagSet()
	in.SetString(flagkey.FnName, fnName)
	in.SetString(flagkey.FnRollbackAlias, aliasName)
	return in
}

func TestRollbackToLastHistoryEntry(t *testing.T) {
	fc := setRollbackClient(aliasForRollback())

	in := rollbackFlags("hello", "prod")
	require.NoError(t, Rollback(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "hello-v2", got.Spec.Version, "no --to must roll back to History's last (most recent previous) entry")
	assert.Empty(t, got.Spec.PackageDigest)
}

func TestRollbackToExplicitTarget(t *testing.T) {
	fc := setRollbackClient(aliasForRollback())

	in := rollbackFlags("hello", "prod")
	in.SetString(flagkey.FnRollbackTo, "hello-v1")
	require.NoError(t, Rollback(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "hello-v1", got.Spec.Version, "--to must win over History")
}

func TestRollbackEmptyHistoryErrorsWithoutTo(t *testing.T) {
	alias := aliasForRollback()
	alias.Status.History = nil
	setRollbackClient(alias)

	in := rollbackFlags("hello", "prod")
	err := Rollback(in)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no previous target recorded")
	assert.Contains(t, err.Error(), "fission fn versions --name hello", "must point the user at how to find a --to target")
}

func TestRollbackWrongFunctionErrors(t *testing.T) {
	alias := aliasForRollback() // Spec.FunctionName == "hello"
	setRollbackClient(alias)

	in := rollbackFlags("other-function", "prod")
	err := Rollback(in)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `targets function "hello"`)

	// And the alias must be untouched.
	fc := setRollbackClient(alias)
	got, getErr := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, "hello-v3", got.Spec.Version)
}

func TestRollbackSpecManagedWarnsAndErrorsWithoutDetach(t *testing.T) {
	alias := aliasForRollback()
	alias.Annotations = map[string]string{spec.FISSION_DEPLOYMENT_UID_KEY: "deploy-uid-1"}
	fc := setRollbackClient(alias)

	in := rollbackFlags("hello", "prod")
	err := Rollback(in)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fission spec")
	assert.Contains(t, err.Error(), "--detach")

	got, getErr := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, "hello-v3", got.Spec.Version, "spec-managed alias must not be repointed without --detach")
	assert.Equal(t, "deploy-uid-1", got.Annotations[spec.FISSION_DEPLOYMENT_UID_KEY])
}

// rollbackTargetVersion builds the FunctionVersion aliasForRollback()'s bare
// (no --to) rollback lands on -- hello-v2, per the History last-entry
// contract -- carrying the env-observation fields warnEnvDrift reads.
func rollbackTargetVersion(envObservedGen int64) *fv1.FunctionVersion {
	return &fv1.FunctionVersion{
		Name: "hello-v2", Namespace: "default",
		Spec: fv1.FunctionVersionSpec{
			FunctionName:          "hello",
			Sequence:              2,
			EnvObservedGeneration: envObservedGen,
			Snapshot:              fv1.FunctionSpec{Environment: fv1.EnvironmentReference{Name: "nodejs"}},
		},
	}
}

func rollbackEnvironment(generation int64) *fv1.Environment {
	return &fv1.Environment{
		Name: "nodejs", Namespace: "default", Generation: generation,
	}
}

func TestRollbackWarnsOnEnvDrift(t *testing.T) {
	setRollbackClient(aliasForRollback(), rollbackTargetVersion(1), rollbackEnvironment(2))

	in := rollbackFlags("hello", "prod")
	out := captureStdout(t, func() error { return Rollback(in) })

	assert.Contains(t, out, "WARNING")
	assert.Contains(t, out, "hello-v2")
	assert.Contains(t, out, "generation 1")
	assert.Contains(t, out, "generation 2")
}

func TestRollbackNoWarningWhenEnvGenerationMatches(t *testing.T) {
	setRollbackClient(aliasForRollback(), rollbackTargetVersion(2), rollbackEnvironment(2))

	in := rollbackFlags("hello", "prod")
	out := captureStdout(t, func() error { return Rollback(in) })

	assert.False(t, strings.Contains(out, "WARNING"), "no drift; no warning expected:\n%s", out)
}

func TestRollbackNoWarningWhenTargetVersionMissing(t *testing.T) {
	// No FunctionVersion object for hello-v2 at all -- not assessable, must
	// not error or warn.
	setRollbackClient(aliasForRollback())

	in := rollbackFlags("hello", "prod")
	out := captureStdout(t, func() error { return Rollback(in) })

	assert.False(t, strings.Contains(out, "WARNING"), "missing target version is not assessable:\n%s", out)
}

func TestRollbackNoWarningWhenEnvironmentMissing(t *testing.T) {
	// FunctionVersion exists but references an Environment that does not.
	setRollbackClient(aliasForRollback(), rollbackTargetVersion(1))

	in := rollbackFlags("hello", "prod")
	out := captureStdout(t, func() error { return Rollback(in) })

	assert.False(t, strings.Contains(out, "WARNING"), "missing environment is not assessable:\n%s", out)
}

func TestRollbackDetachStripsAnnotationsAndRepoints(t *testing.T) {
	alias := aliasForRollback()
	alias.Annotations = map[string]string{
		spec.FISSION_DEPLOYMENT_UID_KEY:  "deploy-uid-1",
		spec.FISSION_DEPLOYMENT_NAME_KEY: "myapp",
	}
	fc := setRollbackClient(alias)

	in := rollbackFlags("hello", "prod")
	in.SetBool(flagkey.FnRollbackDetach, true)
	require.NoError(t, Rollback(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "hello-v2", got.Spec.Version)
	assert.NotContains(t, got.Annotations, spec.FISSION_DEPLOYMENT_UID_KEY)
	assert.NotContains(t, got.Annotations, spec.FISSION_DEPLOYMENT_NAME_KEY)
}

func TestRollbackWeightedAliasClearsWeightAndSecondary(t *testing.T) {
	alias := aliasForRollback()
	alias.Spec.Weight = new(70)
	alias.Spec.SecondaryVersion = "hello-v3-canary"
	fc := setRollbackClient(alias)

	in := rollbackFlags("hello", "prod")
	require.NoError(t, Rollback(in))

	got, err := fc.CoreV1().FunctionAliases("default").Get(t.Context(), "prod", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "hello-v2", got.Spec.Version)
	assert.Nil(t, got.Spec.Weight, "rollback must stop a mid-canary traffic split")
	assert.Empty(t, got.Spec.SecondaryVersion)
}

func TestRollbackWaitSucceedsWhenAlreadyResolved(t *testing.T) {
	alias := aliasForRollback()
	// Simulate the resolver having already converged on the rollback target
	// by the time the polling loop's first Get lands.
	alias.Status.ResolvedVersion = "hello-v2"
	alias.Status.Conditions = []metav1.Condition{
		{Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionTrue, Reason: fv1.FunctionAliasReasonResolved},
	}
	setRollbackClient(alias)

	in := rollbackFlags("hello", "prod")
	in.SetBool(flagkey.FnRollbackWait, true)
	in.SetDuration(flagkey.WaitTimeout, time.Second)
	require.NoError(t, Rollback(in))
}

func TestRollbackWaitTimesOutWhenUnresolved(t *testing.T) {
	alias := aliasForRollback()
	alias.Status.Conditions = []metav1.Condition{
		{Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionFalse, Reason: fv1.FunctionAliasReasonVersionNotFound},
	}
	setRollbackClient(alias)

	in := rollbackFlags("hello", "prod")
	in.SetBool(flagkey.FnRollbackWait, true)
	in.SetDuration(flagkey.WaitTimeout, 20*time.Millisecond)

	err := Rollback(in)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timed out")
}

// TestRollbackWaitFlipsAfterRetries drives `fn rollback --wait` end to end
// against a fake clientset whose "get" reactor on functionaliases returns an
// unresolved alias for the first two Gets after the repoint Update, then a
// resolved one — exercising the actual poll-retry loop the CLI runs, not
// just a single-shot check.
func TestRollbackWaitFlipsAfterRetries(t *testing.T) {
	fc := setRollbackClient(aliasForRollback())

	var getsAfterUpdate atomic.Int32
	var updated atomic.Bool
	fc.PrependReactor("update", "functionaliases", func(action k8stesting.Action) (bool, runtime.Object, error) {
		updated.Store(true)
		return false, nil, nil // fall through to the default tracker update
	})
	fc.PrependReactor("get", "functionaliases", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if !updated.Load() {
			return false, nil, nil // preflight Get passes through
		}
		n := getsAfterUpdate.Add(1)
		resolved := aliasForRollback()
		resolved.Spec.Version = "hello-v2"
		if n < 2 {
			resolved.Status.Conditions = []metav1.Condition{
				{Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionFalse, Reason: fv1.FunctionAliasReasonVersionNotFound},
			}
			return true, resolved, nil
		}
		resolved.Status.ResolvedVersion = "hello-v2"
		resolved.Status.Conditions = []metav1.Condition{
			{Type: fv1.FunctionAliasConditionResolved, Status: metav1.ConditionTrue, Reason: fv1.FunctionAliasReasonResolved},
		}
		return true, resolved, nil
	})

	in := rollbackFlags("hello", "prod")
	in.SetBool(flagkey.FnRollbackWait, true)
	in.SetDuration(flagkey.WaitTimeout, 5*time.Second)

	require.NoError(t, Rollback(in))
	assert.GreaterOrEqual(t, getsAfterUpdate.Load(), int32(2), "must have retried past the first unresolved poll")
}

func TestRollbackConflict(t *testing.T) {
	// Each case installs the process-wide CLI client.
	for _, change := range []string{"replacement", "deleting", "adoption", "transfer", "history", "repoint", "status"} {
		t.Run(change, func(t *testing.T) {
			alias := aliasForRollback()
			alias.UID = "original"
			alias.Generation = 3
			alias.ResourceVersion = "one"
			in := rollbackFlags("hello", "prod")
			if change == "transfer" {
				alias.Annotations = map[string]string{fv1.SpecDeploymentUIDAnnotation: "first"}
				in.SetBool(flagkey.FnRollbackDetach, true)
			}
			fc := setRollbackClient(alias)
			attempts := 0
			fc.PrependReactor("update", "functionaliases", func(a k8stesting.Action) (bool, runtime.Object, error) {
				attempts++
				if attempts > 1 {
					return false, nil, nil
				}
				next := alias.DeepCopy()
				next.ResourceVersion = "two"
				switch change {
				case "replacement":
					next.UID = "other"
				case "deleting":
					now := metav1.Now()
					next.DeletionTimestamp = &now
				case "adoption":
					next.Annotations = map[string]string{fv1.SpecDeploymentUIDAnnotation: ""}
				case "transfer":
					next.Annotations[fv1.SpecDeploymentUIDAnnotation] = "second"
				case "history":
					next.Status.History = append(next.Status.History, fv1.AliasTargetRecord{Version: "hello-v4"})
				case "repoint":
					next.Generation++
					next.Spec.Version = "hello-v5"
				case "status":
					next.Status.Conditions = []metav1.Condition{{Type: "EnvDrift", Status: metav1.ConditionTrue}}
				}
				require.NoError(t, fc.Tracker().Update(a.GetResource(), next, next.Namespace))
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), alias.Name, errors.New("changed"))
			})
			err := Rollback(in)
			got, getErr := fc.CoreV1().FunctionAliases(alias.Namespace).Get(t.Context(), alias.Name, metav1.GetOptions{})
			require.NoError(t, getErr)
			if change == "status" {
				require.NoError(t, err)
				assert.Equal(t, 2, attempts)
				assert.Equal(t, "hello-v2", got.Spec.Version)
				assert.Len(t, got.Status.Conditions, 1)
				return
			}
			require.Error(t, err)
			assert.Equal(t, 1, attempts)
			assert.NotEqual(t, "hello-v2", got.Spec.Version)
			if change == "transfer" {
				assert.Equal(t, "second", got.Annotations[fv1.SpecDeploymentUIDAnnotation])
			}
		})
	}
}
