// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package tenant

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	"github.com/fission/fission/pkg/fission-cli/util"
)

func Enable(input cli.Input) error {
	return (&EnableSubCommand{}).do(input)
}

type EnableSubCommand struct {
	cmd.CommandActioner
}

func (opts *EnableSubCommand) do(input cli.Input) error {
	namespace := input.String(flagkey.Namespace)
	if namespace == "" {
		return fmt.Errorf("--%s is required: the namespace to onboard", flagkey.Namespace)
	}
	ctx := input.Context()
	tenants := opts.Client().FissionClientSet.CoreV1().FissionTenants()

	fnNS := input.String(flagkey.TenantFunctionNamespace)
	builderNS := input.String(flagkey.TenantBuilderNamespace)

	existing, err := lookupTenant(ctx, tenants, namespace)
	if err != nil {
		return err
	}
	if existing != nil {
		apply := func(cur *v1.FissionTenant) error {
			if cur.DeletionTimestamp != nil || cur.Spec.Namespace != namespace {
				return fmt.Errorf("tenant %q is being deleted or changed namespace", cur.Name)
			}
			if input.IsSet(flagkey.TenantFunctionNamespace) {
				cur.Spec.FunctionNamespace = fnNS
			}
			if input.IsSet(flagkey.TenantBuilderNamespace) {
				cur.Spec.BuilderNamespace = builderNS
			}
			return nil
		}
		before := existing.Spec
		if err := apply(existing); err != nil {
			return err
		}
		if before == existing.Spec {
			fmt.Printf("tenant for namespace %q already enabled\n", namespace)
			return nil
		}
		if _, err := util.UpdatePrepared(ctx, tenants, existing, apply); err != nil {
			return fmt.Errorf("error updating tenant %q: %w", existing.Name, err)
		}
		fmt.Printf("tenant for namespace %q updated\n", namespace)
		return nil
	}

	ft := &v1.FissionTenant{
		ObjectMeta: metav1.ObjectMeta{Name: namespace},
		Spec: v1.FissionTenantSpec{
			Namespace:         namespace,
			FunctionNamespace: fnNS,
			BuilderNamespace:  builderNS,
		},
	}
	if _, err := tenants.Create(ctx, ft, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("error enabling tenant %q: %w", namespace, err)
	}
	fmt.Printf("tenant %q enabled; run 'fission tenant status -n %s' to check readiness\n", namespace, namespace)
	return nil
}
