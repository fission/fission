// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Both index operations run under the pool lock. A pod name alone can be
// reused and can also exist in several function namespaces at once.
func (c *PoolCache) indexPod(info *funcSvcInfo) {
	if refs := info.val.KubernetesObjects; len(refs) > 0 && refs[0].UID != "" {
		c.byPodUID[refs[0].UID] = info
	}
}

func (c *PoolCache) unindexPod(info *funcSvcInfo) {
	if info == nil || info.val == nil {
		return
	}
	if refs := info.val.KubernetesObjects; len(refs) > 0 && c.byPodUID[refs[0].UID] == info {
		delete(c.byPodUID, refs[0].UID)
	}
}

// Older fetchers use client-go's pod.<hex nanoseconds> event names.
// Recover subsecond ordering only if the suffix agrees with the timestamp.
// Identity always comes from InvolvedObject.
func websocketTime(event *corev1.Event) time.Time {
	if !event.EventTime.IsZero() {
		return event.EventTime.Time
	}
	at := event.LastTimestamp.Time
	if at.IsZero() {
		at = event.CreationTimestamp.Time
	}
	if suffix, ok := strings.CutPrefix(event.Name, event.InvolvedObject.Name+"."); ok {
		if ns, err := strconv.ParseInt(suffix, 16, 64); err == nil && time.Unix(0, ns).Unix() == at.Unix() {
			return time.Unix(0, ns)
		}
	}
	return at
}

// ApplyWebsocketEvent changes only the connection hold. The idle reaper
// checks active requests and retention policy before it removes a pod.
func (fsc *FunctionServiceCache) ApplyWebsocketEvent(event *corev1.Event) {
	ref := event.InvolvedObject
	if event.Type != corev1.EventTypeNormal || ref.Kind != "Pod" || ref.UID == "" || ref.Name == "" || ref.Namespace == "" || event.Namespace != ref.Namespace {
		return
	}
	start := event.Reason == "WsConnectionStarted"
	if !start && event.Reason != "NoActiveConnections" {
		return
	}
	at := websocketTime(event)
	if at.IsZero() {
		return
	}
	c := fsc.connFunctionCache
	c.lock.Lock()
	defer c.lock.Unlock()
	info := c.byPodUID[ref.UID]
	if info == nil {
		return
	}
	pod := info.val.KubernetesObjects[0]
	if pod.Name != ref.Name || pod.Namespace != ref.Namespace {
		return
	}
	// The two watches can replay events in either order. Prefer a live
	// connection if the source did not supply enough precision to order them.
	if at.Before(info.websocketAt) || at.Equal(info.websocketAt) && !start {
		return
	}
	info.websocketAt = at
	info.websocket = start
}
