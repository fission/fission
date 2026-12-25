// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func TestWebsocketEventErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method    string
		status, actions int
	}{
		{"wrong method", "POST", 405, 0}, {"missing pod", "GET", 500, 1}, {"create failed", "GET", 500, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := fake.NewClientset()
			if tc.name == "create failed" {
				client = fake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod", Namespace: "default", UID: "pod-id"}})
				client.PrependReactor("create", "events", func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("unavailable") })
			}
			f := Fetcher{logger: logr.Discard(), kubeClient: client, Info: PodInfo{Name: "pod", Namespace: "default"}}
			w := httptest.NewRecorder()
			f.WsEndHandler(w, httptest.NewRequestWithContext(t.Context(), tc.method, "/", nil))
			assert.Equal(t, tc.status, w.Code)
			assert.Len(t, client.Actions(), tc.actions)
		})
	}
}

func TestWebsocketEventAPI(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("requires envtest")
	}
	env := &envtest.Environment{}
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, env.Stop()) })
	client, err := kubernetes.NewForConfig(cfg)
	require.NoError(t, err)
	ctx := t.Context()
	pod, err := client.CoreV1().Pods("default").Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pod.a"}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "runtime", Image: "runtime"}}}}, metav1.CreateOptions{})
	require.NoError(t, err)
	f := Fetcher{logger: logr.Discard(), kubeClient: client, Info: PodInfo{Name: pod.Name, Namespace: pod.Namespace}}
	for _, handler := range []http.HandlerFunc{f.WsStartHandler, f.WsEndHandler, f.WsStartHandler} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	// The API server can also emit Service events in the default namespace.
	events, err := client.CoreV1().Events(pod.Namespace).List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("involvedObject.uid", string(pod.UID)).String(),
	})
	require.NoError(t, err)
	var reasons []string
	for _, event := range events.Items {
		assert.Equal(t, pod.UID, event.InvolvedObject.UID)
		assert.Equal(t, pod.Name, event.InvolvedObject.Name)
		assert.False(t, event.EventTime.IsZero())
		reasons = append(reasons, event.Reason)
	}
	assert.ElementsMatch(t, []string{"WsConnectionStarted", "NoActiveConnections", "WsConnectionStarted"}, reasons)
}
