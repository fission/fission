// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fscache

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/fission/fission/pkg/crd"
)

// RouterOwner identifies the pod that confirmed a request. Names are
// resolved only in the executor's own installation namespace.
type RouterOwner struct {
	Name    string
	UID     types.UID
	Process string
}

type poolAdmission struct {
	timer *time.Timer
	owner RouterOwner
}

type ownerSlot struct {
	key                  crd.CacheKeyUG
	address, id, process string
}

func (c *PoolCache) ownerSnapshot() map[RouterOwner][]ownerSlot {
	c.lock.Lock()
	defer c.lock.Unlock()
	owners := make(map[RouterOwner][]ownerSlot)
	for key, group := range c.cache {
		for addr, info := range group.svcs {
			for id, slot := range info.admissions {
				if slot.owner.UID != "" && slot.owner.Name != "" {
					pod := RouterOwner{Name: slot.owner.Name, UID: slot.owner.UID}
					owners[pod] = append(owners[pod], ownerSlot{key, addr, id, slot.owner.Process})
				}
			}
		}
	}
	return owners
}

// ReapRouterAdmissions reads each owner once outside the pool lock.
// A stale observation can return only IDs from the original snapshot.
func (c *PoolCache) ReapRouterAdmissions(ctx context.Context, get func(context.Context, string) (*corev1.Pod, error)) {
	for owner, slots := range c.ownerSnapshot() {
		if ctx.Err() != nil {
			return
		}
		if len(validation.IsDNS1123Subdomain(owner.Name)) != 0 {
			continue
		}
		pod, err := get(ctx, owner.Name)
		if err != nil || pod == nil || pod.UID != owner.UID || pod.Name != owner.Name || pod.Labels["svc"] != "router" {
			continue
		}
		terminal := pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name != "router" {
				continue
			}
			// A terminal pod cannot restart. Otherwise require a positive
			// match against a specific stopped process. RestartCount alone
			// cannot distinguish a delayed status read from a new request.
			current, last := status.State.Terminated, status.LastTerminationState.Terminated
			for _, slot := range slots {
				if (terminal && current != nil) || slot.matches(current) || slot.matches(last) {
					c.ReleaseAdmission(slot.key, slot.address, slot.id)
				}
			}
			break
		}
	}
}

func (s ownerSlot) matches(exit *corev1.ContainerStateTerminated) bool {
	return exit != nil && s.process != "" && exit.Message == s.process
}

// ReapRouterAdmissions checks the pool for terminated router owners.
func (fsc *FunctionServiceCache) ReapRouterAdmissions(ctx context.Context, get func(context.Context, string) (*corev1.Pod, error)) {
	fsc.connFunctionCache.ReapRouterAdmissions(ctx, get)
}
