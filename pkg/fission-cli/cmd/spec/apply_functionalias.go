// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"context"
	"maps"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cmd"
)

func applyFunctionAliases(ctx context.Context, fclient cmd.Client, fr *FissionResources, delete bool, specAllowConflicts bool, dryRun bool) (map[string]metav1.ObjectMeta, *ResourceApplyStatus, error) {
	core := fclient.FissionClientSet.CoreV1()
	ops := standardOps(core.FunctionAliases,
		func(fr *FissionResources) []fv1.FunctionAlias {
			// Match the label set by alias create before comparing the objects.
			items := make([]fv1.FunctionAlias, len(fr.FunctionAliases))
			for i, a := range fr.FunctionAliases {
				a.Labels = maps.Clone(a.Labels)
				if a.Labels == nil {
					a.Labels = make(map[string]string, 1)
				}
				a.Labels[fv1.VersionFunctionNameLabel] = a.Spec.FunctionName
				items[i] = a
			}
			return items
		},
		func(l *fv1.FunctionAliasList) []fv1.FunctionAlias { return l.Items },
		func(a *fv1.FunctionAlias) *metav1.ObjectMeta { return &a.ObjectMeta },
		func(a *fv1.FunctionAlias) *fv1.FunctionAliasSpec { return &a.Spec },
	)
	create := ops.create
	ops.create = func(ctx context.Context, a *fv1.FunctionAlias) (*metav1.ObjectMeta, error) {
		// Digest-pinned aliases can precede their Function. Set the owner
		// when available and preserve it on subsequent updates.
		if fn, err := core.Functions(a.Namespace).Get(ctx, a.Spec.FunctionName, metav1.GetOptions{}); err == nil {
			a.OwnerReferences = []metav1.OwnerReference{fv1.FunctionOwnerRef(fn)}
		}
		return create(ctx, a)
	}
	return applyResourceType(ctx, fr, ops, delete, specAllowConflicts, dryRun)
}
