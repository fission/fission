// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package harness

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/test/benchmark/pkg/cluster"
)

func TestCodePackageSetup(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"legacy", "delayed", "failed", "replacement", "edited", "deleting", "timeout"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
				env := Env{Namespace: "default", Clients: &cluster.Clients{Fission: fc}}
				sc := env.NewScope("setup")
				fc.PrependReactor("create", "functions", func(ktesting.Action) (bool, runtime.Object, error) {
					return true, &fv1.Function{ObjectMeta: metav1.ObjectMeta{Name: "fn", UID: "fn-id"}}, nil
				})
				var created *fv1.Package
				fc.PrependReactor("create", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
					action, ok := a.(ktesting.CreateAction)
					require.True(t, ok)
					pkg, ok := action.GetObject().(*fv1.Package)
					require.True(t, ok)
					require.Equal(t, fv1.BuildStatusNone, pkg.Status.BuildStatus)
					created = pkg.DeepCopy()
					created.UID = "original"
					created.Generation = 1
					if scenario != "legacy" {
						created.Status = fv1.PackageStatus{}
					}
					return true, created.DeepCopy(), nil
				})
				reads := 0
				fc.PrependReactor("get", "packages", func(ktesting.Action) (bool, runtime.Object, error) {
					reads++
					live := created.DeepCopy()
					live.Status.BuildStatus = fv1.BuildStatusNone
					switch scenario {
					case "delayed":
						if reads == 1 {
							live.Status = fv1.PackageStatus{}
						}
					case "failed":
						live.Status.BuildStatus = fv1.BuildStatusFailed
					case "replacement":
						live.UID = "other"
					case "edited":
						live.Generation++
					case "deleting":
						now := metav1.Now()
						live.DeletionTimestamp = &now
					case "timeout":
						live.Status = fv1.PackageStatus{}
					}
					return true, live, nil
				})
				err := sc.CreateCodeFunction(t.Context(), FunctionOptions{Name: "fn", Env: "py", Code: []byte("code")})
				success := scenario == "legacy" || scenario == "delayed"
				if success {
					assert.NoError(t, err)
				} else {
					assert.Error(t, err)
				}
				if scenario == "timeout" {
					assert.ErrorIs(t, err, context.DeadlineExceeded)
					assert.Less(t, reads, 45)
				}
				if scenario == "legacy" {
					assert.Zero(t, reads)
				}
				if scenario == "delayed" {
					assert.Equal(t, 2, reads)
				}
				require.Empty(t, sc.Cleanup(t.Context()))
				var function, cleanup bool
				for _, a := range fc.Actions() {
					assert.NotEqual(t, "update", a.GetVerb(), "the controller owns package status")
					if a.Matches("create", "functions") {
						function = true
					}
					if a.Matches("delete", "packages") {
						cleanup = true
						del, ok := a.(ktesting.DeleteAction)
						require.True(t, ok)
						pre := del.GetDeleteOptions().Preconditions
						require.NotNil(t, pre)
						assert.Equal(t, &created.UID, pre.UID)
					}
				}
				assert.Equal(t, success, function)
				assert.True(t, cleanup)
			})
		})
	}
}

func TestSourcePackageObservation(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"published", "replacement", "edited source", "empty deployment", "wrong status", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			created := &fv1.Package{ObjectMeta: metav1.ObjectMeta{Name: "source", Namespace: "default", UID: "one", Generation: 1}}
			created.Spec.Source = fv1.Archive{Type: fv1.ArchiveTypeLiteral, Literal: []byte("source")}
			live := created.DeepCopy()
			live.Generation++
			live.Status.BuildStatus = fv1.BuildStatusSucceeded
			live.Spec.Deployment = fv1.Archive{Type: fv1.ArchiveTypeLiteral, Literal: []byte("built")}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch scenario {
			case "replacement":
				live.UID = "other"
			case "edited source":
				live.Spec.Source.Literal = []byte("different")
			case "empty deployment":
				live.Spec.Deployment = fv1.Archive{}
			case "wrong status":
				live.Status.BuildStatus = fv1.BuildStatusNone
			case "cancelled":
				cancel()
			}
			fc := fissionfake.NewSimpleClientset(live) //nolint:staticcheck
			env := Env{Namespace: "default", Clients: &cluster.Clients{Fission: fc}}
			_, err := env.WaitForPackageBuild(ctx, created, time.Minute)
			switch scenario {
			case "published":
				require.NoError(t, err)
			case "cancelled":
				require.ErrorIs(t, err, context.Canceled)
				assert.Empty(t, fc.Actions())
			default:
				require.ErrorContains(t, err, "package")
			}
		})
	}
}

func TestRepeatedProvisioningNames(t *testing.T) {
	t.Parallel()
	names := map[string]bool{}
	for _, run := range []string{"run-1798886244", "run-1798886245"} {
		fc := fissionfake.NewSimpleClientset() //nolint:staticcheck
		fc.PrependReactor("create", "*", func(a ktesting.Action) (bool, runtime.Object, error) {
			obj := a.(ktesting.CreateAction).GetObject().(metav1.Object)
			obj.SetUID("test-id")
			return false, nil, nil
		})
		env := Env{Namespace: "default", RunID: run, Clients: &cluster.Clients{Fission: fc}}
		assert.Equal(t, "fn-warm-path-"+run, env.NewScope("warm-path").Name("fn"))
		for _, label := range []string{"provisioned-warm-starvation-r0", "provisioned-warm-starvation-r1"} {
			for _, phase := range []string{"baseline-i0", "treatment-i0", "treatment-i1"} {
				sc := env.NewScope(label).SubScope(phase)
				name := sc.Name("fn")
				require.NoError(t, sc.CreateCodeFunction(t.Context(), FunctionOptions{Name: name, Env: "python", Code: []byte("code")}))
				client := fc.CoreV1()
				fn, err := client.Functions(env.Namespace).Get(t.Context(), name, metav1.GetOptions{})
				require.NoError(t, err)
				ref := fn.Spec.Package.PackageRef
				assert.NoError(t, ref.Validate())
				_, err = client.Packages(env.Namespace).Get(t.Context(), ref.Name, metav1.GetOptions{})
				require.NoError(t, err)
				for _, resource := range []string{name, sc.Name("route"), ref.Name} {
					assert.NoError(t, fv1.ValidateKubeName("resource", resource))
					assert.False(t, names[resource], resource)
					names[resource] = true
				}
			}
		}
	}
}
