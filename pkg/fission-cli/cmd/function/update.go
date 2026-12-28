// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package function

import (
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	_package "github.com/fission/fission/pkg/fission-cli/cmd/package"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec"
	"github.com/fission/fission/pkg/fission-cli/console"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	"github.com/fission/fission/pkg/fission-cli/util"
)

type UpdateSubCommand struct {
	cmd.CommandActioner
	function    *fv1.Function
	specFile    string
	originalRef fv1.PackageRef
	originalEnv fv1.EnvironmentReference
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
	fnName := input.String(flagkey.FnName)
	_, fnNamespace, err := opts.GetResourceNamespace(input)
	if err != nil {
		return fmt.Errorf("error in updating function : %w", err)
	}
	if input.Bool(flagkey.SpecSave) {
		opts.specFile = fmt.Sprintf("function-%s.yaml", fnName)
	}

	function, err := opts.Client().FissionClientSet.CoreV1().Functions(fnNamespace).Get(input.Context(), input.String(flagkey.FnName), metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read function '%v': %w", fnName, err)
	}

	opts.originalRef = function.Spec.Package.PackageRef
	opts.originalEnv = function.Spec.Environment
	if err := opts.applyFlags(input, function); err != nil {
		return err
	}

	return opts.preparePackage(input, function)
}

// applyFlags can run again on a fresh Function. Keep archive uploads,
// builds and updates to other functions outside this retry path.
func (opts *UpdateSubCommand) applyFlags(input cli.Input, function *fv1.Function) error {
	if function.DeletionTimestamp != nil {
		return fmt.Errorf("function %s is being deleted", function.Name)
	}
	fnNamespace := function.Namespace
	var err error
	entrypoint := input.String(flagkey.FnEntrypoint)

	secretNames := input.StringSlice(flagkey.FnSecret)
	cfgMapNames := input.StringSlice(flagkey.FnCfgMap)

	// Only overwrite secret/configmap refs when the flag was provided, so an
	// update that doesn't mention them leaves the existing refs intact. Missing
	// resources warn but don't abort (the update path is lenient).
	if len(secretNames) > 0 {
		secrets, err := util.ResolveSecretReferences(input.Context(), opts.Client().KubernetesClient, secretNames, fnNamespace, true, false)
		if err != nil {
			return err
		}
		function.Spec.Secrets = secrets
	}

	if len(cfgMapNames) > 0 {
		configMaps, err := util.ResolveConfigMapReferences(input.Context(), opts.Client().KubernetesClient, cfgMapNames, fnNamespace, true, false)
		if err != nil {
			return err
		}
		function.Spec.ConfigMaps = configMaps
	}

	if err := applyFunctionEnvFlags(input, function); err != nil {
		return err
	}

	if len(entrypoint) > 0 {
		function.Spec.Package.FunctionName = entrypoint
	}

	if input.IsSet(flagkey.FnExecutionTimeout) {
		fnTimeout := input.Int(flagkey.FnExecutionTimeout)
		if fnTimeout <= 0 {
			return fmt.Errorf("--%v must be greater than 0", flagkey.FnExecutionTimeout)
		}
		function.Spec.FunctionTimeout = fnTimeout
	}

	if input.IsSet(flagkey.FnIdleTimeout) {
		fnTimeout := input.Int(flagkey.FnIdleTimeout)
		function.Spec.IdleTimeout = &fnTimeout
	}

	// --streaming toggles the streaming config; when off it clears it (classic
	// path). The other --streaming* flags only take effect alongside --streaming.
	if input.IsSet(flagkey.FnStreaming) {
		function.Spec.Streaming = getStreamingConfig(input)
	}

	// --expose-as-mcp toggles the MCP tool config; when off it clears it. The
	// other --tool-* flags merge onto the existing config (only set fields change).
	if input.IsSet(flagkey.FnExposeAsMCP) {
		toolConfig, err := getToolConfig(input, function.Spec.Tool)
		if err != nil {
			return err
		}
		function.Spec.Tool = toolConfig
	}

	// --state toggles the keyed-state config; when off it clears it (opt-out
	// retains the keyspace data — see statesvc's reconciler). The other
	// --state-* flags merge onto the existing config (only set fields change).
	if input.IsSet(flagkey.FnState) {
		function.Spec.State = getStateConfig(input, function.Spec.State)
	}

	// The --async-* flags merge onto the existing InvocationConfig (only set fields
	// change); an empty --async-on-success/--async-on-failure (or -topic variant)
	// clears that destination.
	function.Spec.Invocation, err = getInvocationConfig(input, function.Spec.Invocation)
	if err != nil {
		return err
	}

	// --versioning toggles the versioning config; 'off' clears it.
	// --retain-versions merges onto the existing (or newly-set) config and
	// requires versioning to be enabled either way.
	function.Spec.Versioning, err = getVersioningConfig(input, function.Spec.Versioning)
	if err != nil {
		return err
	}

	err = checkExecutorPoolManager(input, function.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType)
	if err != nil {
		return err
	}

	if input.IsSet(flagkey.FnConcurrency) {
		function.Spec.Concurrency = input.Int(flagkey.FnConcurrency)
	}

	if input.IsSet(flagkey.FnRequestsPerPod) {
		function.Spec.RequestsPerPod = input.Int(flagkey.FnRequestsPerPod)
	}

	if input.IsSet(flagkey.FnRetainPods) {
		function.Spec.RetainPods = input.Int(flagkey.FnRetainPods)
	}

	if input.IsSet(flagkey.FnProvisionedConcurrency) || input.IsSet(flagkey.FnProvisionedSchedule) {
		existing := function.Spec.ProvisionedConcurrency
		provisionedConcurrency, err := getProvisionedConcurrencyConfig(input)
		if err != nil {
			return err
		}
		// Preserve configured windows when only the base target was given, so
		// bumping --provisioned-concurrency does not silently drop the schedule.
		if provisionedConcurrency != nil && existing != nil && !input.IsSet(flagkey.FnProvisionedSchedule) {
			provisionedConcurrency.Windows = existing.Windows
		}
		function.Spec.ProvisionedConcurrency = provisionedConcurrency
	}

	if input.IsSet(flagkey.FnOnceOnly) {
		function.Spec.OnceOnly = input.Bool(flagkey.FnOnceOnly)
	}
	strategy, err := getInvokeStrategy(input, &function.Spec.InvokeStrategy)
	if err != nil {
		return err
	}
	function.Spec.InvokeStrategy = *strategy

	resReqs, err := util.GetResourceReqs(input, &function.Spec.Resources)
	if err != nil {
		return err
	}

	function.Spec.Resources = *resReqs

	return util.ApplyLabelsAndAnnotations(input, &function.ObjectMeta)
}

func (opts *UpdateSubCommand) preparePackage(input cli.Input, function *fv1.Function) error {
	fnNamespace := function.Namespace
	pkgName := input.String(flagkey.FnPackageName)
	if len(pkgName) == 0 {
		pkgName = function.Spec.Package.PackageRef.Name
	}

	pkg, err := opts.Client().FissionClientSet.CoreV1().Packages(fnNamespace).Get(input.Context(), pkgName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read package '%v.%v'. Pkg should be present in the same ns as the function: %w", pkgName, fnNamespace, err)
	}

	forceUpdate := input.Bool(flagkey.PkgForce)

	fnList, err := _package.GetFunctionsByPackage(input.Context(), opts.Client(), pkg.Name, pkg.Namespace)
	if err != nil {
		return fmt.Errorf("error getting function list: %w", err)
	}

	if !forceUpdate && len(fnList) > 1 {
		return fmt.Errorf("package is used by multiple functions, use --%v to force update", flagkey.PkgForce)
	}

	newPkgMeta, err := _package.UpdatePackage(input, opts.Client(), opts.specFile, pkg)
	if err != nil {
		return fmt.Errorf("error updating package '%v': %w", pkgName, err)
	}

	// the package resource version of function has been changed,
	// we need to update function resource version to prevent conflict.
	// TODO: remove this block when deprecating pkg flags of function command.
	if !input.Bool(flagkey.SpecSave) && pkg.ResourceVersion != newPkgMeta.ResourceVersion {
		var fns []fv1.Function
		// don't update the package resource version of the function we are currently
		// updating to prevent update conflict.
		for _, fn := range fnList {
			if fn.UID != function.UID {
				fns = append(fns, fn)
			}
		}
		err = _package.UpdateFunctionPackageResourceVersion(input.Context(), opts.Client(), newPkgMeta, fns...)
		if err != nil {
			return fmt.Errorf("error updating function package reference resource version: %w", err)
		}
	}

	// TODO : One corner case where user just updates the pkg reference with fnUpdate, but internally this new pkg reference
	// references a diff env than the spec

	// Two distinct situations hide behind "update the package reference", and
	// conflating them breaks one or the other:
	//
	//   - RE-POINTING at a different package (`--pkg <other>`). The reference
	//     must move even though this command never wrote that package, so
	//     UpdatePackage hands back its no-op result — the very ObjectMeta it
	//     was given. Guarding on ResourceVersion here would leave the function
	//     serving its old package forever.
	//
	//   - REFRESHING the stamp on the SAME package. Here the ResourceVersion
	//     is the whole payload: bumping it is what recycles pods. But it is
	//     only ours to bump when THIS command actually wrote the package.
	//     Copying whatever ResourceVersion the package happens to carry also
	//     picks up controller STATUS writes — a FunctionSpec change with no
	//     content behind it, which mints an RFC-0025 version for an update
	//     that changed nothing about the code. A Git-applied content change
	//     needs no help from here: buildermgr re-stamps for it (RFC-0029 §3).
	ref := function.ResolvedPackageRef()
	repointing := ref.Name != newPkgMeta.Name || ref.Namespace != newPkgMeta.Namespace
	if repointing || pkg.ResourceVersion != newPkgMeta.ResourceVersion {
		function.Spec.Package.PackageRef = fv1.PackageRef{
			Namespace:       newPkgMeta.Namespace,
			Name:            newPkgMeta.Name,
			ResourceVersion: newPkgMeta.ResourceVersion,
		}
	}

	if function.Spec.Environment.Name != pkg.Spec.Environment.Name {
		console.Warn("Function's environment is different than package's environment, package's environment will be used for updating function")
		function.Spec.Environment.Name = pkg.Spec.Environment.Name
		function.Spec.Environment.Namespace = pkg.Spec.Environment.Namespace
	}

	opts.function = function
	return nil
}

func (opts *UpdateSubCommand) reapply(input cli.Input, cur *fv1.Function) error {
	if cur.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType == fv1.ExecutorTypeContainer {
		return fmt.Errorf("function %s now uses a container executor", cur.Name)
	}
	if err := opts.applyFlags(input, cur); err != nil {
		return err
	}
	desired := opts.function.Spec
	ref := cur.Spec.Package.PackageRef
	if desired.Package.PackageRef == opts.originalRef && desired.Environment == opts.originalEnv {
		return nil
	}

	// A prepared package edit belongs to the original binding. A builder
	// can refresh its stamp during this command. Resource versions are
	// opaque, so never replace a concurrent stamp on the same binding.
	original := opts.originalRef.WithDefaultNamespace(cur.Namespace)
	current := cur.ResolvedPackageRef()
	target := opts.function.ResolvedPackageRef()
	if current.Name != original.Name || current.Namespace != original.Namespace ||
		(cur.Spec.Environment != opts.originalEnv && cur.Spec.Environment != desired.Environment) {
		return fmt.Errorf("function %s changed package or environment during update", cur.Name)
	}
	if ref.ResourceVersion == original.ResourceVersion || target.Name != original.Name || target.Namespace != original.Namespace {
		cur.Spec.Package.PackageRef = desired.Package.PackageRef
	}
	cur.Spec.Environment = desired.Environment
	return nil
}

func saveUpdatedFunction(fn *fv1.Function, filename string) error {
	if err := fn.Validate(); err != nil {
		return fv1.AggregateValidationErrors("Function", err)
	}
	if err := spec.SpecSave(fn, filename, false); err != nil {
		return fmt.Errorf("error saving function spec: %w", err)
	}
	return nil
}

func (opts *UpdateSubCommand) run(input cli.Input) error {
	if input.Bool(flagkey.SpecSave) {
		return saveUpdatedFunction(opts.function, opts.specFile)
	}
	// The package update already ran in complete(); only the function write is retried here.
	saved, err := util.UpdatePrepared(input.Context(),
		opts.Client().FissionClientSet.CoreV1().Functions(opts.function.Namespace),
		opts.function, func(cur *fv1.Function) error { return opts.reapply(input, cur) })
	if err != nil {
		return fmt.Errorf("error updating function: %w", err)
	}

	fmt.Printf("Function '%v' updated\n", opts.function.Name)
	if hint := versioningAutoHint(saved); hint != "" {
		fmt.Print(hint)
	}
	return nil
}

// versioningAutoHint returns the breadcrumb line printed after a successful
// `fn update` when the function's versioning mode is auto, or "" when it
// isn't opted in. Auto-versioning mints a new FunctionVersion asynchronously
// once the package build succeeds — not synchronously with this update — so
// the hint tells the caller where to watch for it rather than leaving them
// to wonder why `fn get --version` doesn't show a new version yet.
func versioningAutoHint(fn *fv1.Function) string {
	if fn.Spec.Versioning == nil || fn.Spec.Versioning.Mode != fv1.VersioningModeAuto {
		return ""
	}
	return fmt.Sprintf("versioning=auto: a new version is minted once the build succeeds (fission fn versions --name %v)\n", fn.Name)
}
