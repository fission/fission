// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"sync"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
)

// SetFunctionReady writes FunctionConditionReady=True with the given reason
// on the named Function CR via the status subresource. Shared by every
// executor type (poolmgr, newdeploy, container).
//
// The signature deliberately omits a ConditionStatus argument: executors
// only write the *success* transition. getFuncSvc and friends run on the
// cold-start hot path and may see many transient failures in quick
// succession (image pull retries, specialize timeouts, HPA conflicts) —
// flipping Ready=False on each would generate condition flapping that
// is more noise than signal. Transient failure observability is covered
// by `metrics.RecordColdStartError` and structured logs.
//
// Fast-path: the caller passes an in-memory fn; if its Status.Conditions
// already record Ready=True with the same Reason/ObservedGeneration we
// want, we skip the apiserver call entirely.
//
// Best-effort: status I/O failures are logged at V(1) and never propagated
// back to the caller — the executor's primary job is to return a usable
// service URL, not to gate on status writes.
func SetFunctionReady(ctx context.Context, logger logr.Logger, fissionClient versioned.Interface, fn *fv1.Function, reason, message string) {
	setReady(ctx, logger, fissionClient, fn, reason, message, nil, nil)
}

// ReadyWriter shares overlapping detached readiness callbacks in one pool.
// The zero value is ready for use. Completed writes are never cached.
type ReadyWriter struct {
	writes sync.Map // readyKey -> struct{}
}

type readyKey struct {
	object     client.ObjectKey
	uid        string
	generation int64
	version    string
}

// Set reports a pool specialization. Only callbacks for the same observation
// may share a write. A later resource version can carry a new package outcome.
func (w *ReadyWriter) Set(ctx context.Context, logger logr.Logger, fc versioned.Interface, cache client.Reader, fn *fv1.Function, message string) {
	setReady(ctx, logger, fc, fn, fv1.FunctionReasonReady, message, cache, w)
}

func setReady(ctx context.Context, logger logr.Logger, fissionClient versioned.Interface, fn *fv1.Function, reason, message string, cache client.Reader, w *ReadyWriter) {
	// A pinned version has its own serving pods, even when the snapshot
	// and live Function happen to have the same generation.
	if fissionClient == nil || fn.Labels[fv1.FUNCTION_VERSION] != "" {
		return
	}
	want := metav1.Condition{
		Type:               fv1.FunctionConditionReady,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: fn.Generation,
		Reason:             reason,
		Message:            message,
	}
	if conditions.IsAt(fn.Status.Conditions, want) {
		return
	}
	if w != nil && fn.ResourceVersion != "" {
		key := readyKey{object: client.ObjectKeyFromObject(fn), uid: string(fn.UID), generation: fn.Generation, version: fn.ResourceVersion}
		if _, busy := w.writes.LoadOrStore(key, struct{}{}); busy {
			return
		}
		defer w.writes.Delete(key)
	}
	if err := updateReady(ctx, fissionClient, cache, fn, want); err != nil {
		logger.V(1).Info("function status: update failed", "name", fn.Name, "namespace", fn.Namespace, "error", err)
	}
}

func updateReady(ctx context.Context, fissionClient versioned.Interface, cache client.Reader, fn *fv1.Function, want metav1.Condition) error {
	functions := fissionClient.CoreV1().Functions(fn.Namespace)
	// The RPC payload is not a trusted status object. Use only an
	// executor cache snapshot with the matching resource version.
	var candidate *fv1.Function
	if cache != nil && fn.ResourceVersion != "" {
		cached := &fv1.Function{}
		if err := cache.Get(ctx, client.ObjectKeyFromObject(fn), cached); err == nil &&
			cached.ResourceVersion == fn.ResourceVersion && !conditions.FunctionPackageFailed(cached) {
			candidate = cached
		}
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur := candidate
		candidate = nil
		if cur == nil {
			var err error
			cur, err = functions.Get(ctx, fn.Name, metav1.GetOptions{})
			if err != nil {
				return err
			}
		}
		// A rebuild can fail without changing generation. Recheck its
		// outcome and ownership after every conflicting status write.
		if cur.UID != fn.UID || cur.Generation != fn.Generation || cur.DeletionTimestamp != nil ||
			conditions.FunctionPackageFailed(cur) || conditions.IsAt(cur.Status.Conditions, want) {
			return nil
		}
		if !conditions.Set(&cur.Status.Conditions, want) {
			return nil
		}
		_, err := functions.UpdateStatus(ctx, cur, metav1.UpdateOptions{})
		return err
	})
}

// No SetEnvironmentReady helper is exported by this package. Writing the
// EnvironmentConditionReady condition would bump env.ResourceVersion via
// the status subresource, and the buildermgr's builder service hostname
// is currently "<env.Name>-<env.ResourceVersion>" (see
// pkg/buildermgr/common.go.buildPackage). The RV bump from a status
// write therefore breaks in-flight source-archive builds with DNS
// lookup failures. Until the builder service name is decoupled from
// env.ResourceVersion, no executor backend writes Environment status.
