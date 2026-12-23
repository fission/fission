// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package executor

import (
	"context"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

const routeInterval = 3 * time.Second
const executorLease = "fission-executor"
const holderAnnotation = "fission.io/executor-lease-holder"

// Helm creates one empty slice per address family. Only the elected
// executor fills them. Standbys observe the Lease before reporting
// Deployment readiness. They never accept executor RPCs.
type executorRoutes struct {
	client    kubernetes.Interface
	pod       corev1.ObjectReference
	port      int32
	addresses map[discoveryv1.AddressType]string
}

func newExecutorRoutes(client kubernetes.Interface, ns, name, uid, ips string, port int) (*executorRoutes, error) {
	if ns == "" || name == "" || uid == "" {
		return nil, fmt.Errorf("missing executor pod identity")
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid executor port %d", port)
	}
	r := &executorRoutes{
		client:    client,
		pod:       corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Namespace: ns, Name: name, UID: types.UID(uid)},
		port:      int32(port),
		addresses: make(map[discoveryv1.AddressType]string),
	}
	for raw := range strings.SplitSeq(ips, ",") {
		addr, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("invalid executor pod IP: %w", err)
		}
		family := discoveryv1.AddressTypeIPv4
		if addr.Is6() {
			family = discoveryv1.AddressTypeIPv6
		}
		r.addresses[family] = addr.String()
	}
	return r, nil
}

// Give both families the full interval. A blocked API call must not
// freeze the previous probe result or starve the other family's cleanup.
func eachRouteFamily(ctx context.Context, families []corev1.IPFamily, check func(context.Context, discoveryv1.AddressType) bool) bool {
	var failed atomic.Bool
	var wg sync.WaitGroup
	for _, family := range families {
		wg.Go(func() {
			if !check(ctx, discoveryv1.AddressType(family)) {
				failed.Store(true)
			}
		})
	}
	wg.Wait()
	return !failed.Load() && ctx.Err() == nil
}

func (r *executorRoutes) run(ctx context.Context, api *Executor) {
	tick := time.NewTicker(routeInterval)
	defer tick.Stop()
	defer func() {
		api.replicaReady.Store(false)
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), routeInterval)
		defer cancel()
		// Cover previously published families even if the Service changed.
		var families []corev1.IPFamily
		for family := range r.addresses {
			families = append(families, corev1.IPFamily(family))
		}
		eachRouteFamily(cleanup, families, func(cleanup context.Context, family discoveryv1.AddressType) bool {
			if err := r.withdraw(cleanup, family); err != nil {
				api.logger.Error(err, "withdraw executor endpoint", "family", family)
				return false
			}
			return true
		})
	}()
	for ctx.Err() == nil {
		api.replicaReady.Store(r.checkRoutes(ctx, api))
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Pod addresses can include a family that the Service does not expose.
// Read the Service each round because its IP family policy can change in place.
func (r *executorRoutes) checkRoutes(ctx context.Context, api *Executor) bool {
	round, cancel := context.WithTimeout(ctx, routeInterval)
	defer cancel()
	svc, err := r.client.CoreV1().Services(r.pod.Namespace).Get(round, "executor", metav1.GetOptions{})
	if err != nil {
		if ctx.Err() == nil {
			api.logger.Error(err, "read executor Service address families")
		}
		return false
	}
	if len(svc.Spec.IPFamilies) == 0 {
		return false
	}
	return eachRouteFamily(round, svc.Spec.IPFamilies, func(round context.Context, family discoveryv1.AddressType) bool {
		if r.addresses[family] == "" {
			api.logger.Error(fmt.Errorf("missing pod address for %s", family), "cannot publish executor endpoint")
			return false
		}
		ok, err := r.reconcile(round, api, family)
		if err != nil && ctx.Err() == nil {
			api.logger.Error(err, "reconcile executor endpoint", "family", family)
		}
		return ok && err == nil
	})
}

func (r *executorRoutes) slice(ctx context.Context, family discoveryv1.AddressType) (*discoveryv1.EndpointSlice, error) {
	name := "executor-leader-" + strings.ToLower(string(family))
	s, err := r.client.DiscoveryV1().EndpointSlices(r.pod.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if s.AddressType != family || s.Labels[discoveryv1.LabelServiceName] != "executor" || s.Labels[discoveryv1.LabelManagedBy] != "executor.fission.io" {
		return nil, fmt.Errorf("unexpected executor EndpointSlice %s", name)
	}
	return s, nil
}

func (r *executorRoutes) owns(s *discoveryv1.EndpointSlice) bool {
	return len(s.Endpoints) == 1 && s.Endpoints[0].TargetRef != nil && s.Endpoints[0].TargetRef.UID == r.pod.UID
}

func (r *executorRoutes) reconcile(ctx context.Context, api *Executor, family discoveryv1.AddressType) (bool, error) {
	// Read the slice before checking the Lease. Update uses its resource
	// version so an old read cannot overwrite a successor's publication.
	s, err := r.slice(ctx, family)
	if err != nil {
		return false, err
	}
	lease, err := r.client.CoordinationV1().Leases(r.pod.Namespace).Get(ctx, executorLease, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	if lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity == "" {
		return false, nil
	}
	holder := *lease.Spec.HolderIdentity

	if !api.isLeader.Load() {
		// During an upgrade the incumbent may still use selector-based
		// routing. Requiring it to populate this slice stalls the rollout.
		return !strings.HasPrefix(holder, r.pod.Name+"_"), nil
	}
	if !api.cachesSynced.Load() || !strings.HasPrefix(holder, r.pod.Name+"_") {
		return false, nil
	}
	ip := r.addresses[family]
	endpoints := []discoveryv1.Endpoint{{
		Addresses:  []string{ip},
		TargetRef:  &r.pod,
		Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
	}}
	ports := []discoveryv1.EndpointPort{{Name: new(""), Protocol: new(corev1.ProtocolTCP), Port: &r.port}}
	// A stale readiness condition or port also makes a matching address unusable.
	if s.Annotations[holderAnnotation] == holder && reflect.DeepEqual(s.Endpoints, endpoints) && reflect.DeepEqual(s.Ports, ports) {
		return true, nil
	}
	if s.Annotations == nil {
		s.Annotations = map[string]string{}
	}
	s.Annotations[holderAnnotation] = holder
	s.Endpoints = endpoints
	s.Ports = ports
	_, err = r.client.DiscoveryV1().EndpointSlices(r.pod.Namespace).Update(ctx, s, metav1.UpdateOptions{})
	return err == nil, err
}

func (r *executorRoutes) withdraw(ctx context.Context, family discoveryv1.AddressType) error {
	s, err := r.slice(ctx, family)
	if err != nil || !r.owns(s) {
		return err
	}
	delete(s.Annotations, holderAnnotation)
	s.Endpoints = []discoveryv1.Endpoint{}
	_, err = r.client.DiscoveryV1().EndpointSlices(r.pod.Namespace).Update(ctx, s, metav1.UpdateOptions{})
	return err
}
