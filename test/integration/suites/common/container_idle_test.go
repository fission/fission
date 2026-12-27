// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package common_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/watch"
	watchtools "k8s.io/client-go/tools/watch"

	"github.com/fission/fission/test/integration/framework"
)

// TestContainerIdleWakeup covers #3183. Watch the reaper's actual scale
// transition so a polling delay cannot hide the shutdown window.
func TestContainerIdleWakeup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		waitForStatus bool
	}{
		{"scale_requested", false},
		{"zero_observed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
			t.Cleanup(cancel)
			f := framework.Connect(t)
			image := f.Images().RequireContainer(t)
			ns := f.NewTestNamespace(t)
			fn := "ctr-idle-" + ns.ID
			ns.CreateConfigMap(t, ctx, fn, map[string]string{"PORT": "8888"})
			ns.CreateContainerFunction(t, ctx, framework.ContainerFunctionOptions{
				Name: fn, Image: image, Port: 8888, ConfigMaps: []string{fn},
				MinScale: new(0), MaxScale: 1, IdleTimeout: 15, GracePeriod: new(0),
			})
			path := "/" + fn
			ns.CreateRoute(t, ctx, framework.RouteOptions{Function: fn, URL: path, Method: "GET"})
			router := f.Router(t)
			router.GetEventually(t, ctx, path, is2xx)
			warm := ns.FunctionDeployment(t, ctx, fn)
			require.NotNil(t, warm.Spec.Replicas)
			require.Equal(t, int32(1), *warm.Spec.Replicas)

			watchCtx, stop := context.WithTimeout(ctx, 90*time.Second)
			t.Cleanup(stop)
			changes, err := f.KubeClient().AppsV1().Deployments(warm.Namespace).Watch(watchCtx, metav1.ListOptions{
				FieldSelector:   fields.OneTermEqualSelector("metadata.name", warm.Name).String(),
				ResourceVersion: warm.ResourceVersion,
			})
			require.NoError(t, err)
			_, err = watchtools.UntilWithoutRetry(watchCtx, changes, func(event watch.Event) (bool, error) {
				if event.Type == watch.Error {
					return false, apierrors.FromObject(event.Object)
				}
				dep, ok := event.Object.(*appsv1.Deployment)
				if !ok || dep.UID != warm.UID || event.Type == watch.Deleted {
					return false, fmt.Errorf("unexpected deployment event %s for %s", event.Type, warm.Name)
				}
				if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 0 {
					return false, nil
				}
				return !tc.waitForStatus || (dep.Status.ObservedGeneration >= dep.Generation && dep.Status.Replicas == 0), nil
			})
			require.NoError(t, err, "waiting for idle scale-down of %s", warm.Name)

			// One GET only. The report saw either HTTP 500 or a 27-second stall.
			requestCtx, done := context.WithTimeout(ctx, 20*time.Second)
			t.Cleanup(done)
			start := time.Now()
			status, body, err := router.Get(requestCtx, path)
			t.Logf("first GET after %s took %s (HTTP %d)", tc.name, time.Since(start), status)
			require.NoError(t, err)
			require.Truef(t, is2xx(status, body), "first GET returned HTTP %d: %.256s", status, body)
		})
	}
}
