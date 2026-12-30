// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package _package

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
)

type RebuildSubCommand struct {
	cmd.CommandActioner
	name      string
	namespace string
}

func Rebuild(input cli.Input) error {
	return (&RebuildSubCommand{}).do(input)
}

func (opts *RebuildSubCommand) do(input cli.Input) error {
	err := opts.complete(input)
	if err != nil {
		return err
	}
	return opts.run(input)
}

func (opts *RebuildSubCommand) complete(input cli.Input) (err error) {
	opts.name = input.String(flagkey.PkgName)
	_, opts.namespace, err = opts.GetResourceNamespace(input)
	if err != nil {
		return fv1.AggregateValidationErrors("Package", err)
	}
	return nil
}

func (opts *RebuildSubCommand) run(input cli.Input) error {
	pkg, err := opts.Client().FissionClientSet.CoreV1().Packages(opts.namespace).Get(input.Context(), opts.name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("package %s not found: %w", opts.name, err)
	}

	if pkg.Status.BuildStatus != fv1.BuildStatusFailed {
		return fmt.Errorf("package %v is not in %v state",
			pkg.Name, fv1.BuildStatusFailed)
	}

	updated, err := updatePackageStatus(input.Context(), opts.Client(), pkg, fv1.BuildStatusPending, fv1.BuildStatusFailed)
	if err != nil {
		return fmt.Errorf("update package status: %w", err)
	}

	fmt.Fprintf(input.Stdout(), "Retrying build for pkg %v\n", pkg.Name)
	if input.Bool(flagkey.PkgWatch) {
		return (BuildWatch{Target: updated.ObjectMeta, RequestID: updated.Status.BuildRequestID}).Wait(input, opts.Client())
	}
	fmt.Fprintf(input.Stdout(), "Use \"fission pkg info --name %v\" to view status\n", pkg.Name)
	return nil
}
