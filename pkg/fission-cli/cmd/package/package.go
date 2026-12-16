// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package _package

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"errors"

	"github.com/dchest/uniuri"
	apiv1 "k8s.io/api/core/v1"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	pkgutil "github.com/fission/fission/pkg/fission-cli/cmd/package/util"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec"
	spectypes "github.com/fission/fission/pkg/fission-cli/cmd/spec/types"
	"github.com/fission/fission/pkg/fission-cli/console"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	"github.com/fission/fission/pkg/fission-cli/util"
	"github.com/fission/fission/pkg/utils"
)

// secretFlagRequiresURL validates that a credential secret flag rides a
// single URL archive argument (RFC-0031): local files upload to storagesvc,
// whose internal HMAC transport must never mix with external credentials,
// and the CLI cannot hash a private URL it holds no credentials for.
func secretFlagRequiresURL(secretFlag, archiveFlag string, files []string) error {
	if len(files) == 1 && utils.IsURL(files[0]) {
		return nil
	}
	return fmt.Errorf("--%v requires --%v to be a single URL", secretFlag, archiveFlag)
}

// attachArchiveSecret sets the RFC-0031 SecretRef on a freshly built url
// archive and reapplies an explicitly provided checksum. CreateArchive is
// called with insecure=true for credentialed URLs — the anonymous
// checksum-generation download would 401 against a private store, and the
// CLI must never hold the archive credentials (they live in the cluster
// Secret, read by the fetcher at fetch time).
func attachArchiveSecret(archive *fv1.Archive, secretName, checksum string) {
	archive.SecretRef = &apiv1.LocalObjectReference{Name: secretName}
	if checksum != "" {
		archive.Checksum = fv1.Checksum{Type: fv1.ChecksumTypeSHA256, Sum: checksum}
	}
}

// CreateArchive returns a fv1.Archive made from an archive .  If specFile, then
// create an archive upload spec in the specs directory; otherwise
// upload the archive using client.  noZip avoids zipping the
// includeFiles, but is ignored if there's more than one includeFile.
// CreateArchive builds (and, for non-spec mode, uploads) the archive for the
// given files. namespace scopes a real upload to its owning tenant (see
// UploadArchiveFile); spec mode returns a spec-reference URL and never uploads,
// so namespace is unused there.
func CreateArchive(client cmd.Client, input cli.Input, includeFiles []string, noZip bool, insecure bool, checksum string, specDir string, specFile string, namespace string) (*fv1.Archive, error) {
	// get root dir
	var rootDir string
	var err error

	if input.Bool(flagkey.SpecSave) {
		if specDir == "" {
			specDir = util.GetSpecDir(input)
		}
		rootDir, err = filepath.Abs(filepath.Join(specDir, ".."))
		if err != nil {
			return nil, fmt.Errorf("error getting root directory of spec directory: %w", err)
		}
	}
	var errs error
	fileURL := ""

	if len(includeFiles) == 0 {
		return nil, errors.New("no archive inputs")
	}
	// check files existence
	patterns := make([]string, 0, len(includeFiles))
	for _, path := range includeFiles {
		// ignore http files
		if utils.IsURL(path) {
			if len(includeFiles) > 1 {
				// It's intentional to disallow the user to provide file and URL at the same time.
				return nil, errors.New("unable to create an archive that contains both file and URL")
			}
			fileURL = path
			break
		}

		if path == "" {
			return nil, errors.New("empty archive pattern")
		}
		if rootDir != "" {
			// Persist the pattern relative to the project so that apply can
			// resolve it from another working directory or a moved checkout.
			absolute, err := filepath.Abs(path)
			if err != nil {
				return nil, err
			}
			relative, err := filepath.Rel(rootDir, absolute)
			if err != nil || !filepath.IsLocal(relative) {
				return nil, fmt.Errorf("archive input %q is outside the spec project %q", path, rootDir)
			}
			path = filepath.ToSlash(relative)
		}
		patterns = append(patterns, path)
		files, err := spec.MatchArchiveGlob(rootDir, path)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("error finding all globs: %w", err))
			continue
		}

		if len(files) == 0 {
			errs = errors.Join(errs, fmt.Errorf("error finding any files with path \"%v\"", path))
		}
	}

	if errs != nil {
		return nil, errs
	}

	if len(fileURL) > 0 {
		if insecure {
			return &fv1.Archive{
				Type: fv1.ArchiveTypeUrl,
				URL:  fileURL,
			}, nil
		}

		var csum *fv1.Checksum

		if len(checksum) > 0 {
			csum = &fv1.Checksum{
				Type: fv1.ChecksumTypeSHA256,
				Sum:  checksum,
			}
		} else {
			console.Info(fmt.Sprintf("Downloading file to generate SHA256 checksum. To skip this step, please use --%v / --%v / --%v",
				flagkey.PkgSrcChecksum, flagkey.PkgDeployChecksum, flagkey.PkgInsecure))

			req, err := http.NewRequestWithContext(input.Context(), http.MethodGet, fileURL, nil)
			if err != nil {
				return nil, err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return nil, fmt.Errorf("error downloading file from the given URL: %w", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return nil, fmt.Errorf("error downloading file from the given URL: %s", resp.Status)
			}
			csum, err = utils.GetChecksum(resp.Body)
			if err != nil {
				return nil, fmt.Errorf("error generating file SHA256 checksum: %w", err)
			}
		}

		return &fv1.Archive{
			Type:     fv1.ArchiveTypeUrl,
			URL:      fileURL,
			Checksum: *csum,
		}, nil
	}

	if input.Bool(flagkey.SpecSave) || input.Bool(flagkey.SpecDry) {
		// create an ArchiveUploadSpec and reference it from the archive
		aus := &spectypes.ArchiveUploadSpec{
			Name:         archiveName("", patterns),
			IncludeGlobs: patterns,
		}

		if input.Bool(flagkey.SpecDry) {
			err := spec.SpecDryArchiveUploadSpec(*aus)
			if err != nil {
				return nil, err
			}
		} else if input.Bool(flagkey.SpecSave) {
			// check if this AUS exists in the specs; if so, don't create a new one
			specIgnore := util.GetSpecIgnore(input)
			fr, err := spec.ReadSpecs(specDir, specIgnore, false)
			if err != nil {
				return nil, fmt.Errorf("error reading specs: %w", err)
			}

			if oldAus := fr.ArchiveUploadSpecInSpecs(aus, false, true); oldAus != nil {
				fmt.Printf("Re-using previously created archive %v\n", oldAus.Name)
				aus.Name = oldAus.Name
			} else {
				// save the uploadspec
				err := spec.SpecSaveArchiveUploadSpec(*aus, specFile, false)
				if err != nil {
					return nil, fmt.Errorf("error saving archive spec: %w", err)
				}
			}
		}

		// create the archive object
		archive := fv1.Archive{
			Type: fv1.ArchiveTypeUrl,
			URL:  fmt.Sprintf("%v%v", spec.ARCHIVE_URL_PREFIX, aus.Name),
		}
		return &archive, nil
	}

	return uploadLocalArchive(input.Context(), client, includeFiles, noZip, namespace)
}

// uploadLocalArchive owns the temporary ZIP until the upload returns.
// Only regular files can bypass packaging, even when noZip is requested.
func uploadLocalArchive(ctx context.Context, client cmd.Client, inputs []string, noZip bool, namespace string) (*fv1.Archive, error) {
	files, err := utils.FindAllGlobs(inputs...)
	if err != nil {
		return nil, fmt.Errorf("error finding all globs: %w", err)
	}
	if len(files) == 1 {
		info, err := os.Stat(files[0])
		if err != nil {
			return nil, fmt.Errorf("open input file %v: %w", files[0], err)
		}
		if info.Mode().IsRegular() {
			if match, _ := utils.IsZip(ctx, files[0]); match || noZip {
				return pkgutil.UploadArchiveFile(ctx, client, files[0], namespace)
			}
		}
	}
	tmpDir, err := utils.GetTempDir()
	if err != nil {
		return nil, fmt.Errorf("create temporary archive directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	archivePath, err := utils.MakeZipArchiveWithGlobs(ctx, filepath.Join(tmpDir, "package.zip"), inputs...)
	if err != nil {
		return nil, fmt.Errorf("create archive file: %w", err)
	}
	return pkgutil.UploadArchiveFile(ctx, client, archivePath, namespace)
}

// Name an archive
func archiveName(givenNameHint string, includedFiles []string) string {
	if len(givenNameHint) > 0 {
		return fmt.Sprintf("%v-%v", givenNameHint, uniuri.NewLen(4))
	}
	if len(includedFiles) == 0 {
		return uniuri.NewLen(8)
	}
	return fmt.Sprintf("%v-%v", util.KubifyName(includedFiles[0]), uniuri.NewLen(4))
}

func GetFunctionsByPackage(ctx context.Context, client cmd.Client, pkgName, pkgNamespace string) ([]fv1.Function, error) {
	fnList, err := client.FissionClientSet.CoreV1().Functions(pkgNamespace).List(ctx, v1.ListOptions{})
	if err != nil {
		return nil, err
	}
	fns := []fv1.Function{}
	for _, fn := range fnList.Items {
		if ref := fn.ResolvedPackageRef(); ref.Name == pkgName && ref.Namespace == fn.Namespace {
			fns = append(fns, fn)
		}
	}
	return fns, nil
}
