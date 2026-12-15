// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cms

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/go-logr/logr"
	apiv1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/executortype"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
)

// ConfigMapReconciler recycles pods of functions that reference a changed ConfigMap.
type ConfigMapReconciler struct {
	retries       sync.Map
	logger        logr.Logger
	client        client.Client
	fissionClient versioned.Interface
	types         map[fv1.ExecutorType]executortype.ExecutorType
}

func (r *ConfigMapReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cm := &apiv1.ConfigMap{}
	if err := r.client.Get(ctx, req.NamespacedName, cm); err != nil {
		if apierrors.IsNotFound(err) {
			r.retries.Delete(req)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	funcs, err := getConfigmapRelatedFuncs(ctx, &cm.ObjectMeta, r.fissionClient)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to get functions related to configmap %s/%s: %w", cm.Namespace, cm.Name, err)
	}
	if len(funcs) > 0 {
		r.logger.V(1).Info("configmap changed", "configmap_name", cm.Name, "configmap_namespace", cm.Namespace)
	}
	return ctrl.Result{}, refreshConfiguration(ctx, r.logger, r.client, r.types, &r.retries, req, cm.ResourceVersion, "configmap/"+cm.Name, funcs)
}

// SecretReconciler recycles pods of functions that reference a changed Secret.
type SecretReconciler struct {
	retries       sync.Map
	logger        logr.Logger
	client        client.Client
	fissionClient versioned.Interface
	types         map[fv1.ExecutorType]executortype.ExecutorType
}

func (r *SecretReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	s := &apiv1.Secret{}
	if err := r.client.Get(ctx, req.NamespacedName, s); err != nil {
		if apierrors.IsNotFound(err) {
			r.retries.Delete(req)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	funcs, err := getSecretRelatedFuncs(ctx, r.logger, &s.ObjectMeta, r.fissionClient)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("failed to get functions related to secret %s/%s: %w", s.Namespace, s.Name, err)
	}
	if len(funcs) > 0 {
		r.logger.V(1).Info("secret changed", "secret_name", s.Name, "secret_namespace", s.Namespace)
	}
	return ctrl.Result{}, refreshConfiguration(ctx, r.logger, r.client, r.types, &r.retries, req, s.ResourceVersion, "secret/"+s.Name, funcs)
}

// RegisterReconcilers wires the ConfigMap + Secret reconcilers onto the executor
// Manager. They watch through the Manager's (namespace-scoped) cache and, like
// the rest of the executor's mutating controllers, run on the elected leader
// only.
func RegisterReconcilers(ctx context.Context, mgr ctrl.Manager, logger logr.Logger, fissionClient versioned.Interface,
	types map[fv1.ExecutorType]executortype.ExecutorType) error {
	if err := mgr.GetFieldIndexer().IndexField(ctx, &fv1.FunctionVersion{}, versionObjectIndex, versionObjectKeys); err != nil {
		return fmt.Errorf("indexing pool version configuration references: %w", err)
	}
	cmReconciler := &ConfigMapReconciler{
		logger:        logger.WithName("configmap_reconciler"),
		client:        mgr.GetClient(),
		fissionClient: fissionClient,
		types:         types,
	}
	if err := registerWatch(ctx, mgr, &apiv1.ConfigMap{}, cmReconciler, "executor-configmap"); err != nil {
		return fmt.Errorf("error registering configmap reconciler: %w", err)
	}
	secretReconciler := &SecretReconciler{
		logger:        logger.WithName("secret_reconciler"),
		client:        mgr.GetClient(),
		fissionClient: fissionClient,
		types:         types,
	}
	if err := registerWatch(ctx, mgr, &apiv1.Secret{}, secretReconciler, "executor-secret"); err != nil {
		return fmt.Errorf("error registering secret reconciler: %w", err)
	}
	return nil
}

type refreshTarget struct {
	uid        types.UID
	generation int64
	snapshot   bool
}

type partialRefresh struct {
	revision string
	done     map[refreshTarget]bool
}

// The controller serializes each key. Keep only successes from a partial
// attempt so a failing sibling cannot repeatedly recycle healthy pool pods.
// A new revision invalidates all prior successes, even during backoff.
func refreshConfiguration(ctx context.Context, logger logr.Logger, reader client.Reader, backends map[fv1.ExecutorType]executortype.ExecutorType, retries *sync.Map, req ctrl.Request, revision, key string, funcs []fv1.Function) error {
	previous, _ := retries.Load(req)
	progress, _ := previous.(*partialRefresh)
	if progress == nil || progress.revision != revision {
		progress = &partialRefresh{revision: revision, done: make(map[refreshTarget]bool)}
	}
	liveErr := refreshPods(ctx, logger, funcs, backends, progress.done)
	versionErr := refreshVersions(ctx, logger, reader, backends[fv1.ExecutorTypePoolmgr], req.Namespace, key, funcs, progress.done)
	err := errors.Join(liveErr, versionErr)
	if err != nil && len(progress.done) > 0 {
		retries.Store(req, progress)
	} else {
		retries.Delete(req)
	}
	return err
}

func refreshPods(ctx context.Context, logger logr.Logger, funcs []fv1.Function, backends map[fv1.ExecutorType]executortype.ExecutorType, done map[refreshTarget]bool) error {
	var failures []error
	for _, f := range funcs {
		target := refreshTarget{uid: f.UID, generation: f.Generation}
		if done[target] {
			continue
		}
		et, ok := backends[f.GetExecutorType()]
		if !ok {
			logger.Error(fmt.Errorf("unknown executor type %q", f.GetExecutorType()), "Cannot refresh function", "namespace", f.Namespace, "function", f.Name)
			continue
		}
		if err := et.RefreshFuncPods(ctx, logger, f); err != nil {
			failures = append(failures, fmt.Errorf("refreshing function %s/%s: %w", f.Namespace, f.Name, err))
		} else {
			done[target] = true
		}
	}
	return errors.Join(failures...)
}
