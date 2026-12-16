// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"errors"
	"fmt"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
)

// DeleteFunctionObjects checks each kind independently. A matching Service
// does not establish ownership of the Deployment or HPA with the same name.
func DeleteFunctionObjects(ctx context.Context, kube kubernetes.Interface, ns string, selector labels.Selector, known map[string]struct{}) error {
	if selector == nil || selector.Empty() {
		return errors.New("function teardown requires an identity selector")
	}
	return errors.Join(
		deleteMatching(ctx, kube.CoreV1().Services(ns), "Service", selector, known),
		deleteMatching(ctx, kube.AutoscalingV2().HorizontalPodAutoscalers(ns), "HorizontalPodAutoscaler", selector, known),
		deleteMatching(ctx, kube.AppsV1().Deployments(ns), "Deployment", selector, known),
	)
}

type teardownClient[T metav1.Object, L runtime.Object] interface {
	List(context.Context, metav1.ListOptions) (L, error)
	Get(context.Context, string, metav1.GetOptions) (T, error)
	Delete(context.Context, string, metav1.DeleteOptions) error
}

func deleteMatching[T metav1.Object, L runtime.Object](ctx context.Context, client teardownClient[T, L], kind string, selector labels.Selector, known map[string]struct{}) error {
	var errs error
	remove := func(obj metav1.Object) {
		if !selector.Matches(labels.Set(obj.GetLabels())) {
			return
		}
		name, uid, rv := obj.GetName(), obj.GetUID(), obj.GetResourceVersion()
		if uid == "" || rv == "" {
			errs = errors.Join(errs, fmt.Errorf("missing identity for %s %s", kind, name))
			return
		}
		// The UID protects replacements. The version protects a change of ownership
		// on the same object. Return conflicts so reconciliation can select again.
		propagation := metav1.DeletePropagationBackground
		err := client.Delete(ctx, name, metav1.DeleteOptions{
			Preconditions:     &metav1.Preconditions{UID: &uid, ResourceVersion: &rv},
			PropagationPolicy: &propagation,
		})
		if err != nil && !k8serrors.IsNotFound(err) {
			errs = errors.Join(errs, fmt.Errorf("delete %s %s: %w", kind, name, err))
		}
	}
	list, err := client.List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
	if err == nil {
		walkErr := meta.EachListItem(list, func(item runtime.Object) error {
			obj, err := meta.Accessor(item)
			if err != nil {
				return err
			}
			remove(obj)
			return nil
		})
		return errors.Join(errs, walkErr)
	}
	// A computed or cached name is only a lookup hint. Preserve the list
	// error so the caller retries uncached versions even if every GET succeeds.
	errs = fmt.Errorf("list %s for teardown: %w", kind, err)
	for name := range known {
		obj, getErr := client.Get(ctx, name, metav1.GetOptions{})
		if getErr == nil {
			remove(obj)
		} else if !k8serrors.IsNotFound(getErr) {
			errs = errors.Join(errs, fmt.Errorf("get %s %s: %w", kind, name, getErr))
		}
	}
	return errs
}
