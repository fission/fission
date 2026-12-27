// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package common_test

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/test/integration/framework"
)

// TestRuntimeShutdown verifies that a terminating function has time to
// finish asynchronous cleanup after the kubelet sends SIGTERM (#3120).
func TestRuntimeShutdown(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)
	f := framework.Connect(t)
	image := f.Images().RequireNode(t)
	ns := f.NewTestNamespace(t)
	env, fn := "node-exit-"+ns.ID, "fn-exit-"+ns.ID
	// Start Node directly so SIGTERM reaches the runtime as PID 1.
	// This isolates the generated pod deadline from npm signal forwarding.
	ns.CreateEnvObject(t, ctx, &fv1.Environment{
		ObjectMeta: metav1.ObjectMeta{Name: env},
		Spec: fv1.EnvironmentSpec{
			Version: 2, Poolsize: 1, TerminationGracePeriod: new(int64(20)),
			Runtime: fv1.Runtime{
				Image:     image,
				Container: &corev1.Container{Command: []string{"node", "server.js"}},
			},
		},
	})
	path := filepath.Join(t.TempDir(), "shutdown.js")
	require.NoError(t, os.WriteFile(path, []byte(`
process.once("SIGTERM", () => {
    setTimeout(() => {
        process.stdout.write("shutdown-complete\n", () => process.exit(0));
    }, 3000);
});
module.exports = async () => ({status: 200, body: require("os").hostname()});
`), 0o600))
	ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: fn, Env: env, Code: path, ExecutorType: "poolmgr"})
	ns.CreateRoute(t, ctx, framework.RouteOptions{Function: fn, URL: "/" + fn, Method: "GET"})
	host := f.Router(t).GetEventually(t, ctx, "/"+fn, func(status int, body string) bool {
		return status == 200 && strings.HasPrefix(body, "poolmgr-")
	})

	// Restrict deletion to the exact pod that served the request, including
	// installations that place function pods outside the function namespace.
	matches, err := f.KubeClient().CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("metadata.name", host).String(),
		LabelSelector: fv1.FUNCTION_NAME + "=" + fn + "," + fv1.FUNCTION_NAMESPACE + "=" + ns.Name,
	})
	require.NoError(t, err)
	require.Len(t, matches.Items, 1)
	pod := matches.Items[0]
	require.NotNil(t, pod.Spec.TerminationGracePeriodSeconds)
	require.Equal(t, int64(20), *pod.Spec.TerminationGracePeriodSeconds)
	pods := f.KubeClient().CoreV1().Pods(pod.Namespace)
	// Open the stream before deletion so even a fast exit is observable.
	streamCtx, stop := context.WithTimeout(ctx, time.Minute)
	t.Cleanup(stop)
	logs, err := pods.GetLogs(host, &corev1.PodLogOptions{Container: env, Follow: true}).Stream(streamCtx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = logs.Close() })
	require.NoError(t, pods.Delete(ctx, host, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pod.UID}}))
	scanner := bufio.NewScanner(logs)
	for scanner.Scan() {
		if scanner.Text() == "shutdown-complete" {
			return
		}
	}
	require.NoError(t, scanner.Err())
	t.Fatal("runtime exited before SIGTERM cleanup completed")
}
