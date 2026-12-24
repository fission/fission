// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package newdeploy

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/fscache"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/utils"
)

func TestEnvironmentImageRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                         string
		readFailure, rollback, scale bool
	}{
		{name: "function read", readFailure: true},
		{name: "deployment write"},
		{name: "rollback after partial write", rollback: true},
		{name: "scale during update", scale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			mgr := newTestNewDeploy(t)
			kube := fake.NewClientset()
			fc := fissionfake.NewSimpleClientset()
			mgr.kubernetesClient = kube
			mgr.fissionClient = fc
			mgr.nsResolver = utils.DefaultNSResolver()
			mgr.fsCache = fscache.MakeFunctionServiceCache(mgr.logger)
			old := newTestNewDeployEnv()
			old.Namespace = "team"
			old.Generation = 1
			next := old.DeepCopy()
			next.Generation = 2
			next.Spec.Runtime.Image = "runtime:v2"
			deployments := kube.AppsV1().Deployments(old.Namespace)
			for _, name := range []string{"first", "second", "cold"} {
				fn := newTestNewDeployFunction()
				fn.Namespace = old.Namespace
				fn.Spec.Environment.Namespace = old.Namespace
				fn.UID = types.UID(name)
				fn.Name = name
				_, err := fc.CoreV1().Functions(fn.Namespace).Create(ctx, fn, metav1.CreateOptions{})
				require.NoError(t, err)
				if name == "cold" {
					continue
				}
				_, err = mgr.fsCache.Add(fscache.FuncSvc{Name: name, Function: &fn.ObjectMeta, Address: name + ":8888", Executor: fv1.ExecutorTypeNewdeploy})
				require.NoError(t, err)
				dep, err := mgr.getDeploymentSpec(ctx, fn, old, nil, name, fn.Namespace, mgr.getDeployLabels(fn.ObjectMeta, old.ObjectMeta), mgr.getDeployAnnotations(fn.ObjectMeta, old.ObjectMeta))
				require.NoError(t, err)
				dep.Namespace = fn.Namespace
				dep.UID = types.UID("deployment-" + name)
				dep.ResourceVersion = "17"
				_, err = deployments.Create(ctx, dep, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			transient := errors.New("temporary API error")
			failed := false
			fc.PrependReactor("get", "functions", func(a ktesting.Action) (bool, runtime.Object, error) {
				get, ok := a.(ktesting.GetAction)
				require.True(t, ok)
				if tc.readFailure && !failed && get.GetName() == "first" {
					failed = true
					return true, nil, transient
				}
				return false, nil, nil
			})
			writes := map[string]int{}
			kube.PrependReactor("update", "deployments", func(a ktesting.Action) (bool, runtime.Object, error) {
				update, ok := a.(ktesting.UpdateAction)
				require.True(t, ok)
				d, ok := update.GetObject().(*appsv1.Deployment)
				require.True(t, ok)
				assert.Equal(t, types.UID("deployment-"+d.Name), d.UID)
				if tc.scale && d.Name == "first" && !failed {
					failed = true
					// Model an HPA write after the GET, before the API server checks the PUT.
					tracker := kube.Tracker()
					obj, err := tracker.Get(a.GetResource(), a.GetNamespace(), d.Name)
					require.NoError(t, err)
					current, ok := obj.(*appsv1.Deployment)
					require.True(t, ok)
					scaled := current.DeepCopy()
					scaled.ResourceVersion = "18"
					scaled.Spec.Replicas = new(int32(7))
					require.NoError(t, tracker.Update(a.GetResource(), scaled, a.GetNamespace()))
					if d.ResourceVersion == "17" {
						return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), d.Name, transient)
					}
				}
				if !tc.readFailure && !failed && d.Name == "first" {
					failed = true
					return true, nil, transient
				}
				assert.NotEmpty(t, d.ResourceVersion, "protect concurrent deployment changes")
				writes[d.Name]++
				return false, nil, nil
			})
			_, err := mgr.ReconcileEnvironment(ctx, old, next)
			if tc.scale {
				assert.True(t, apierrors.IsConflict(err))
			} else {
				assert.ErrorIs(t, err, transient)
			}
			assert.Equal(t, map[string]int{"second": 1}, writes)
			wantWrites := map[string]int{"first": 1, "second": 1}
			if tc.rollback {
				next = old.DeepCopy()
				next.Generation = 3
				wantWrites = map[string]int{"second": 2}
			}
			_, err = mgr.ReconcileEnvironment(ctx, old, next)
			require.NoError(t, err)
			assert.Equal(t, wantWrites, writes)
			for _, name := range []string{"first", "second"} {
				d, err := deployments.Get(ctx, name, metav1.GetOptions{})
				require.NoError(t, err)
				if tc.scale && name == "first" {
					require.NotNil(t, d.Spec.Replicas)
					assert.Equal(t, int32(7), *d.Spec.Replicas)
					assert.Equal(t, "18", d.ResourceVersion)
				}
				images := map[string]string{}
				for _, c := range d.Spec.Template.Spec.Containers {
					images[c.Name] = c.Image
				}
				assert.Equal(t, next.Spec.Runtime.Image, images[old.Name])
			}
		})
	}
}
