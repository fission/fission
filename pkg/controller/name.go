// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"

	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
)

type scopeKey struct{}

type scopedManager struct {
	ctrl.Manager
	prefix string
}

// WithNameScope isolates successive control planes in one process.
// Controller-runtime retains names even after all their managers stop.
// Use one scope per control plane so duplicates within it still fail.
func WithNameScope(ctx context.Context, scope string) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope)
}

// NewManager keeps the default controller names unless the caller runs
// multiple control planes in the same process.
func NewManager(ctx context.Context, config *rest.Config, opts ctrl.Options) (ctrl.Manager, error) {
	mgr, err := ctrl.NewManager(config, opts)
	if err != nil {
		return nil, err
	}
	if scope, ok := ctx.Value(scopeKey{}).(string); ok && scope != "" {
		return &scopedManager{Manager: mgr, prefix: scope + "-"}, nil
	}
	return mgr, nil
}

// Name returns the manager's scoped name for controller registration.
func Name(mgr ctrl.Manager, name string) string {
	if scoped, ok := mgr.(*scopedManager); ok {
		return scoped.prefix + name
	}
	return name
}
