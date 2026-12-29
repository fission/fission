// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	"github.com/fission/fission/pkg/fission-cli/cmd"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestSpecPruneOwnership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		dry, empty bool
	}{
		{name: "apply"}, {name: "preview", dry: true}, {name: "empty deployment", empty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			other := fn("other", "env", true)
			other.Annotations[FISSION_DEPLOYMENT_UID_KEY] = "elsewhere"
			anotherNS := fn("adopt", "env", false)
			anotherNS.Namespace = "another"
			store := newFnStore(other, anotherNS, fn("unmanaged", "env", false), fn("adopt", "old", false), fn("stale", "env", true))
			fr := frWith(fn("adopt", "new", false))
			if tc.empty {
				fr.DeploymentConfig.UID = ""
			}
			_, changes, err := applyResourceType(t.Context(), fr, store.ops(), true, true, tc.dry)
			require.NoError(t, err)
			require.Len(t, changes.Updated, 1)
			if tc.empty {
				assert.Empty(t, changes.Deleted)
			} else {
				require.Len(t, changes.Deleted, 1)
				assert.Equal(t, "stale", changes.Deleted[0].Name)
			}
			for _, key := range []string{"default/other", "another/adopt", "default/unmanaged", "default/adopt"} {
				assert.Contains(t, store.objs, key)
			}
			_, stale := store.objs["default/stale"]
			assert.Equal(t, tc.dry || tc.empty, stale)
			if tc.dry {
				assert.Equal(t, "old", store.objs["default/adopt"].Spec.Environment.Name)
			} else {
				assert.Equal(t, "new", store.objs["default/adopt"].Spec.Environment.Name)
			}
		})
	}
}

func TestSpecPruneConflict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		wantErr bool
	}{
		{"status", false}, {"replacement", true}, {"transfer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			original := fn("stale", "env", true)
			original.UID = "original"
			original.ResourceVersion = "one"
			fc := fissionfake.NewSimpleClientset(&original) //nolint:staticcheck
			calls := 0
			fc.PrependReactor("delete", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
				calls++
				del, ok := a.(ktesting.DeleteAction)
				require.True(t, ok)
				pre := del.GetDeleteOptions().Preconditions
				require.NotNil(t, pre)
				assert.Equal(t, &original.UID, pre.UID)
				if calls > 1 {
					require.NotNil(t, pre.ResourceVersion)
					assert.Equal(t, "two", *pre.ResourceVersion)
					return false, nil, nil
				}
				assert.Equal(t, &original.ResourceVersion, pre.ResourceVersion)
				next := original.DeepCopy()
				next.ResourceVersion = "two"
				switch tc.name {
				case "replacement":
					next.UID = "new"
				case "transfer":
					next.Annotations[FISSION_DEPLOYMENT_UID_KEY] = "other"
				}
				require.NoError(t, fc.Tracker().Update(a.GetResource(), next, next.Namespace))
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), original.Name, errors.New("changed"))
			})
			_, _, err := applyFunctions(t.Context(), cmd.Client{FissionClientSet: fc}, frWith(), true, true, false)
			if tc.wantErr {
				require.Error(t, err)
				assert.Equal(t, 1, calls)
				_, err = fc.CoreV1().Functions(original.Namespace).Get(t.Context(), original.Name, metav1.GetOptions{})
				require.NoError(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, 2, calls)
			}
		})
	}
}
