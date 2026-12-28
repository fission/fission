// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package tenant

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

// CLI commands share the process clientset.
func TestTenantIdentity(t *testing.T) {
	target := &fv1.FissionTenant{ObjectMeta: metav1.ObjectMeta{Name: "custom", UID: "original"}, Spec: fv1.FissionTenantSpec{Namespace: "team", BuilderNamespace: "builders"}}
	other := &fv1.FissionTenant{ObjectMeta: metav1.ObjectMeta{Name: "team", UID: "different"}, Spec: fv1.FissionTenantSpec{Namespace: "other"}}
	setup := func(t *testing.T, objects ...runtime.Object) (*fissionfake.Clientset, dummy.Cli) {
		t.Helper()
		fc := fissionfake.NewSimpleClientset(objects...) //nolint:staticcheck
		cmd.ResetClientsetForTest()
		t.Cleanup(cmd.ResetClientsetForTest)
		cmd.SetClientset(cmd.Client{FissionClientSet: fc})
		in := dummy.TestFlagSetWith(dummy.String(flagkey.Namespace, "team"))
		in.SetBool(flagkey.TenantForce, true)
		return fc, in
	}
	t.Run("disable checks identity", func(t *testing.T) {
		fc, in := setup(t, target, other)
		require.NoError(t, Disable(in))
		actions := fc.Actions()
		del, ok := actions[len(actions)-1].(ktesting.DeleteAction)
		require.True(t, ok)
		assert.Equal(t, target.Name, del.GetName())
		pre := del.GetDeleteOptions().Preconditions
		require.NotNil(t, pre)
		assert.Equal(t, &target.UID, pre.UID)
	})
	t.Run("no match", func(t *testing.T) {
		fc, in := setup(t, other)
		require.Error(t, Status(in))
		require.Error(t, Disable(in))
		for _, a := range fc.Actions() {
			assert.Equal(t, "list", a.GetVerb())
		}
	})
	t.Run("duplicate", func(t *testing.T) {
		dupe := other.DeepCopy()
		dupe.Spec.Namespace = "team"
		fc, in := setup(t, target, dupe)
		require.Error(t, Status(in))
		require.Error(t, Enable(in))
		require.Error(t, Disable(in))
		for _, a := range fc.Actions() {
			assert.Equal(t, "list", a.GetVerb())
		}
	})
	t.Run("no change", func(t *testing.T) {
		fc, in := setup(t, target)
		require.NoError(t, Enable(in))
		require.Len(t, fc.Actions(), 1)
		assert.Equal(t, "list", fc.Actions()[0].GetVerb())
	})
	t.Run("replacement during update", func(t *testing.T) {
		fc, in := setup(t, target)
		in.SetString(flagkey.TenantFunctionNamespace, "functions")
		writes := 0
		fc.PrependReactor("update", "fissiontenants", func(a ktesting.Action) (bool, runtime.Object, error) {
			writes++
			next := target.DeepCopy()
			next.UID = "replacement"
			require.NoError(t, fc.Tracker().Update(a.GetResource(), next, ""))
			return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), target.Name, errors.New("changed"))
		})
		require.ErrorContains(t, Enable(in), "replaced")
		assert.Equal(t, 1, writes)
	})
	t.Run("partial update", func(t *testing.T) {
		fc, in := setup(t, target)
		require.NoError(t, Status(in))
		in.SetString(flagkey.TenantFunctionNamespace, "functions")
		require.NoError(t, Enable(in))
		got, err := fc.CoreV1().FissionTenants().Get(t.Context(), target.Name, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, "builders", got.Spec.BuilderNamespace)
		assert.Equal(t, "functions", got.Spec.FunctionNamespace)
	})
}
