// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/fission/fission/pkg/crd"
)

func TestPoolReap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		evict bool
	}{
		{"R1NoBusyEviction", false},
		{"R2SamePod", false},
		{"R3IdleAtEviction", false},
		{"already removed", false},
		{"still idle", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fc := MakeFunctionServiceCache(logr.Discard())
				svc := FuncSvc{Name: "pod-a", Function: &metav1.ObjectMeta{UID: "fn"}, Address: "10.0.0.1:8888"}
				key := crd.CacheKeyUGFromMeta(svc.Function)
				addIdle := func() {
					fc.AddFunc(t.Context(), svc, 1, 0)
					fc.MarkAvailable(key, svc.Address)
					synctest.Sleep(2 * time.Minute)
				}
				addIdle()
				candidates, err := fc.ListOldForPool(time.Minute, nil)
				require.NoError(t, err)
				require.Len(t, candidates, 1)
				candidate := candidates[0]
				switch tc.name {
				case "R1NoBusyEviction":
					_, err := fc.GetFuncSvc(t.Context(), svc.Function, 1, 1)
					require.NoError(t, err)
					synctest.Sleep(2 * time.Minute)
				case "R2SamePod":
					fc.DeleteFunctionSvc(t.Context(), candidate)
					svc.Name = "pod-b"
					addIdle()
				case "R3IdleAtEviction":
					before := candidate.Atime
					require.NoError(t, fc.TouchByAddress(svc.Address))
					assert.Equal(t, before, candidate.Atime, "a scan must return a stable snapshot")
				case "already removed":
					fc.DeleteFunctionSvc(t.Context(), candidate)
				}
				deleted, err := fc.DeleteOldPoolCache(t.Context(), candidate, time.Minute)
				require.NoError(t, err)
				assert.Equal(t, tc.evict, deleted)
				if tc.name == "R1NoBusyEviction" {
					fc.MarkAvailable(key, svc.Address)
				}
				if !tc.evict && tc.name != "already removed" {
					found, err := fc.GetFuncSvc(t.Context(), svc.Function, 1, 1)
					require.NoError(t, err)
					assert.Equal(t, svc.Name, found.Name)
				}
			})
		})
	}
}

func TestPoolCacheConcurrentAdmissionAndTap(t *testing.T) {
	t.Parallel()
	fc := MakeFunctionServiceCache(logr.Discard())
	svc := FuncSvc{Name: "pod", Function: &metav1.ObjectMeta{UID: "fn"}, Address: "10.0.0.1:8888"}
	fc.AddFunc(t.Context(), svc, 3, 0)
	key := crd.CacheKeyUGFromMeta(svc.Function)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for range 50 {
				_, err := fc.GetFuncSvc(t.Context(), svc.Function, 3, 1)
				assert.NoError(t, err)
				fc.MarkAvailable(key, svc.Address)
			}
		})
	}
	wg.Go(func() {
		for range 50 {
			assert.NoError(t, fc.TouchByAddress(svc.Address))
		}
	})
	wg.Wait()
}

func TestR2DelayedPodCleanup(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pod-b", "pod-a"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fc := MakeFunctionServiceCache(logr.Discard())
			old := FuncSvc{Name: "pod-a", Function: &metav1.ObjectMeta{UID: "fn"}, Address: "10.0.0.1:8888",
				KubernetesObjects: []corev1.ObjectReference{{Kind: "pod", UID: "old"}}}
			next := old
			next.Name = name
			next.KubernetesObjects = []corev1.ObjectReference{{Kind: "pod", UID: "new"}}
			for _, svc := range []*FuncSvc{&old, &next} {
				fc.PodToFsvc.Store(svc.Name, svc)
				fc.WebsocketFsvc.Store(svc.Name, svc)
				fc.AddFunc(t.Context(), *svc, 2, 0)
			}
			fc.DeleteFunctionSvc(t.Context(), &old)
			got, err := fc.GetFuncSvc(t.Context(), next.Function, 2, 1)
			require.NoError(t, err, "the replacement must have its own request count")
			require.Equal(t, next.KubernetesObjects, got.KubernetesObjects)
			cached, ok := fc.PodToFsvc.Load(next.Name)
			require.True(t, ok)
			assert.Same(t, &next, cached)
			assert.True(t, fc.HasWebsocket(&next))
			assert.False(t, fc.HasWebsocket(&old))
		})
	}
}
