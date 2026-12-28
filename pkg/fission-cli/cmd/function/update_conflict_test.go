// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package function

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	autoscaling "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/driver/dummy"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

// The default port from Cobra is not an explicit change.
type defaultPort struct{ dummy.Cli }

func (in defaultPort) Int(k string) int {
	if k == flagkey.FnPort && !in.IsSet(k) {
		return 8888
	}
	return in.Cli.Int(k)
}

// The CLI uses a process-wide clientset.
func TestFunctionEditConflict(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		container, replace, writePackage, reassign bool
	}{
		{name: "function"},
		{name: "function replaced", replace: true},
		{name: "package reassigned", writePackage: true, reassign: true},
		{name: "package updated once", writePackage: true},
		{name: "container", container: true},
		{name: "container replaced", container: true, replace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := &fv1.Function{Name: "fn", Namespace: "default", UID: "original"}
			es := &fn.Spec.InvokeStrategy.ExecutionStrategy
			es.ExecutorType = fv1.ExecutorTypeNewdeploy
			es.MaxScale = 5
			es.Metrics = []autoscaling.MetricSpec{{Type: autoscaling.PodsMetricSourceType}}
			es.Behavior = &autoscaling.HorizontalPodAutoscalerBehavior{ScaleUp: &autoscaling.HPAScalingRules{StabilizationWindowSeconds: new(int32(15))}}
			pkg := &fv1.Package{Name: "pkg", Namespace: "default", UID: "package", ResourceVersion: "1"}
			pkg.Spec.Environment.Name = "node"
			if tc.container {
				es.ExecutorType = fv1.ExecutorTypeContainer
				fn.Spec.PodSpec = &corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "first", Ports: []corev1.ContainerPort{{ContainerPort: 9090}}}}}
			} else {
				fn.Spec.Package.PackageRef = fv1.PackageRef{Name: "pkg", ResourceVersion: "1"}
				fn.Spec.Environment = pkg.Spec.Environment
			}
			fc := fissionfake.NewSimpleClientset(fn, pkg) //nolint:staticcheck
			cmd.ResetClientsetForTest()
			t.Cleanup(cmd.ResetClientsetForTest)
			cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: fn.Namespace})
			attempts := 0
			fc.PrependReactor("update", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
				attempts++
				if attempts > 1 {
					return false, nil, nil
				}
				next := fn.DeepCopy()
				next.Spec.InvokeStrategy.ExecutionStrategy.MaxScale = 9
				if tc.replace {
					next.UID = "replacement"
				}
				if tc.reassign {
					next.Spec.Package.PackageRef.Name = "other"
				} else if tc.container {
					next.Spec.PodSpec.Containers[0].Image = "second"
				} else {
					next.Spec.Package.PackageRef.ResourceVersion = "builder"
				}
				require.NoError(t, fc.Tracker().Update(a.GetResource(), next, fn.Namespace))
				return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), fn.Name, errors.New("raced"))
			})
			in := dummy.TestFlagSetWith(dummy.String(flagkey.Namespace, fn.Namespace), dummy.String(flagkey.FnName, fn.Name), dummy.Int(flagkey.FnExecutionTimeout, 33))
			if tc.writePackage {
				in.SetString(flagkey.PkgOCI, "registry.example/app:v2")
				fc.PrependReactor("update", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
					if a.GetSubresource() != "" {
						return false, nil, nil
					}
					u, ok := a.(ktesting.UpdateAction)
					require.True(t, ok)
					p, ok := u.GetObject().(*fv1.Package)
					require.True(t, ok)
					p.ResourceVersion = "2"
					require.NoError(t, fc.Tracker().Update(a.GetResource(), p, p.Namespace))
					return true, p, nil
				})
			}
			var err error
			if tc.container {
				err = UpdateContainer(defaultPort{in})
			} else {
				err = Update(in)
			}
			got, getErr := fc.CoreV1().Functions(fn.Namespace).Get(t.Context(), fn.Name, metav1.GetOptions{})
			require.NoError(t, getErr)
			if tc.replace || tc.reassign {
				require.Error(t, err)
				assert.Equal(t, 1, attempts)
				assert.Zero(t, got.Spec.FunctionTimeout)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 2, attempts)
			assert.Equal(t, 33, got.Spec.FunctionTimeout)
			strategy := got.Spec.InvokeStrategy.ExecutionStrategy
			assert.Equal(t, 9, strategy.MaxScale)
			assert.Equal(t, es.Metrics, strategy.Metrics)
			assert.Equal(t, es.Behavior, strategy.Behavior)
			if tc.container {
				c := got.Spec.PodSpec.Containers[0]
				assert.Equal(t, "second", c.Image)
				assert.Equal(t, int32(9090), c.Ports[0].ContainerPort)
			} else {
				assert.Equal(t, "builder", got.Spec.Package.PackageRef.ResourceVersion)
			}
			writes := 0
			for _, a := range fc.Actions() {
				if a.Matches("update", "packages") && a.GetSubresource() == "" {
					writes++
				}
			}
			if tc.writePackage {
				assert.Equal(t, 1, writes)
			} else {
				assert.Zero(t, writes)
			}
		})
	}
}

func TestContainerEditMissingContainer(t *testing.T) {
	for _, pod := range []*corev1.PodSpec{nil, {}} {
		fn := &fv1.Function{Name: "fn", Namespace: "default"}
		fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeContainer
		fn.Spec.PodSpec = pod
		cmd.ResetClientsetForTest()
		t.Cleanup(cmd.ResetClientsetForTest)
		cmd.SetClientset(cmd.Client{FissionClientSet: fissionfake.NewClientset(fn), Namespace: fn.Namespace})
		in := dummy.TestFlagSetWith(dummy.String(flagkey.FnName, fn.Name), dummy.String(flagkey.Namespace, fn.Namespace))
		require.Error(t, UpdateContainer(in))
	}
}

func TestContainerSpecOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, spec.Init(dummy.TestFlagSet()))
	fn := &fv1.Function{Name: "hello", Namespace: "default"}
	fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypeContainer
	fn.Spec.PodSpec = &corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: "original"}}}
	fc := fissionfake.NewSimpleClientset(fn) //nolint:staticcheck
	cmd.ResetClientsetForTest()
	t.Cleanup(cmd.ResetClientsetForTest)
	cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: fn.Namespace})
	in := dummy.TestFlagSetWith(dummy.String(flagkey.FnName, fn.Name), dummy.String(flagkey.Namespace, fn.Namespace), dummy.String(flagkey.FnImageName, "updated"))
	in.SetBool(flagkey.SpecSave, true)
	require.NoError(t, UpdateContainer(in))
	for _, a := range fc.Actions() {
		assert.Equal(t, "get", a.GetVerb())
	}
	data, err := os.ReadFile("specs/function-hello.yaml")
	require.NoError(t, err)
	assert.Contains(t, string(data), "image: updated")
}

func TestSharedPackageSpecOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, spec.Init(dummy.TestFlagSet()))
	pkg := &fv1.Package{Name: "pkg", Namespace: "default", UID: "package", ResourceVersion: "1"}
	pkg.Spec.Environment.Name = "node"
	fn := &fv1.Function{Name: "hello", Namespace: "default", UID: "original"}
	fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = fv1.ExecutorTypePoolmgr
	fn.Spec.Environment = pkg.Spec.Environment
	fn.Spec.Package.PackageRef = fv1.PackageRef{Name: pkg.Name, Namespace: pkg.Namespace, ResourceVersion: "1"}
	other := fn.DeepCopy()
	other.Name, other.UID = "other", "other"
	fc := fissionfake.NewSimpleClientset(fn, other, pkg) //nolint:staticcheck
	cmd.ResetClientsetForTest()
	t.Cleanup(cmd.ResetClientsetForTest)
	cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: fn.Namespace})
	in := dummy.TestFlagSetWith(dummy.String(flagkey.FnName, fn.Name), dummy.String(flagkey.Namespace, fn.Namespace), dummy.String(flagkey.PkgOCI, "registry.example/app:v2"))
	in.SetBool(flagkey.SpecSave, true)
	in.SetBool(flagkey.PkgForce, true)
	require.NoError(t, Update(in))
	for _, a := range fc.Actions() {
		assert.Contains(t, []string{"get", "list"}, a.GetVerb())
	}
	data, err := os.ReadFile("specs/function-hello.yaml")
	require.NoError(t, err)
	assert.Contains(t, string(data), "registry.example/app:v2")
	assert.Contains(t, string(data), "name: hello")
}
