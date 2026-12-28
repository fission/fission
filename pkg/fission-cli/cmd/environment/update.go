// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package environment

import (
	"errors"
	"fmt"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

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
}

func Update(input cli.Input) error {
	return (&UpdateSubCommand{}).do(input)
}

func (opts *UpdateSubCommand) do(input cli.Input) error {
	_, namespace, err := opts.GetResourceNamespace(input)
	if err != nil {
		return fmt.Errorf("error updating environment: %w", err)
	}
	envs := opts.Client().FissionClientSet.CoreV1().Environments(namespace)
	name := input.String(flagkey.EnvName)
	ctx := input.Context()
	env, err := envs.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("error finding environment: %w", err)
	}
	if input.Bool(flagkey.SpecSave) {
		if _, err := updateExistingEnvironmentWithCmd(env, input); err != nil {
			return err
		}
		if err := env.Validate(); err != nil {
			return fv1.AggregateValidationErrors("Environment", err)
		}
		return spec.SpecSave(env, fmt.Sprintf("env-%s.yaml", name), true)
	}

	// Apply only the requested fields to each fresh version. A replacement
	// with the same name is a different Environment, even on the first retry.
	uid := env.UID
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if env == nil {
			current, err := envs.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			if current.UID != uid {
				return fmt.Errorf("environment %s/%s was replaced", namespace, name)
			}
			env = current
		}
		if _, err := updateExistingEnvironmentWithCmd(env, input); err != nil {
			return err
		}
		_, err := envs.Update(ctx, env, metav1.UpdateOptions{})
		env = nil
		return err
	})
	if err != nil {
		return fmt.Errorf("error updating environment: %w", err)
	}
	fmt.Printf("environment '%v' updated\n", name)
	return nil
}

// updateExistingEnvironmentWithCmd updates a existing environment's value based on CLI input.
func updateExistingEnvironmentWithCmd(env *fv1.Environment, input cli.Input) (*fv1.Environment, error) {
	var errs error

	if input.IsSet(flagkey.EnvImage) {
		env.Spec.Runtime.Image = input.String(flagkey.EnvImage)
	}

	if input.IsSet(flagkey.EnvBuilderImage) {
		env.Spec.Builder.Image = input.String(flagkey.EnvBuilderImage)
	}

	if input.IsSet(flagkey.EnvBuildcommand) {
		env.Spec.Builder.Command = input.String(flagkey.EnvBuildcommand)
	}

	if env.Spec.Version == 1 && (len(env.Spec.Builder.Image) > 0 || len(env.Spec.Builder.Command) > 0) {
		errs = errors.Join(errs, errors.New("version 1 Environments do not support builders. Must specify --version=2"))
	}
	if input.IsSet(flagkey.EnvExternalNetwork) {
		env.Spec.AllowAccessToExternalNetwork = input.Bool(flagkey.EnvExternalNetwork)
	}

	if input.IsSet(flagkey.EnvPoolsize) {
		env.Spec.Poolsize = input.Int(flagkey.EnvPoolsize)
		if env.Spec.Poolsize < 1 {
			console.Warn("poolsize is not positive, if you are using pool manager please set positive value")
		}
	}

	if input.IsSet(flagkey.EnvGracePeriod) {
		env.Spec.TerminationGracePeriod = new(input.Int64(flagkey.EnvGracePeriod))
	}

	if input.IsSet(flagkey.EnvKeeparchive) {
		env.Spec.KeepArchive = input.Bool(flagkey.EnvKeeparchive)
	}

	if input.IsSet(flagkey.EnvImagePullSecret) {
		env.Spec.ImagePullSecret = input.String(flagkey.EnvImagePullSecret)
	}

	if input.IsSet(flagkey.EnvRuntimeClass) {
		rc := input.String(flagkey.EnvRuntimeClass)
		if rc == "" {
			env.Spec.RuntimeClassName = nil
		} else {
			env.Spec.RuntimeClassName = &rc
		}
	}

	resources, err := util.GetResourceReqs(input, &env.Spec.Resources)
	if err != nil {
		errs = errors.Join(errs, err)
	} else {
		env.Spec.Resources = *resources
	}

	if input.IsSet(flagkey.EnvRuntime) {
		runtimeEnvParams := input.StringSlice(flagkey.EnvRuntime)
		runtimeEnvList := util.GetEnvVarFromStringSlice(runtimeEnvParams)
		if env.Spec.Runtime.Container == nil {
			env.Spec.Runtime.Container = &v1.Container{}
		}
		env.Spec.Runtime.Container.Env = runtimeEnvList
	}

	errs = errors.Join(errs, util.ApplyLabelsAndAnnotations(input, &env.ObjectMeta))
	if errs != nil {
		return nil, errs
	}

	return env, nil
}
