// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/util"
	storageSvcClient "github.com/fission/fission/pkg/storagesvc/client"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/uuid"
)

// UploadArchiveFile uploads fileName to storagesvc and returns the resulting
// Archive. When namespace is non-empty the upload is scoped to that tenant, so
// the archive id carries the namespace and storagesvc isolates it from other
// tenants; an empty namespace uploads master-derived/unscoped (the legacy form,
// for callers without an unambiguous owning namespace such as spec apply).
func UploadArchiveFile(ctx context.Context, client cmd.Client, fileName, namespace string) (*fv1.Archive, error) {
	var archive fv1.Archive

	file, err := os.Open(fileName)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}

	if info.Size() < fv1.ArchiveLiteralSizeLimit {
		archive.Type = fv1.ArchiveTypeLiteral
		archive.Literal, err = io.ReadAll(io.LimitReader(file, fv1.ArchiveLiteralSizeLimit))
		if err != nil {
			return nil, err
		}
		if int64(len(archive.Literal)) != info.Size() {
			return nil, errors.New("archive size changed while reading")
		}
	} else {
		storagesvcURL, err := util.GetStorageURL(ctx, client)
		if err != nil {
			return nil, fmt.Errorf("error getting fission storage service URL: %w", err)
		}

		hmacSecret, err := storageSvcClient.HMACSecretFromCluster(ctx, client.KubernetesClient, util.GetFissionNamespace())
		if err != nil {
			return nil, fmt.Errorf("error reading internal-auth secret: %w", err)
		}

		// Scope the upload to the owning namespace when known, so the archive id
		// is namespace-tagged and storagesvc isolates it; falls back to
		// master-derived/unscoped for an empty namespace.
		storageClient := storageSvcClient.MakeClientNS(storagesvcURL.String(), hmacSecret, namespace)
		// TODO add a progress bar
		id, sum, err := storageSvcClient.UploadWithChecksum(ctx, storageClient, fileName, file, info.Size())
		if err != nil {
			return nil, fmt.Errorf("error uploading to fission storage service: %w", err)
		}

		archiveURL, err := GetArchiveURL(ctx, client, id, storagesvcURL)
		if err != nil {
			return nil, fmt.Errorf("could not get URL of archive: %w", err)
		}

		archive.Type = fv1.ArchiveTypeUrl
		archive.URL = archiveURL

		archive.Checksum = sum
	}

	return &archive, nil
}

// GetArchiveURL verifies an upload before publishing its in-cluster address.
// Fetchers must use StorageSvc even for S3. A bucket name alone does not
// identify the endpoint or give readers access to private objects.
func GetArchiveURL(ctx context.Context, client cmd.Client, archiveID string, serverURL *url.URL) (string, error) {
	if err := CheckArchive(ctx, client, archiveID, serverURL); err != nil {
		return "", err
	}
	if client.KubernetesClient == nil {
		return "", errors.New("cannot discover StorageSvc without a Kubernetes client")
	}
	service, err := util.GetSvcName(ctx, client.KubernetesClient, "fission-storage")
	if err != nil {
		return "", err
	}
	return storageSvcClient.MakeClient("http://"+service, nil).GetUrl(archiveID), nil
}

// CheckArchive confirms that the configured service can find the object.
func CheckArchive(ctx context.Context, client cmd.Client, archiveID string, serverURL *url.URL) error {
	hmacSecret, err := storageSvcClient.HMACSecretFromCluster(ctx, client.KubernetesClient, util.GetFissionNamespace())
	if err != nil {
		return err
	}
	infoClient := storageSvcClient.MakeClient(serverURL.String(), hmacSecret)
	resp, err := infoClient.Info(ctx, archiveID)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("error getting archive URL: %s", resp.Status)
	}
	switch backend := resp.Header.Get("X-FISSION-STORAGETYPE"); backend {
	case "local", "s3":
		return nil
	default:
		return fmt.Errorf("unknown storage type %q", backend)
	}
}

func GetContents(filePath string) ([]byte, error) {
	code, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("error reading %v: %w", filePath, err)
	}
	return code, nil
}

// DownloadToTempFile fetches archive file from arbitrary url
// and write it to temp file for further usage
func DownloadToTempFile(fileUrl string) (string, error) {
	reader, err := DownloadURL(fileUrl)
	if err != nil {
		return "", fmt.Errorf("error downloading from url: %v: %w", fileUrl, err)
	}
	defer reader.Close()

	tmpDir, err := utils.GetTempDir()
	if err != nil {
		return "", fmt.Errorf("error creating temp directory %v: %w", tmpDir, err)
	}

	tmpFilename := uuid.NewString()
	destination := filepath.Join(tmpDir, tmpFilename)

	err = WriteArchiveToFile(destination, reader)
	if err != nil {
		_ = os.Remove(tmpDir)
		return "", fmt.Errorf("error writing archive to file %v: %w", destination, err)
	}

	return destination, nil
}

// DownloadURL downloads file from given url
func DownloadURL(fileUrl string) (io.ReadCloser, error) {
	return downloadURL(context.Background(), fileUrl)
}

func downloadURL(ctx context.Context, raw string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	return archiveResponse(http.DefaultClient.Do(req))
}

func archiveResponse(resp *http.Response, err error) (io.ReadCloser, error) {
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%v - HTTP response returned non 200 status", resp.StatusCode)
	}
	return resp.Body, nil
}

func DownloadStrorageURL(ctx context.Context, client cmd.Client, fileUrl string) (io.ReadCloser, error) {
	valid, err := validArchiveURL(fileUrl)
	if err != nil {
		return nil, err
	}
	if !valid {
		return downloadURL(ctx, fileUrl)
	}
	storagesvcURL, err := util.GetStorageURL(ctx, client)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(fileUrl)
	if err != nil {
		return nil, err
	}
	hmacSecret, err := storageSvcClient.HMACSecretFromCluster(ctx, client.KubernetesClient, util.GetFissionNamespace())
	if err != nil {
		return nil, err
	}
	ssClient := storageSvcClient.MakeClient(storagesvcURL.String(), hmacSecret)
	return archiveResponse(ssClient.GetFile(ctx, u.Query().Get("id")))
}

func WriteArchiveToFile(fileName string, reader io.Reader) error {
	return WritePackageArchive(context.Background(), fileName, reader, fv1.Checksum{})
}

// WritePackageArchive replaces a regular file only after the transfer,
// checksum verification and close succeed. Keep source code private from
// the first write and stage it on the destination filesystem.
func WritePackageArchive(ctx context.Context, fileName string, reader io.Reader, checksum fv1.Checksum) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Lstat(fileName)
	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("package output %q is not a regular file", fileName)
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(fileName), ".fission-package-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	copyErr := CopyArchive(file, reader, checksum)
	if err := errors.Join(copyErr, file.Close(), ctx.Err()); err != nil {
		return err
	}
	return os.Rename(file.Name(), fileName)
}

// CopyArchive verifies the declared SHA-256 digest while streaming.
// A streaming caller can only learn of a mismatch after the last byte.
func CopyArchive(dst io.Writer, reader io.Reader, checksum fv1.Checksum) error {
	if checksum.Sum == "" {
		_, err := io.Copy(dst, reader)
		return err
	}
	if checksum.Type != fv1.ChecksumTypeSHA256 {
		return fmt.Errorf("unsupported archive checksum type %q", checksum.Type)
	}
	actual, err := utils.GetChecksum(io.TeeReader(reader, dst))
	if err != nil {
		return err
	}
	if !strings.EqualFold(actual.Sum, checksum.Sum) {
		return errors.New("archive checksum mismatch")
	}
	return nil
}

// PrintPackageSummary prints package information, conditions and build logs.
func PrintPackageSummary(writer io.Writer, pkg *fv1.Package) {
	// replace escaped line breaker character
	buildlog := strings.ReplaceAll(pkg.Status.BuildLog, `\n`, "\n")
	w := util.NewTabWriter(writer)
	fmt.Fprintf(w, "%v\t%v\n", "Name:", pkg.Name)
	fmt.Fprintf(w, "%v\t%v\n", "Environment:", pkg.Spec.Environment.Name)
	fmt.Fprintf(w, "%v\t%v\n", "Status:", pkg.Status.BuildStatus)
	fmt.Fprintf(w, "%v\t%v\n", "Deployment:", DescribeDeploymentArchive(&pkg.Spec.Deployment))
	w.Flush()
	util.PrintConditionsTo(writer, pkg.Status.Conditions)
	fmt.Fprintf(writer, "%v\n%v", "Build Logs:", buildlog)
}

// DescribeDeploymentArchive renders a one-line, user-facing description of
// how a package's code is stored and therefore delivered to function pods.
func DescribeDeploymentArchive(a *fv1.Archive) string {
	switch {
	case a.OCI != nil:
		ref := a.OCI.Image
		if a.OCI.Digest != "" {
			short := strings.TrimPrefix(a.OCI.Digest, "sha256:")
			if len(short) > 12 {
				short = short[:12]
			}
			ref += " (digest " + short + ")"
		}
		return "OCI image " + ref + " — mounted directly on clusters with image volumes, pulled by the fetcher otherwise"
	case len(a.Literal) > 0:
		return fmt.Sprintf("embedded in the package (%d bytes)", len(a.Literal))
	case a.URL != "":
		return "archive in storage (" + a.URL + ")"
	default:
		return "none"
	}
}

// validArchiveURL checks if the given URL is a valid archive URL
func validArchiveURL(urlStr string) (bool, error) {
	// Parse the URL string into a URL object
	parsedURL, err := url.Parse(urlStr)
	if err != nil {
		return false, fmt.Errorf("failed to parse URL: %w", err)
	}

	// Similar external paths such as /v1/archive.zip are ordinary downloads.
	if parsedURL.Path != "/v1/archive" {
		return false, nil
	}

	// Get query parameters
	queryParams := parsedURL.Query()

	// Check if 'id' parameter exists
	if queryParams.Get("id") == "" {
		return false, nil
	}

	// URL matches all criteria
	return true, nil
}
