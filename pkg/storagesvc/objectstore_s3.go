// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package storagesvc

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// s3ObjectStore is a github.com/minio/minio-go/v7-backed objectStore.
//
// Object ids are the object key (path.Join(subDir, uuid)); the format is stable
// across releases so archives created before an in-place upgrade keep resolving.
type s3ObjectStore struct {
	client *minio.Client
	bucket string
}

// parseS3Endpoint splits a configured endpoint into the bare host[:port] minio
// expects and whether to use TLS. minio.New rejects endpoints carrying a scheme
// or path, so an "https://host:port" value (which Helm users have always been
// able to set) has to be normalized here. A scheme-less endpoint keeps the
// historical plain-HTTP behaviour.
func parseS3Endpoint(endpoint string) (host string, secure bool, err error) {
	if !strings.Contains(endpoint, "://") {
		return endpoint, false, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", false, err
	}
	return u.Host, u.Scheme == "https", nil
}

// newS3ObjectStore connects to the S3-compatible endpoint and ensures the
// bucket exists.
func newS3ObjectStore(endpoint, accessKeyID, secretAccessKey, region, bucket string) (*s3ObjectStore, error) {
	host, secure, err := parseS3Endpoint(endpoint)
	if err != nil {
		return nil, err
	}

	client, err := minio.New(host, &minio.Options{
		Creds: credentials.NewStaticV4(accessKeyID, secretAccessKey, ""),
		// TLS is used when the endpoint is given as an https:// URL; a
		// scheme-less endpoint keeps connecting over plain HTTP as before.
		Secure: secure,
		Region: region,
	})
	if err != nil {
		return nil, err
	}

	store := &s3ObjectStore{client: client, bucket: bucket}
	if err := store.ensureBucket(context.Background(), region); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *s3ObjectStore) ensureBucket(ctx context.Context, region string) error {
	exists, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	err = s.client.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{Region: region})
	if err != nil {
		// A bucket we already own (e.g. created concurrently by another
		// storagesvc replica between our BucketExists check and here) is not
		// an error. "BucketAlreadyExists" is deliberately NOT treated as
		// success: in AWS S3 semantics it means the globally-unique name is
		// owned by a different account, which is a real misconfiguration.
		if minio.ToErrorResponse(err).Code == "BucketAlreadyOwnedByYou" {
			return nil
		}
		return err
	}
	return nil
}

func (s *s3ObjectStore) put(ctx context.Context, name string, r io.Reader, size int64) (string, error) {
	_, err := s.client.PutObject(ctx, s.bucket, name, r, size, minio.PutObjectOptions{})
	if err != nil {
		return "", err
	}
	// id is the object key.
	return name, nil
}

func (s *s3ObjectStore) open(ctx context.Context, id string) (io.ReadCloser, error) {
	// minio's *Object is lazy: errors (including not-found) surface on the
	// first read or Stat. Stat here so callers get ErrNotFound up front,
	// matching the previous Item()-then-Open() flow.
	if _, err := s.size(ctx, id); err != nil {
		return nil, err
	}
	obj, err := s.client.GetObject(ctx, s.bucket, id, minio.GetObjectOptions{})
	if err != nil {
		return nil, mapS3NotFound(err)
	}
	return obj, nil
}

func (s *s3ObjectStore) size(ctx context.Context, id string) (int64, error) {
	info, err := s.client.StatObject(ctx, s.bucket, id, minio.StatObjectOptions{})
	if err != nil {
		return 0, mapS3NotFound(err)
	}
	return info.Size, nil
}

func (s *s3ObjectStore) remove(ctx context.Context, id string) error {
	return s.client.RemoveObject(ctx, s.bucket, id, minio.RemoveObjectOptions{})
}

// getUploadFileName writes a lowercase UUIDv4, optionally scoped to a tenant.
// S3 prefixes alone also select directory markers and unrelated objects.
var archiveUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func isS3Archive(prefix, key string) bool {
	relative, ok := strings.CutPrefix(key, prefix)
	if !ok {
		return false
	}
	if scoped, ok := strings.CutPrefix(relative, archiveTenantMarker+"/"); ok {
		ns, id, found := strings.Cut(scoped, "/")
		return found && validNamespaceLabel(ns) && archiveUUID.MatchString(id)
	}
	return archiveUUID.MatchString(relative)
}

func (s *s3ObjectStore) list(ctx context.Context, prefix string) ([]objectInfo, error) {
	// Match path.Join on upload, including empty, dot and root directories.
	// The trailing slash keeps a scan of "prod" out of "prod-backup".
	prefix, _ = path.Split(path.Join(prefix, "id"))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	infos := make([]objectInfo, 0)
	for obj := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{
		Prefix:    prefix,
		Recursive: true,
	}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		if isS3Archive(prefix, obj.Key) {
			infos = append(infos, objectInfo{id: obj.Key, lastMod: obj.LastModified})
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return infos, nil
}

func (s *s3ObjectStore) exists(ctx context.Context, id string) (bool, error) {
	_, err := s.client.StatObject(ctx, s.bucket, id, minio.StatObjectOptions{})
	if err != nil {
		if isS3NotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// isS3NotFound reports whether err is a minio "object not found" error.
func isS3NotFound(err error) bool {
	resp := minio.ToErrorResponse(err)
	return resp.Code == "NoSuchKey" || resp.StatusCode == http.StatusNotFound
}

// mapS3NotFound translates a minio not-found error into ErrNotFound, leaving
// other errors untouched.
func mapS3NotFound(err error) error {
	if isS3NotFound(err) {
		return ErrNotFound
	}
	return err
}
