// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cms

import (
	"context"
	"errors"
	"fmt"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/executortype"
	"github.com/fission/fission/pkg/versioning"
)

const versionObjectIndex = "poolVersionObject"

// The controller cache scopes index entries by namespace. Keep object kinds
// distinct even when a Secret and ConfigMap have the same name.
func versionObjectKeys(obj client.Object) []string {
	v, ok := obj.(*fv1.FunctionVersion)
	if !ok {
		return nil
	}
	spec := &v.Spec.Snapshot
	fn := fv1.Function{Spec: *spec}
	if fn.GetExecutorType() != fv1.ExecutorTypePoolmgr {
		return nil
	}
	var keys []string
	for _, ref := range spec.Secrets {
		if ref.Namespace == v.Namespace {
			keys = append(keys, "secret/"+ref.Name)
		}
	}
	for _, ref := range spec.ConfigMaps {
		if ref.Namespace == v.Namespace {
			keys = append(keys, "configmap/"+ref.Name)
		}
	}
	for _, name := range spec.EnvSecretNames() {
		keys = append(keys, "secret/"+name)
	}
	for _, name := range spec.EnvConfigMapNames() {
		keys = append(keys, "configmap/"+name)
	}
	return keys
}

type versionRefresher interface {
	RefreshVersionPods(context.Context, logr.Logger, *fv1.FunctionVersion) error
}

// A live pool refresh already covers all its generations. For references
// unique to a snapshot, recycle only the matching generation.
func refreshVersions(ctx context.Context, logger logr.Logger, reader client.Reader, backend executortype.ExecutorType, ns, key string, live []fv1.Function, done map[refreshTarget]bool) error {
	pool, ok := backend.(versionRefresher)
	if !ok {
		return nil
	}
	var versions fv1.FunctionVersionList
	if err := reader.List(ctx, &versions, client.InNamespace(ns), client.MatchingFields{versionObjectIndex: key}); err != nil {
		return fmt.Errorf("listing pool versions for %s in %s: %w", key, ns, err)
	}
	if len(versions.Items) == 0 {
		return nil
	}
	covered := make(map[types.UID]bool)
	for i := range live {
		if live[i].GetExecutorType() == fv1.ExecutorTypePoolmgr {
			covered[live[i].UID] = true
		}
	}
	var errs []error
	for i := range versions.Items {
		v := &versions.Items[i]
		target := refreshTarget{uid: v.Spec.FunctionUID, generation: v.Spec.FunctionGeneration, snapshot: true}
		if covered[v.Spec.FunctionUID] || done[target] {
			continue
		}
		var fn fv1.Function
		if err := reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: v.Spec.FunctionName}, &fn); err != nil {
			if err = client.IgnoreNotFound(err); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if !versioning.OwnedBy(v, &fn) {
			continue
		}
		if err := pool.RefreshVersionPods(ctx, logger, v); err != nil {
			errs = append(errs, fmt.Errorf("refreshing version %s/%s: %w", ns, v.Name, err))
		} else {
			done[target] = true
		}
	}
	return errors.Join(errs...)
}
