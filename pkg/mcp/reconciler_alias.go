// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// FunctionAliasToolReconciler is the RFC-0025 counterpart to
// FunctionToolReconciler: it watches FunctionAlias CRs so an alias repoint
// (Status.ResolvedVersion, written by the leader-elected
// pkg/versioning.AliasReconciler) or retarget (Spec.Version) refreshes the
// MCP tool entries built from that alias's resolved snapshot.
// FunctionToolReconciler alone never observes this -- it watches Functions,
// and an alias's Status write does not touch any Function object.
//
// Enqueue each matching Function on the Function controller's queue.
// Calling Reconcile inline could let a stale read overwrite a newer tool.
// Register without a generation predicate because status updates can
// change the resolved version without changing the alias generation.
type FunctionAliasToolReconciler struct {
	client  client.Client
	changes chan<- event.GenericEvent
}

func (r *FunctionAliasToolReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	fns := &fv1.FunctionList{}
	if err := r.client.List(ctx, fns, client.InNamespace(req.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	for i := range fns.Items {
		fn := &fns.Items[i]
		if fn.Spec.Tool == nil || fn.Spec.Tool.Alias != req.Name {
			continue
		}
		// Send only the key. The worker reads the latest Function and alias.
		// Never drop a repoint while the worker is busy.
		select {
		case r.changes <- event.GenericEvent{Object: &fv1.Function{Namespace: fn.Namespace, Name: fn.Name}}:
		case <-ctx.Done():
			return ctrl.Result{}, ctx.Err()
		}
	}
	return ctrl.Result{}, nil
}
