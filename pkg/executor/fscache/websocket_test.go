// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"fmt"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/fission/fission/pkg/crd"
)

func TestWebsocketEvents(t *testing.T) {
	t.Parallel()
	ref := corev1.ObjectReference{Kind: "Pod", Namespace: "one", Name: "pod.a", UID: "current"}
	svc := FuncSvc{Name: ref.Name, Function: &metav1.ObjectMeta{UID: "fn"}, Address: "10.0.0.1:8888", KubernetesObjects: []corev1.ObjectReference{ref}}
	event := func(reason string, n int64) *corev1.Event {
		return &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "unrelated", Namespace: ref.Namespace}, InvolvedObject: ref, Reason: reason, Type: corev1.EventTypeNormal, EventTime: metav1.NewMicroTime(time.Unix(n, 0))}
	}
	const start, end = "WsConnectionStarted", "NoActiveConnections"
	t.Run("identity and ordering", func(t *testing.T) {
		t.Parallel()
		fc := MakeFunctionServiceCache(logr.Discard())
		fc.AdoptPoolPod(svc, 0)
		for _, change := range []func(*corev1.Event){
			func(e *corev1.Event) { e.InvolvedObject.UID = "old" },
			func(e *corev1.Event) { e.InvolvedObject.Name = "other" },
			func(e *corev1.Event) { e.Namespace = "other" },
			func(e *corev1.Event) { e.Namespace = "other"; e.InvolvedObject.Namespace = "other" },
		} {
			e := event(start, 5)
			change(e)
			fc.ApplyWebsocketEvent(e)
			assert.False(t, fc.HasWebsocket(&svc))
		}
		fc.ApplyWebsocketEvent(event(end, 2))
		fc.ApplyWebsocketEvent(event(start, 1))
		assert.False(t, fc.HasWebsocket(&svc))
		fc.ApplyWebsocketEvent(event(start, 3))
		fc.ApplyWebsocketEvent(event(end, 2))
		assert.True(t, fc.HasWebsocket(&svc))
		fc.ApplyWebsocketEvent(event(end, 4))
		removed, err := fc.DeleteOldPoolCache(t.Context(), &svc, 0)
		require.NoError(t, err)
		assert.True(t, removed)
		assert.Empty(t, fc.connFunctionCache.byPodUID)
	})
	t.Run("hold after scan and active request after close", func(t *testing.T) {
		t.Parallel()
		fc := MakeFunctionServiceCache(logr.Discard())
		fc.AdoptPoolPod(svc, 0)
		fc.ApplyWebsocketEvent(event(start, 1))
		removed, err := fc.DeleteOldPoolCache(t.Context(), &svc, 0)
		require.NoError(t, err)
		require.False(t, removed)
		_, err = fc.GetFuncSvc(t.Context(), svc.Function, 1, 1)
		require.NoError(t, err)
		fc.ApplyWebsocketEvent(event(end, 2))
		assert.False(t, fc.HasWebsocket(&svc))
		removed, err = fc.DeleteOldPoolCache(t.Context(), &svc, 0)
		require.NoError(t, err)
		assert.False(t, removed)
		fc.MarkAvailable(crd.CacheKeyUGFromMeta(svc.Function), svc.Address)
		removed, err = fc.DeleteOldPoolCache(t.Context(), &svc, 0)
		require.NoError(t, err)
		assert.True(t, removed)
	})
	t.Run("address reuse", func(t *testing.T) {
		t.Parallel()
		fc := MakeFunctionServiceCache(logr.Discard())
		fc.AddFunc(t.Context(), svc, 1, 0)
		fc.ApplyWebsocketEvent(event(start, 1))
		require.True(t, fc.HasWebsocket(&svc))
		replacement := svc
		replacement.KubernetesObjects = []corev1.ObjectReference{ref}
		replacement.KubernetesObjects[0].UID = "next"
		fc.AddFunc(t.Context(), replacement, 1, 0)
		fc.ApplyWebsocketEvent(event(start, 3))
		assert.False(t, fc.HasWebsocket(&replacement))
		assert.NotContains(t, fc.connFunctionCache.byPodUID, ref.UID)
	})
	t.Run("legacy subsecond order", func(t *testing.T) {
		t.Parallel()
		fc := MakeFunctionServiceCache(logr.Discard())
		fc.AdoptPoolPod(svc, 0)
		for i, reason := range []string{start, end} {
			e := event(reason, 1)
			e.EventTime = metav1.MicroTime{}
			e.LastTimestamp = metav1.NewTime(time.Unix(1, 0))
			e.Name = fmt.Sprintf("%s.%x", ref.Name, time.Unix(1, int64(i)).UnixNano())
			fc.ApplyWebsocketEvent(e)
			assert.Equal(t, i == 0, fc.HasWebsocket(&svc))
		}
	})
}
