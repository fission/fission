// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package _package

import (
	"bytes"
	"fmt"
	"io"
	"os"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	pkgutil "github.com/fission/fission/pkg/fission-cli/cmd/package/util"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	"github.com/fission/fission/pkg/fission-cli/util"
)

type GetSubCommand struct {
	cmd.CommandActioner
	name        string
	namespace   string
	output      string
	archiveType string
}

func GetSrc(input cli.Input) error {
	opts := &GetSubCommand{}
	opts.archiveType = util.SOURCE_ARCHIVE
	return opts.do(input)
}

func GetDeploy(input cli.Input) error {
	opts := &GetSubCommand{}
	opts.archiveType = util.DEPLOY_ARCHIVE
	return opts.do(input)
}

func (opts *GetSubCommand) do(input cli.Input) error {
	err := opts.complete(input)
	if err != nil {
		return err
	}
	return opts.run(input)
}

func (opts *GetSubCommand) complete(input cli.Input) (err error) {
	opts.name = input.String(flagkey.PkgName)
	_, opts.namespace, err = opts.GetResourceNamespace(input)
	if err != nil {
		return fv1.AggregateValidationErrors("Package", err)
	}
	opts.output = input.String(flagkey.PkgOutput)
	return nil
}

func (opts *GetSubCommand) run(input cli.Input) error {
	pkg, err := opts.Client().FissionClientSet.CoreV1().Packages(opts.namespace).Get(input.Context(), opts.name, metav1.GetOptions{})
	if err != nil {
		return err
	}

	var reader io.Reader
	var checksum fv1.Checksum
	archive := pkg.Spec.Source
	if (opts.archiveType == util.DEPLOY_ARCHIVE || archive.Type == "") && (pkg.Spec.Deployment.Type != "") {
		archive = pkg.Spec.Deployment
	}

	switch archive.Type {
	case fv1.ArchiveTypeLiteral:
		reader = bytes.NewReader(archive.Literal)
	case fv1.ArchiveTypeUrl:
		checksum = archive.Checksum
		if archive.SecretRef != nil {
			// The archive is behind authentication (RFC-0031); the CLI holds
			// no credentials by design (they live only in the cluster Secret,
			// read by the fetcher). Fail with a clear reason instead of a bare
			// 401 from the anonymous download below.
			return fmt.Errorf("package %s archive at %s requires credentials (secret %q) and cannot be downloaded through the CLI; fetch it directly with those credentials",
				opts.name, archive.URL, archive.SecretRef.Name)
		}
		readCloser, err := pkgutil.DownloadStrorageURL(input.Context(), opts.Client(), archive.URL)
		if err != nil {
			return fmt.Errorf("error downloading from storage service url: %s: %w", archive.URL, err)
		}
		defer readCloser.Close()
		reader = readCloser
	case fv1.ArchiveTypeOCI:
		image := "(unknown)"
		if archive.OCI != nil {
			image = archive.OCI.Image
		}
		return fmt.Errorf("package %s delivers its code as an OCI image and has no downloadable archive; pull %q with your registry tooling instead", opts.name, image)
	}

	if reader == nil {
		return fmt.Errorf("package %s has no archive content to download", opts.name)
	}

	if len(opts.output) > 0 {
		return pkgutil.WritePackageArchive(input.Context(), opts.output, reader, checksum)
	}
	return pkgutil.CopyArchive(os.Stdout, reader, checksum)
}
