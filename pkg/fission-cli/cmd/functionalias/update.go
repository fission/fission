// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package functionalias

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	"github.com/fission/fission/pkg/fission-cli/util"
	typedv1 "github.com/fission/fission/pkg/generated/clientset/versioned/typed/core/v1"
)

type UpdateSubCommand struct {
	cmd.CommandActioner
	name      string
	namespace string
}

func Update(input cli.Input) error {
	return (&UpdateSubCommand{}).do(input)
}

func (opts *UpdateSubCommand) do(input cli.Input) error {
	err := opts.complete(input)
	if err != nil {
		return err
	}
	return opts.run(input)
}

func (opts *UpdateSubCommand) complete(input cli.Input) error {
	_, ns, err := opts.GetResourceNamespace(input)
	if err != nil {
		return fmt.Errorf("error updating function alias: %w", err)
	}
	opts.name = input.String(flagkey.AliasName)
	opts.namespace = ns
	return nil
}

func (opts *UpdateSubCommand) run(input cli.Input) error {
	aliases := opts.Client().FissionClientSet.CoreV1().FunctionAliases(opts.namespace)
	original, err := aliases.Get(input.Context(), opts.name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("error getting function alias: %w", err)
	}
	updated, err := UpdateAlias(input.Context(), aliases, original, mutateAliasSpec(input))
	if err != nil {
		return fmt.Errorf("error updating function alias: %w", err)
	}

	fmt.Printf("function alias '%v' updated\n", opts.name)

	if input.Bool(flagkey.AliasWait) {
		timeout := input.Duration(flagkey.WaitTimeout)
		if err := WaitForWrittenAlias(input.Context(), opts.Client().FissionClientSet, updated, timeout); err != nil {
			return fmt.Errorf("error waiting for function alias to resolve: %w", err)
		}
		fmt.Printf("function alias '%v' resolved\n", opts.name)
	}

	return nil
}

// Apply only flags the caller set. Version and digest pins are mutually
// exclusive. Clear the split last so --clear-weight takes precedence.
func mutateAliasSpec(input cli.Input) func(*fv1.FunctionAlias) error {
	return func(cur *fv1.FunctionAlias) error {
		if input.IsSet(flagkey.AliasVersion) {
			cur.Spec.Version = input.String(flagkey.AliasVersion)
			cur.Spec.PackageDigest = ""
		}
		if input.IsSet(flagkey.AliasPackageDigest) {
			cur.Spec.PackageDigest = input.String(flagkey.AliasPackageDigest)
			cur.Spec.Version = ""
		}
		if input.IsSet(flagkey.AliasWeight) {
			w := input.Int(flagkey.AliasWeight)
			cur.Spec.Weight = &w
		}
		if input.IsSet(flagkey.AliasSecondaryVersion) {
			cur.Spec.SecondaryVersion = input.String(flagkey.AliasSecondaryVersion)
		}
		if input.Bool(flagkey.AliasClearWeight) {
			cur.Spec.Weight = nil
			cur.Spec.SecondaryVersion = ""
		}
		return nil
	}
}

// UpdateAlias applies the edit to the checked resource version. Reapply it
// after a status conflict only if the same alias still has the same owner.
func UpdateAlias(ctx context.Context, aliases typedv1.FunctionAliasInterface, original *fv1.FunctionAlias, mutate func(*fv1.FunctionAlias) error) (*fv1.FunctionAlias, error) {
	apply := func(cur *fv1.FunctionAlias) error {
		if err := checkTarget(original, cur); err != nil {
			return err
		}
		return mutate(cur)
	}
	initial := original.DeepCopy()
	if err := apply(initial); err != nil {
		return nil, err
	}
	return util.UpdatePrepared(ctx, aliases, initial, apply)
}

func checkTarget(original, cur *fv1.FunctionAlias) error {
	if cur.UID != original.UID || cur.DeletionTimestamp != nil || cur.Generation != original.Generation || cur.Spec.FunctionName != original.Spec.FunctionName {
		return fmt.Errorf("function alias %q changed or is being deleted", original.Name)
	}
	// Even an empty deployment UID marks a spec-managed alias.
	for _, key := range []string{fv1.SpecDeploymentUIDAnnotation, fv1.SpecDeploymentNameAnnotation} {
		before, had := original.Annotations[key]
		now, has := cur.Annotations[key]
		if had != has || before != now {
			return fmt.Errorf("function alias %q changed deployment ownership", original.Name)
		}
	}
	return nil
}
