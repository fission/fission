// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package _package

import (
	"context"
	"errors"
	"fmt"
	"time"

	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/conditions"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	"github.com/fission/fission/pkg/fission-cli/util"
)

type UpdateSubCommand struct {
	cmd.CommandActioner
	pkgName      string
	pkgNamespace string
	force        bool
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

func (opts *UpdateSubCommand) complete(input cli.Input) (err error) {
	opts.pkgName = input.String(flagkey.PkgName)
	_, opts.pkgNamespace, err = opts.GetResourceNamespace(input)
	if err != nil {
		return fv1.AggregateValidationErrors("Package", err)
	}
	opts.force = input.Bool(flagkey.PkgForce)
	return nil
}

func (opts *UpdateSubCommand) run(input cli.Input) error {
	pkgName := input.String(flagkey.PkgName)
	pkg, err := opts.Client().FissionClientSet.CoreV1().Packages(opts.pkgNamespace).Get(input.Context(), opts.pkgName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("error getting package: %w", err)
	}

	forceUpdate := input.Bool(flagkey.PkgForce)

	fnList, err := GetFunctionsByPackage(input.Context(), opts.Client(), pkg.Name, pkg.Namespace)
	if err != nil {
		return fmt.Errorf("error getting function list: %w", err)
	}

	if !forceUpdate && len(fnList) > 1 {
		return fmt.Errorf("package is used by multiple functions, use --%v to force update", flagkey.PkgForce)
	}
	specFile := fmt.Sprintf("package-%s.yaml", pkgName)
	newPkgMeta, err := UpdatePackage(input, opts.Client(), specFile, pkg)
	if err != nil {
		return fmt.Errorf("error updating package: %w", err)
	}

	if input.Bool(flagkey.SpecSave) {
		return nil
	}

	if pkg.ResourceVersion != newPkgMeta.ResourceVersion {
		err = UpdateFunctionPackageResourceVersion(input.Context(), opts.Client(), newPkgMeta, fnList...)
		if err != nil {
			return fmt.Errorf("error updating function package reference resource version: %w", err)
		}
	}

	if input.Bool(flagkey.PkgWatch) {
		// UpdatePackage sets BuildStatusPending synchronously (via
		// UpdateStatus, which also stamps LastUpdateTimestamp) whenever the
		// update triggers a rebuild. A fresh read that is still non-terminal
		// obviously needs watching; a fresh read that is ALREADY terminal is
		// only "nothing to watch" when the status timestamp did not move —
		// an advanced timestamp means this update did trigger a build and
		// buildermgr merely finished (or failed) it before our read, so the
		// watch must still run to report the outcome and set the exit code.
		fresh, err := opts.Client().FissionClientSet.CoreV1().Packages(opts.pkgNamespace).Get(input.Context(), newPkgMeta.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("error getting package after update: %w", err)
		}
		buildTriggered := IsBuildInFlight(fresh.Status.BuildStatus) ||
			!fresh.Status.LastUpdateTimestamp.Equal(&pkg.Status.LastUpdateTimestamp)
		if !buildTriggered {
			fmt.Fprintf(input.Stdout(), "Update of package '%v' did not trigger a build; nothing to watch\n", fresh.Name)
			return nil
		}
		return WatchPackageBuild(input, opts.Client(), fresh.Namespace, fresh.Name)
	}

	return nil
}

func UpdatePackage(input cli.Input, client cmd.Client, specFile string, pkg *fv1.Package) (*metav1.ObjectMeta, error) {
	envName := input.String(flagkey.PkgEnvironment)
	srcArchiveFiles := input.StringSlice(flagkey.PkgSrcArchive)
	deployArchiveFiles := input.StringSlice(flagkey.PkgDeployArchive)
	buildcmd := input.String(flagkey.PkgBuildCmd)
	insecure := input.Bool(flagkey.PkgInsecure)
	deployChecksum := input.String(flagkey.PkgDeployChecksum)
	srcChecksum := input.String(flagkey.PkgSrcChecksum)
	deploySecret := input.String(flagkey.PkgDeploySecret)
	srcSecret := input.String(flagkey.PkgSrcSecret)
	code := input.String(flagkey.PkgCode)

	noZip := false
	needToRebuild := false
	needToUpdate := false

	ociImage := input.String(flagkey.PkgOCI)
	if input.IsSet(flagkey.PkgOCI) {
		if input.IsSet(flagkey.PkgCode) || input.IsSet(flagkey.PkgSrcArchive) || input.IsSet(flagkey.PkgDeployArchive) {
			return nil, fmt.Errorf("--%v cannot be combined with --%v, --%v, or --%v", flagkey.PkgOCI, flagkey.PkgCode, flagkey.PkgSrcArchive, flagkey.PkgDeployArchive)
		}
		// Replace the deployment archive wholesale: an OCI archive carries no
		// literal, URL, or checksum (RFC-0001).
		image, digest := splitImageDigest(ociImage)
		pkg.Spec.Deployment = fv1.Archive{
			Type: fv1.ArchiveTypeOCI,
			OCI:  &fv1.OCIArchive{Image: image, Digest: digest},
		}
		needToUpdate = true
	}

	if input.IsSet(flagkey.PkgSrcOCI) {
		if input.IsSet(flagkey.PkgCode) || input.IsSet(flagkey.PkgSrcArchive) || input.IsSet(flagkey.PkgOCI) {
			return nil, fmt.Errorf("--%v cannot be combined with --%v, --%v, or --%v", flagkey.PkgSrcOCI, flagkey.PkgCode, flagkey.PkgSrcArchive, flagkey.PkgOCI)
		}
		// Replace the source archive wholesale (RFC-0031 phase 2): an OCI
		// source carries no literal, URL, checksum, or SecretRef.
		image, digest := splitImageDigest(input.String(flagkey.PkgSrcOCI))
		pkg.Spec.Source = fv1.Archive{
			Type: fv1.ArchiveTypeOCI,
			OCI:  &fv1.OCIArchive{Image: image, Digest: digest},
		}
		needToRebuild = true
		needToUpdate = true
	}

	if input.IsSet(flagkey.PkgCode) {
		deployArchiveFiles = append(deployArchiveFiles, code)
		noZip = true
		needToUpdate = true
	}

	if input.IsSet(flagkey.PkgEnvironment) {
		pkg.Spec.Environment.Name = envName
		needToRebuild = true
		needToUpdate = true
	}

	if input.IsSet(flagkey.PkgBuildCmd) {
		pkg.Spec.BuildCommand = buildcmd
		needToRebuild = true
		needToUpdate = true
	}

	if input.IsSet(flagkey.PkgSrcArchive) {
		if srcSecret != "" {
			if err := secretFlagRequiresURL(flagkey.PkgSrcSecret, flagkey.PkgSrcArchive, srcArchiveFiles); err != nil {
				return nil, err
			}
		}
		srcArchive, err := CreateArchive(client, input, srcArchiveFiles, noZip, insecure || srcSecret != "", srcChecksum, "", "", pkg.Namespace)
		if err != nil {
			return nil, fmt.Errorf("error creating source archive: %w", err)
		}
		if srcSecret != "" {
			attachArchiveSecret(srcArchive, srcSecret, srcChecksum)
		}
		pkg.Spec.Source = *srcArchive
		needToRebuild = true
		needToUpdate = true
	} else if input.IsSet(flagkey.PkgSrcSecret) {
		// Attach, rotate, or (with an empty value) detach the credential on
		// the existing url source archive without re-specifying it. A
		// checksum passed in the same command is applied too (the else-if
		// with PkgSrcChecksum below would otherwise be shadowed).
		if pkg.Spec.Source.URL == "" {
			return nil, fmt.Errorf("--%v: package has no url source archive to attach credentials to", flagkey.PkgSrcSecret)
		}
		if srcSecret == "" {
			pkg.Spec.Source.SecretRef = nil
		} else {
			pkg.Spec.Source.SecretRef = &apiv1.LocalObjectReference{Name: srcSecret}
		}
		if input.IsSet(flagkey.PkgSrcChecksum) {
			pkg.Spec.Source.Checksum = fv1.Checksum{Type: fv1.ChecksumTypeSHA256, Sum: srcChecksum}
		}
		// Rotating the source credential is the documented way to fix a build
		// that failed on a 401: re-queue it, since SecretRef is (by design)
		// excluded from the content hash so nothing else would.
		needToRebuild = true
		needToUpdate = true
	} else if input.IsSet(flagkey.PkgSrcChecksum) {
		pkg.Spec.Source.Checksum = fv1.Checksum{
			Type: fv1.ChecksumTypeSHA256,
			Sum:  srcChecksum,
		}
		needToUpdate = true
	}

	if input.IsSet(flagkey.PkgDeployArchive) || input.IsSet(flagkey.PkgCode) {
		if deploySecret != "" {
			if err := secretFlagRequiresURL(flagkey.PkgDeploySecret, flagkey.PkgDeployArchive, deployArchiveFiles); err != nil {
				return nil, err
			}
		}
		deployArchive, err := CreateArchive(client, input, deployArchiveFiles, noZip, insecure || deploySecret != "", deployChecksum, "", "", pkg.Namespace)
		if err != nil {
			return nil, fmt.Errorf("error creating deploy archive: %w", err)
		}
		if deploySecret != "" {
			attachArchiveSecret(deployArchive, deploySecret, deployChecksum)
		}
		pkg.Spec.Deployment = *deployArchive
		needToUpdate = true
	} else if input.IsSet(flagkey.PkgDeploySecret) {
		// Attach, rotate, or (with an empty value) detach the credential on
		// the existing url deploy archive without re-specifying it. A
		// checksum passed in the same command is applied too (the else-if
		// with PkgDeployChecksum below would otherwise be shadowed).
		if pkg.Spec.Deployment.URL == "" {
			return nil, fmt.Errorf("--%v: package has no url deploy archive to attach credentials to", flagkey.PkgDeploySecret)
		}
		if deploySecret == "" {
			pkg.Spec.Deployment.SecretRef = nil
		} else {
			pkg.Spec.Deployment.SecretRef = &apiv1.LocalObjectReference{Name: deploySecret}
		}
		if input.IsSet(flagkey.PkgDeployChecksum) {
			pkg.Spec.Deployment.Checksum = fv1.Checksum{Type: fv1.ChecksumTypeSHA256, Sum: deployChecksum}
		}
		needToUpdate = true
	} else if input.IsSet(flagkey.PkgDeployChecksum) {
		pkg.Spec.Deployment.Checksum = fv1.Checksum{
			Type: fv1.ChecksumTypeSHA256,
			Sum:  deployChecksum,
		}
		needToUpdate = true
	}

	if !needToUpdate {
		// NOTE: this returns the CALLER'S OWN ObjectMeta, unchanged — nothing
		// was written, so there is no new ResourceVersion to report. Callers
		// must not treat "returned meta == passed-in meta" as "nothing to do":
		// `fn update --pkg <other-package>` lands here (it re-points a function
		// at a package it does not modify) and still has to re-stamp the
		// function's PackageRef, or the function keeps serving the old package.
		return &pkg.ObjectMeta, nil
	}

	// An explicit deployment is ready to serve even if the environment
	// changed in the same command. A retained source is for future builds.
	prebuilt := input.IsSet(flagkey.PkgOCI) || input.IsSet(flagkey.PkgDeployArchive) || input.IsSet(flagkey.PkgCode)
	if prebuilt {
		needToRebuild = false
	}
	// Set package as pending status when needToBuild is true
	if needToRebuild {
		// change into pending state to trigger package build
		pkg.Status = fv1.PackageStatus{
			BuildStatus:         fv1.BuildStatusPending,
			LastUpdateTimestamp: metav1.Time{Time: time.Now().UTC()},
		}
	}

	if input.Bool(flagkey.SpecSave) {
		// if a package with the same spec exists, don't create a new spec file
		fr, err := spec.ReadSpecs(util.GetSpecDir(input), util.GetSpecIgnore(input), false)
		if err != nil {
			return nil, fmt.Errorf("error reading specs: %w", err)
		}

		if existing := fr.PackageInSpecs(pkg, true, true); existing != nil {
			fmt.Printf("Re-using previously created package %s\n", existing.Name)
			return &existing.ObjectMeta, nil
		}

		// SpecSave rejects duplicates. Append this new document so we
		// can create the file or preserve other resources in it.
		err = spec.SpecSave(pkg, specFile, false)
		if err != nil {
			return nil, fmt.Errorf("error saving package spec: %w", err)
		}
		return &pkg.ObjectMeta, nil
	}

	packages := client.FissionClientSet.CoreV1().Packages(pkg.Namespace)

	ctx := input.Context()
	// The desired spec was derived from pkg. A concurrent spec change
	// invalidates that snapshot, but metadata and status writes can be retried.
	newPkg, err := writePackage(ctx, client, pkg, func(cur *fv1.Package) (*fv1.Package, error) {
		cur.Spec = pkg.Spec
		return packages.Update(ctx, cur, metav1.UpdateOptions{})
	})
	if err != nil {
		return nil, fmt.Errorf("update package: %w", err)
	}

	// The spec write may advance generation. Use its response as the target
	// of the separate status write, including on conflict retries.
	if needToRebuild {
		newPkg, err = updatePackageStatus(ctx, client, newPkg, fv1.BuildStatusPending, "")
	} else if prebuilt && !newPkg.Spec.Deployment.IsEmpty() {
		newPkg, err = updatePackageStatus(ctx, client, newPkg, fv1.BuildStatusNone, "")
	}
	if err != nil {
		return nil, fmt.Errorf("update package status: %w", err)
	}

	fmt.Printf("Package '%v' updated\n", newPkg.GetName())

	return &newPkg.ObjectMeta, nil
}

func UpdateFunctionPackageResourceVersion(ctx context.Context, client cmd.Client, pkgMeta *metav1.ObjectMeta, fnList ...fv1.Function) error {
	var errs error

	// update resource version of package reference of functions that shared the same package
	for _, fn := range fnList {
		functions := client.FissionClientSet.CoreV1().Functions(fn.Namespace)
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			cur, err := functions.Get(ctx, fn.Name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			// The list may predate a replacement, reassignment, or a newer
			// stamp from the builder. Resource versions are opaque.
			ref := cur.Spec.Package.PackageRef
			if cur.UID != fn.UID || cur.DeletionTimestamp != nil || ref != fn.Spec.Package.PackageRef ||
				ref.Name != pkgMeta.Name || cur.Namespace != pkgMeta.Namespace ||
				(ref.Namespace != "" && ref.Namespace != pkgMeta.Namespace) || ref.ResourceVersion == pkgMeta.ResourceVersion {
				return nil
			}
			cur.Spec.Package.PackageRef.ResourceVersion = pkgMeta.ResourceVersion
			_, err = functions.Update(ctx, cur, metav1.UpdateOptions{})
			return err
		})
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("error updating package resource version of function '%v': %w", fn.Name, err))
		}
	}

	return errs
}

func writePackage(ctx context.Context, client cmd.Client, target *fv1.Package, write func(*fv1.Package) (*fv1.Package, error)) (*fv1.Package, error) {
	packages := client.FissionClientSet.CoreV1().Packages(target.Namespace)
	var out *fv1.Package
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur, err := packages.Get(ctx, target.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if cur.UID != target.UID || cur.DeletionTimestamp != nil || cur.Generation != target.Generation {
			return fmt.Errorf("package %s changed during update, check the current package and retry", target.Name)
		}
		out, err = write(cur)
		return err
	})
	return out, err
}

func updatePackageStatus(ctx context.Context, client cmd.Client, pkg *fv1.Package, status, required fv1.BuildStatus) (*fv1.Package, error) {
	return writePackage(ctx, client, pkg, func(cur *fv1.Package) (*fv1.Package, error) {
		if required != "" && cur.Status.BuildStatus != required {
			return nil, fmt.Errorf("package %s is no longer in %s state", pkg.Name, required)
		}
		if status == fv1.BuildStatusNone {
			// A deployment archive needs no build. Clear stale errors that
			// would otherwise make the fetcher refuse to serve it.
			switch cur.Status.BuildStatus {
			case fv1.BuildStatusFailed, fv1.BuildStatusPending, fv1.BuildStatusRunning:
				cur.Status.BuildLog = ""
			default:
				return cur, nil
			}
		}
		cur.Status.BuildStatus = status
		conditions.SetPackageBuild(&cur.Status, cur.Generation)
		cur.Status.LastUpdateTimestamp = metav1.Time{Time: time.Now().UTC()}
		return client.FissionClientSet.CoreV1().Packages(pkg.Namespace).UpdateStatus(ctx, cur, metav1.UpdateOptions{})
	})
}
