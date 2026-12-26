// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"golang.org/x/net/context/ctxhttp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	hmacauth "github.com/fission/fission/pkg/auth/hmac"
	"github.com/fission/fission/pkg/storagesvc"
	"github.com/fission/fission/pkg/storagesvc/internal/transfer"
	"github.com/fission/fission/pkg/utils/httpx"
)

// storagesvcIdleConnsPerHost sizes the shared transport's idle pool for the
// single storagesvc upstream; the stdlib default of 2 idle conns per host
// churns connections when archive fetches and uploads overlap.
const storagesvcIdleConnsPerHost = 16

// storagesvcBaseTransport is shared by every storagesvc client in the process
// so repeated MakeClient* calls reuse one idle pool instead of growing a fresh
// one each time. The per-client otel/signer wrappers layer on top.
var storagesvcBaseTransport = httpx.PooledTransport(storagesvcIdleConnsPerHost)

// internalAuthSecretKey is the data key inside that Secret.
const internalAuthSecretKey = "secret"

// defaultFissionNamespace is the install namespace assumed when the caller
// supplies none — the same fallback the workflow-history CLI path uses.
const defaultFissionNamespace = "fission"

type (
	ClientInterface interface {
		Upload(ctx context.Context, filePath string, metadata *map[string]string) (string, error)
		UploadReader(ctx context.Context, fileName string, r io.Reader, fileSize int64, metadata *map[string]string) (string, error)
		GetUrl(id string) string
		Info(ctx context.Context, id string) (*http.Response, error)
		List(ctx context.Context) ([]string, error)
		Download(ctx context.Context, id string, filePath string) error
		GetFile(ctx context.Context, id string) (*http.Response, error)
		Delete(ctx context.Context, id string) error
	}
	client struct {
		url        string
		httpClient *http.Client
	}
)

// MakeClient creates a storage service client.
//
// masterSecret enables HMAC-SHA256 request signing per the design at
// docs/internal-auth/00-design.md. The master is the chart-installed
// fission-internal-auth/secret value; this client derives the
// per-service signing key for ServiceStoragesvc internally so a
// future leak of one channel's runtime memory cannot forge requests
// on a different channel. Storagesvc only enforces signatures when
// its own copy of the master is set on the server, so passing nil
// (or empty) here is backwards compatible with installs that have
// internalAuth disabled.
//
// Controller pods (storagesvc, buildermgr, the in-pod fetcher binary)
// should pass HMACSecretFromEnv(); CLI commands should pass
// HMACSecretFromCluster() so they read the same Secret the cluster
// uses.
func MakeClient(url string, masterSecret []byte) ClientInterface {
	rt := otelhttp.NewTransport(storagesvcBaseTransport)
	if len(masterSecret) > 0 {
		rt = hmacauth.ServiceSigner(masterSecret, hmacauth.ServiceStoragesvc, rt, time.Now)
	}
	return MakeClientWithTransport(url, rt)
}

// MakeClientWithTransport is MakeClient with a caller-supplied signing transport.
// Namespace-scoped callers (the per-namespace fetcher) build a transport that
// signs with a derived key and sets the namespace header rather than deriving
// from the master, and pass it here.
func MakeClientWithTransport(url string, rt http.RoundTripper) ClientInterface {
	return &client{
		url:        strings.TrimSuffix(url, "/") + "/v1",
		httpClient: &http.Client{Transport: rt},
	}
}

// namespaceHeaderRoundTripper sets the X-Fission-Auth-Namespace header (the
// tenant the request is scoped to) before delegating to the signing transport.
// The header is not part of the HMAC canonical, so setting it here does not
// affect the signature; it tells storagesvc which namespace's key to verify with.
type namespaceHeaderRoundTripper struct {
	namespace string
	next      http.RoundTripper
}

func (n *namespaceHeaderRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(hmacauth.HeaderNamespace, n.namespace)
	return n.next.RoundTrip(r)
}

// MakeClientNS is MakeClient for a namespace-scoped caller: it signs with the
// per-namespace derived ServiceStoragesvc key (so an archive it uploads is scoped
// to `namespace`, and storagesvc reports `namespace` as the authenticated
// principal) and sets the namespace header. masterSecret is the chart-installed
// master, from which the namespace key is derived in-process. With an empty
// masterSecret (internalAuth disabled) or an empty namespace it is exactly
// MakeClient — unsigned or master-derived/unscoped — so it is always a safe drop-in.
func MakeClientNS(url string, masterSecret []byte, namespace string) ClientInterface {
	if len(masterSecret) == 0 || namespace == "" {
		return MakeClient(url, masterSecret)
	}
	rt := hmacauth.ServiceSignerNS(masterSecret, hmacauth.ServiceStoragesvc, namespace,
		otelhttp.NewTransport(storagesvcBaseTransport), time.Now)
	return MakeClientWithTransport(url, &namespaceHeaderRoundTripper{namespace: namespace, next: rt})
}

// HMACSecretFromEnv returns the HMAC secret from
// FISSION_INTERNAL_AUTH_SECRET. Returns nil when unset, which leaves
// the storagesvc client unsigned — the correct backwards-compatible
// default for installs that have internalAuth disabled.
func HMACSecretFromEnv() []byte {
	if s := os.Getenv(fv1.InternalAuthSecretEnv); s != "" {
		return []byte(s)
	}
	return nil
}

// HMACSecretFromCluster reads the HMAC secret from the internal-auth
// Secret in the install namespace. Returns (nil, nil) when the Secret
// does not exist (internalAuth disabled in the chart) so callers can
// fall back to unsigned requests; returns a descriptive error when the
// Secret exists but has no usable `secret` key (mis-configured or
// hand-authored Secret) so callers don't silently fall back to unsigned
// and confuse 401 debugging downstream.
func HMACSecretFromCluster(ctx context.Context, kubeClient kubernetes.Interface, namespace string) ([]byte, error) {
	if kubeClient == nil {
		return nil, nil
	}
	// Default the install namespace, because the CLI callers pass
	// util.GetFissionNamespace() — os.Getenv("FISSION_NAMESPACE") with no
	// fallback — and a single-install user never exports it. An empty
	// namespace makes both the executor-Deployment discovery Get and the
	// Secret Get target unroutable paths that 404, silently demoting every
	// signed request to unsigned (a 401 with no named cause). The install
	// namespace defaults to "fission"; this mirrors the workflow-history
	// path's own fissionNamespace() helper. An operator who installed
	// elsewhere already has to export FISSION_NAMESPACE for the CLI to find
	// anything.
	if namespace == "" {
		namespace = defaultFissionNamespace
	}
	secretName := internalAuthSecretNameFromCluster(ctx, kubeClient, namespace)
	secret, err := kubeClient.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	value, ok := secret.Data[internalAuthSecretKey]
	if !ok || len(value) == 0 {
		return nil, fmt.Errorf("secret %s/%s exists but has no %q key with a non-empty value; either the chart's internalAuth materialisation has been overridden or the Secret was hand-authored",
			namespace, secretName, internalAuthSecretKey)
	}
	return value, nil
}

// internalAuthSecretNameFromCluster resolves which Secret holds the
// internal-auth master, for callers OUTSIDE the cluster — every
// HMACSecretFromCluster caller is the CLI on a laptop, where the
// FISSION_INTERNAL_AUTH_SECRET_NAME variable the chart sets on pods does not
// exist. With internalAuth.existingSecret pointing the install at a
// non-default name, resolving only env-or-default made `fission package
// create` / `archive upload` look up the wrong Secret, get NotFound, and
// silently send unsigned requests that 401.
//
// The cluster itself knows the name: the chart stamps it as a literal env on
// every control-plane Deployment (internalAuth.envs). Read it off the
// executor Deployment — present in every install profile. Precedence:
//
//  1. an explicitly exported FISSION_INTERNAL_AUTH_SECRET_NAME (user intent,
//     and the pre-existing escape hatch) wins;
//  2. the name the running cluster was installed with;
//  3. the chart default, for auth-disabled installs and pre-name-env charts
//     (where the follow-up Secret Get correctly finds nothing or the
//     default).
//
// Discovery is deliberately best-effort: ANY error reading the Deployment —
// absent (old chart), Forbidden (a least-privilege kubeconfig with secrets:get
// but not deployments:get), or transport — falls through to the default name,
// because the old code needed only secrets:get and making a Deployment read
// mandatory would newly break those least-privilege users on the common
// default-name install. The one configuration this cannot serve — a
// non-default existingSecret name AND no Deployment read — must set
// FISSION_INTERNAL_AUTH_SECRET_NAME explicitly (precedence 1).
func internalAuthSecretNameFromCluster(ctx context.Context, kubeClient kubernetes.Interface, namespace string) string {
	if name := os.Getenv(fv1.InternalAuthSecretNameEnv); name != "" {
		return name
	}
	depl, err := kubeClient.AppsV1().Deployments(namespace).Get(ctx, "executor", metav1.GetOptions{})
	if err == nil {
		for _, c := range depl.Spec.Template.Spec.Containers {
			for _, e := range c.Env {
				if e.Name == fv1.InternalAuthSecretNameEnv && e.Value != "" {
					return e.Value
				}
			}
		}
	}
	return fv1.DefaultInternalAuthSecret
}

// Upload sends the local file pointed to by filePath to the storage
// service, along with the metadata.  It returns a file ID that can be
// used to retrieve the file.
func (c *client) Upload(ctx context.Context, filePath string, metadata *map[string]string) (string, error) {
	// Open first, then stat the file descriptor — this avoids a TOCTOU
	// between a path-based Stat and a subsequent path-based Open if the
	// caller's filesystem is shared with another process.
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	return c.UploadReader(ctx, filePath, f, fi.Size(), metadata)
}

// UploadWithChecksum hashes the exact bytes consumed by UploadReader.
// Reopening a path after the response could hash a replacement file.
func UploadWithChecksum(ctx context.Context, c ClientInterface, name string, r io.Reader, size int64) (string, fv1.Checksum, error) {
	h := sha256.New()
	id, err := c.UploadReader(ctx, name, io.TeeReader(r, h), size, nil)
	if err != nil {
		return "", fv1.Checksum{}, err
	}
	return id, fv1.Checksum{Type: fv1.ChecksumTypeSHA256, Sum: hex.EncodeToString(h.Sum(nil))}, nil
}

// Keep small multipart uploads in memory. Larger uploads need one private
// snapshot so signing and retries can replay non-seekable checksum readers.
const uploadMemoryLimit = 4 << 20

// UploadReader sends the contents of r (of length fileSize, named fileName in
// the multipart form) to the storage service and returns the file ID. It is the
// reader-based form of Upload: a caller that has already opened the file — for
// example through an os.Root on the server-side fetch path — passes the open
// file directly so no second, path-based open is needed.
func (c *client) UploadReader(ctx context.Context, fileName string, r io.Reader, fileSize int64, metadata *map[string]string) (string, error) {
	if fileSize < 0 || fileSize == math.MaxInt64 {
		return "", fmt.Errorf("invalid archive size %d", fileSize)
	}
	var buf bytes.Buffer
	var dst io.Writer = &buf
	var spool *os.File
	if fileSize > uploadMemoryLimit {
		f, err := os.CreateTemp("", "fission-upload-*")
		if err != nil {
			return "", fmt.Errorf("create upload spool: %w", err)
		}
		defer os.Remove(f.Name())
		defer f.Close()
		spool, dst = f, f
	}
	// Stop at the first extra byte if the source grows during the upload.
	r = io.LimitReader(r, fileSize+1)
	bodyWriter := multipart.NewWriter(dst)
	fileWriter, err := bodyWriter.CreateFormFile("uploadfile", fileName)
	if err != nil {
		return "", err
	}

	n, err := transfer.Copy(ctx, fileWriter, r)
	if err != nil {
		return "", err
	}

	if n != fileSize {
		return "", fmt.Errorf("archive size changed: read %d bytes, expected %d", n, fileSize)
	}

	contentType := bodyWriter.FormDataContentType()
	if err := bodyWriter.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"/archive", &buf)
	if err != nil {
		return "", err
	}
	if spool != nil {
		length, err := spool.Seek(0, io.SeekCurrent)
		if err != nil {
			return "", err
		}
		// Section readers have independent offsets even if the transport is
		// still closing the preceding request while a redirect is prepared.
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(io.NewSectionReader(spool, 0, length)), nil
		}
		req.ContentLength = length
		req.Body, _ = req.GetBody()
	}
	req.Header["X-File-Size"] = []string{fmt.Sprintf("%v", fileSize)}
	req.Header["Content-Type"] = []string{contentType}

	resp, err := ctxhttp.Do(ctx, c.httpClient, req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("Upload error %v", resp.Status)
		return "", errors.New(msg)
	}

	var ur storagesvc.UploadResponse
	// Decode of JSON produced by our own marshaler (storagesvc.uploadHandler);
	// plain v2 Unmarshal is safe (no RawMessage).
	err = json.Unmarshal(body, &ur)
	if err != nil {
		return "", err
	}

	if ur.ID == "" {
		return "", errors.New("storage response missing archive ID")
	}
	return ur.ID, nil
}

// GetUrl returns an HTTP URL that can be used to download the file pointed to by ID
func (c *client) GetUrl(id string) string {
	return fmt.Sprintf("%v/archive?id=%v", c.url, url.QueryEscape(id))
}

// S3ArchiveURL returns a direct bucket URL with the object key encoded as
// a path. Encode literal plus signs because S3 can interpret them as spaces.
func S3ArchiveURL(bucket, key string) string {
	u := url.URL{Scheme: "https", Host: bucket + ".s3.amazonaws.com", Path: "/" + key}
	u.RawPath = strings.ReplaceAll(u.EscapedPath(), "+", "%2B")
	return u.String()
}

func (c *client) List(ctx context.Context) ([]string, error) {
	req, err := http.NewRequest(http.MethodGet, c.url+"/archive", nil)
	if err != nil {
		return []string{}, err
	}
	resp, err := ctxhttp.Do(ctx, c.httpClient, req)
	if err != nil {
		return []string{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return []string{}, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("List error %v", resp.Status)
		return []string{}, errors.New(msg)
	}

	var ids []string
	// Decode of JSON produced by our own marshaler (storagesvc.listItems);
	// plain v2 Unmarshal is safe (no RawMessage) — a JSON null decodes to the
	// Go zero value (nil slice), matching v1's nil/empty distinction on the
	// unmarshal side without any option needed.
	err = json.Unmarshal(body, &ids)
	if err != nil {
		return []string{}, err
	}
	return ids, nil
}

// Download fetches the file identified by ID to the local file path.
// filePath must not exist.
func (c *client) Download(ctx context.Context, id string, filePath string) error {
	// Avoid fetching an existing file. Link below enforces this even if
	// another writer creates the destination during the download.
	if _, err := os.Lstat(filePath); err == nil {
		return fmt.Errorf("file already exists: %v", filePath)
	} else if !os.IsNotExist(err) {
		return err
	}
	resp, err := c.GetFile(ctx, id)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP error %v", resp.StatusCode)
	}

	f, err := os.CreateTemp(filepath.Dir(filePath), ".fission-download-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, copyErr := io.Copy(f, resp.Body)
	if err := errors.Join(copyErr, f.Close(), ctx.Err()); err != nil {
		return err
	}
	// A same-directory hard link publishes the complete file atomically
	// and fails if the destination already exists.
	return os.Link(f.Name(), filePath)
}

// Info issues a HEAD request for the archive identified by id. The
// response carries the X-FISSION-STORAGETYPE / X-FISSION-BUCKET headers
// the CLI uses to decide whether to render a local URL or an S3 URL.
// The caller is responsible for closing the response body.
func (c *client) Info(ctx context.Context, id string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodHead, c.GetUrl(id), nil)
	if err != nil {
		return nil, err
	}
	return ctxhttp.Do(ctx, c.httpClient, req)
}

// GetFile returns the HTTP response. The caller must close its body.
func (c *client) GetFile(ctx context.Context, id string) (resp *http.Response, err error) {
	// url for id
	url := c.GetUrl(id)

	// make request
	resp, err = ctxhttp.Get(ctx, c.httpClient, url)
	if err != nil {
		return resp, err
	}

	return resp, err
}

func (c *client) Delete(ctx context.Context, id string) error {
	url := c.GetUrl(id)

	req, err := http.NewRequest(http.MethodDelete, url, nil)
	if err != nil {
		return err
	}

	resp, err := ctxhttp.Do(ctx, c.httpClient, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP error %v", resp.StatusCode)
	}

	return nil
}
