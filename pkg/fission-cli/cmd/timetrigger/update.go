// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package timetrigger

import (
	"errors"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec"
	"github.com/fission/fission/pkg/fission-cli/console"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	"github.com/fission/fission/pkg/fission-cli/util"
)

type UpdateSubCommand struct {
	cmd.CommandActioner
	trigger *fv1.TimeTrigger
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
	_, namespace, err := opts.GetResourceNamespace(input)
	if err != nil {
		return fmt.Errorf("error in updating time trigger : %w", err)
	}

	tt, err := opts.Client().FissionClientSet.CoreV1().TimeTriggers(namespace).Get(input.Context(), input.String(flagkey.TtName), metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("error getting time trigger: %w", err)
	}

	return opts.apply(input, tt)
}

func (opts *UpdateSubCommand) apply(input cli.Input, tt *fv1.TimeTrigger) error {
	namespace := tt.Namespace
	updated := false
	newCron := input.String("cron")
	if len(newCron) != 0 {
		tt.Spec.Cron = newCron
		updated = true
	}

	fnName := input.String("function")
	if len(fnName) > 0 {
		functionList := []string{fnName}
		err := util.CheckFunctionExistence(input.Context(), opts.Client(), functionList, namespace)
		if err != nil {
			console.Warn(err.Error())
		}
		tt.Spec.Name = fnName
		updated = true
	}

	if input.IsSet(flagkey.TtMethod) {
		tt.Spec.Method = input.String(flagkey.TtMethod)
		updated = true
	}

	if input.IsSet(flagkey.FnSubPath) {
		tt.Spec.Subpath = input.String(flagkey.FnSubPath)
		updated = true
	}

	if !updated {
		return errors.New("nothing to update. Use --cron or --function or --method or --subpath")
	}

	opts.trigger = tt

	return nil
}

func (opts *UpdateSubCommand) run(input cli.Input) error {
	if input.Bool(flagkey.SpecSave) {
		err := opts.trigger.Validate()
		if err != nil {
			return fv1.AggregateValidationErrors("TimeTrigger", err)
		}
		specFile := fmt.Sprintf("timetrigger-%s.yaml", opts.trigger.Name)
		err = spec.SpecSave(opts.trigger, specFile, true)
		if err != nil {
			return fmt.Errorf("error saving time trigger spec: %w", err)
		}
		return nil
	}
	saved, err := util.UpdatePrepared(input.Context(),
		opts.Client().FissionClientSet.CoreV1().TimeTriggers(opts.trigger.Namespace),
		opts.trigger, func(cur *fv1.TimeTrigger) error { return opts.apply(input, cur) })
	if err != nil {
		return fmt.Errorf("error updating Time trigger: %w", err)
	}

	fmt.Printf("trigger '%v' updated\n", opts.trigger.Name)

	t := util.GetServerInfo(input, opts.Client()).ServerTime.CurrentTime.UTC()

	err = getCronNextNActivationTime(saved.Spec.Cron, t, 1)
	if err != nil {
		return fmt.Errorf("error passing cron spec examination: %w", err)
	}

	return nil
}
