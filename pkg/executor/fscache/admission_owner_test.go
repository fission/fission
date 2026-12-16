// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"context"
	"errors"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/fission/fission/pkg/crd"
	ferror "github.com/fission/fission/pkg/error"
)

func TestRouterAdmissionOwner(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"failed", "succeeded", "running", "unknown", "replacement", "unreachable", "missing", "wrong-label", "sidecar", "reused", "anonymous", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			c := NewPoolCache(logr.Discard())
			svc := &FuncSvc{Function: &metav1.ObjectMeta{UID: "function"}, Address: "address", Name: "pod"}
			key := crd.CacheKeyUGFromMeta(svc.Function)
			owner := RouterOwner{Name: "router-a", UID: "original"}
			if mode == "anonymous" {
				owner = RouterOwner{}
			}
			if mode == "invalid" {
				owner.Name = "../router"
			}
			bind := func(owner RouterOwner) string {
				t.Helper()
				c.SetSvcValue(t.Context(), key, svc.Address, svc, resource.Quantity{}, 2, 0)
				id := c.BindAdmission(svc, true)
				require.NotEmpty(t, id)
				require.True(t, c.ConfirmAdmission(key, svc.Address, id, owner))
				require.True(t, c.ConfirmAdmission(key, svc.Address, id, owner))
				require.False(t, c.ConfirmAdmission(key, svc.Address, id, RouterOwner{Name: "foreign", UID: "foreign"}))
				return id
			}
			first := bind(owner)
			bind(owner)
			calls := 0
			c.ReapRouterAdmissions(t.Context(), func(ctx context.Context, name string) (*corev1.Pod, error) {
				calls++
				pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, UID: owner.UID, Labels: map[string]string{"svc": "router"}}, Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "router", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}}}}}
				switch mode {
				case "succeeded":
					pod.Status.Phase = corev1.PodSucceeded
				case "running":
					pod.Status.Phase = corev1.PodRunning
				case "unknown":
					pod.Status.ContainerStatuses = nil
				case "replacement":
					pod.UID = "other"
				case "unreachable":
					return pod, errors.New("unavailable")
				case "missing":
					return nil, nil
				case "wrong-label":
					pod.Labels["svc"] = "other"
				case "sidecar":
					pod.Status.ContainerStatuses[0].Name = "sidecar"
				case "reused":
					c.ReleaseAdmission(key, svc.Address, first)
					bind(RouterOwner{Name: "router-b", UID: "new"})
				}
				return pod, nil
			})
			if mode == "invalid" || mode == "anonymous" {
				assert.Zero(t, calls)
			} else {
				assert.Equal(t, 1, calls)
			}
			want := 0
			if mode == "succeeded" || mode == "failed" {
				want = 2
			}
			if mode == "reused" {
				want = 1
			}
			for range want {
				_, err := c.GetSvcValue(t.Context(), key, 2, 1)
				require.NoError(t, err)
			}
			_, err := c.GetSvcValue(t.Context(), key, 2, 1)
			assert.True(t, ferror.IsTooManyRequests(err))
		})
	}
}

func TestRouterContainerRestart(t *testing.T) {
	t.Parallel()
	c := NewPoolCache(logr.Discard())
	svc := &FuncSvc{Function: &metav1.ObjectMeta{UID: "fn"}, Name: "pod", Address: "address"}
	key := crd.CacheKeyUGFromMeta(svc.Function)
	owner := RouterOwner{Name: "router-a", UID: "original"}
	bind := func(owner RouterOwner) string {
		t.Helper()
		c.SetSvcValue(t.Context(), key, svc.Address, svc, resource.Quantity{}, 2, 0)
		id := c.BindAdmission(svc, true)
		require.NotEmpty(t, id)
		require.True(t, c.ConfirmAdmission(key, svc.Address, id, owner))
		return id
	}
	old := owner
	old.Process = "fission-router:previous"
	owner.Process = "fission-router:current"
	oldID := bind(old)
	newID := bind(owner)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: owner.Name, UID: owner.UID, Labels: map[string]string{"svc": "router"}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "router", RestartCount: 1,
			State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: "fission-router:previous"}},
		}}},
	}
	calls := 0
	reap := func() {
		t.Helper()
		calls = 0
		c.ReapRouterAdmissions(t.Context(), func(context.Context, string) (*corev1.Pod, error) { calls++; return pod, nil })
		require.Equal(t, 1, calls, "one API read for both processes")
	}
	exit := pod.Status.ContainerStatuses[0].LastTerminationState.Terminated
	for _, msg := range []string{"", "fission-router:prev", "fission-router:previous-extra", "other"} {
		exit.Message = msg
		reap()
		require.True(t, c.ConfirmAdmission(key, svc.Address, oldID, old))
		require.True(t, c.ConfirmAdmission(key, svc.Address, newID, owner))
	}
	exit.Message = old.Process
	reap()
	reap()
	assert.False(t, c.ConfirmAdmission(key, svc.Address, oldID, old), "the previous process still holds a slot")
	assert.True(t, c.ConfirmAdmission(key, svc.Address, newID, owner), "the replacement lost its slot")
}
