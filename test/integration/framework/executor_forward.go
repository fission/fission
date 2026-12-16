// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package framework

import (
	"context"
	"fmt"
	"net"
	"strings"

	portless "github.com/sanketsudake/go-portless"
	portlessk8s "github.com/sanketsudake/go-portless/k8s"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// The standard Service resolver follows selectors. The HA selector
// deliberately matches no pods, so follow the published leader instead.
type executorForward struct {
	cfg       *rest.Config
	client    kubernetes.Interface
	namespace string
}

func (f executorForward) target(ctx context.Context) ([]portlessk8s.Option, error) {
	svc, err := f.client.CoreV1().Services(f.namespace).Get(ctx, "executor", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if svc.Spec.Selector["fission.io/executor-routing"] != "selector" {
		return []portlessk8s.Option{portlessk8s.Service(f.namespace, svc.Name)}, nil
	}
	if len(svc.Spec.IPFamilies) == 0 {
		return nil, fmt.Errorf("executor Service has no address family")
	}
	family := string(svc.Spec.IPFamilies[0])
	name := "executor-leader-" + strings.ToLower(family)
	s, err := f.client.DiscoveryV1().EndpointSlices(f.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if s.Labels[discoveryv1.LabelServiceName] != "executor" || s.Labels[discoveryv1.LabelManagedBy] != "executor.fission.io" ||
		string(s.AddressType) != family || len(s.Endpoints) != 1 || len(s.Ports) != 1 || s.Ports[0].Port == nil {
		return nil, fmt.Errorf("no executor route in %s", name)
	}
	ep := s.Endpoints[0]
	pod := ep.TargetRef
	if ep.Conditions.Ready == nil || !*ep.Conditions.Ready || pod == nil || pod.Kind != "Pod" || pod.Namespace != f.namespace || pod.Name == "" {
		return nil, fmt.Errorf("no ready executor pod in %s", name)
	}
	return []portlessk8s.Option{portlessk8s.Pod(f.namespace, pod.Name), portlessk8s.TargetPort(intstr.FromInt32(*s.Ports[0].Port))}, nil
}

// Each new connection resolves the current leader. Tie the SPDY session
// to its stream so a handoff cannot leave a cached session to the old pod.
func (f executorForward) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	opts, err := f.target(ctx)
	if err != nil {
		return nil, portless.Retryable(err)
	}
	b, err := portlessk8s.PortForward(f.cfg, opts...)
	if err != nil {
		return nil, err
	}
	if starter, ok := b.(portless.Starter); ok {
		if err := starter.Start(ctx); err != nil {
			return nil, err
		}
	}
	stop := func() {
		if stopper, ok := b.(portless.Stopper); ok {
			_ = stopper.Stop(context.WithoutCancel(ctx))
		}
	}
	conn, err := b.DialContext(ctx, network, address)
	if err != nil {
		stop()
		return nil, err
	}
	return &executorStream{Conn: conn, stop: stop}, nil
}

type executorStream struct {
	net.Conn
	stop func()
}

func (s *executorStream) Close() error {
	defer s.stop()
	return s.Conn.Close()
}
