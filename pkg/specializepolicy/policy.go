// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package specializepolicy checks the Kubernetes ingress rules required
// before a pool pod can receive environment references.
package specializepolicy

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networking "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	typed "k8s.io/client-go/kubernetes/typed/networking/v1"
)

const Name = "functionpods-allow-internal"

func ingress(release string, pods map[string]string, ports ...int32) networking.NetworkPolicyIngressRule {
	rule := networking.NetworkPolicyIngressRule{From: []networking.NetworkPolicyPeer{{
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelMetadataName: release}},
		PodSelector:       &metav1.LabelSelector{MatchLabels: pods},
	}}}
	for _, port := range ports {
		protocol := corev1.ProtocolTCP
		value := intstr.FromInt32(port)
		rule.Ports = append(rule.Ports, networking.NetworkPolicyPort{Protocol: &protocol, Port: &value})
	}
	return rule
}

// Spec matches the Helm policy in the primary function namespace.
func Spec(release string) networking.NetworkPolicySpec {
	return networking.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{
			Key: "executorType", Operator: metav1.LabelSelectorOpIn, Values: []string{"poolmgr", "newdeploy", "container"},
		}}},
		PolicyTypes: []networking.PolicyType{networking.PolicyTypeIngress},
		Ingress: []networking.NetworkPolicyIngressRule{
			ingress(release, map[string]string{"svc": "executor"}, 8000, 8888),
			ingress(release, map[string]string{"application": "fission-router", "svc": "router"}, 8888),
		},
	}
}

func Matches(policy *networking.NetworkPolicy, release string) bool {
	return release != "" && policy.Name == Name && policy.DeletionTimestamp.IsZero() && equality.Semantic.DeepEqual(policy.Spec, Spec(release))
}

// Verify checks live API state, including additive permissions. An ingress
// deny-all or egress-only policy does not grant extra access. Treat every
// other matching ingress grant as unverified.
func Verify(ctx context.Context, network typed.NetworkingV1Interface, pod *corev1.Pod, release string) error {
	if pod.Namespace == "" || pod.Labels["executorType"] != "poolmgr" || release == "" {
		return fmt.Errorf("invalid PoolMgr policy scope")
	}
	policies, err := network.NetworkPolicies(pod.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("checking specialization policies: %w", err)
	}
	found := false
	for i := range policies.Items {
		p := &policies.Items[i]
		if Matches(p, release) {
			found = true
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(&p.Spec.PodSelector)
		if err != nil {
			return err
		}
		if selector.Matches(labels.Set(pod.Labels)) && len(p.Spec.Ingress) > 0 {
			return fmt.Errorf("unverified additional ingress policy %s/%s", pod.Namespace, p.Name)
		}
	}
	if !found {
		return fmt.Errorf("required specialization policy %s/%s is absent or invalid", pod.Namespace, Name)
	}
	return nil
}
