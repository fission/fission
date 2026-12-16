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
