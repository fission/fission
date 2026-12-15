// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package storagesvc

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/crd"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

type pruneClients struct {
	crd.ClientGeneratorInterface
	client versioned.Interface
}

func (p pruneClients) GetFissionClient() (versioned.Interface, error) { return p.client, nil }

type pruneStore struct {
	objectStore
	listing   chan struct{}
	resume    chan struct{}
	removed   []string
	candidate string
}

func (s *pruneStore) list(context.Context, string) ([]objectInfo, error) {
	close(s.listing)
	<-s.resume
	old := time.Now().Add(-2 * time.Minute)
	id := s.candidate
	if id == "" {
		id = "candidate"
	}
	return []objectInfo{{id: id, lastMod: old}, {id: "recent", lastMod: time.Now()}}, nil
}

func (s *pruneStore) remove(_ context.Context, id string) error {
	s.removed = append(s.removed, id)
	return nil
}

func TestArchivePrunerInFlight(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"cancel", "referenced during scan", "orphan", "invalid interval"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				backend := &pruneStore{listing: make(chan struct{}), resume: make(chan struct{})}
				sc := &StorageClient{backend: backend, config: &storageConfig{storage: localStorage{}}, logger: logr.Discard()}
				fc := fake.NewSimpleClientset()
				pruner, err := MakeArchivePruner(logr.Discard(), pruneClients{client: fc}, sc, 1)
				require.NoError(t, err)
				if scenario == "invalid interval" {
					pruner.pruneInterval = 0
				}
				started := time.Now()
				var mgr errgroup.Group
				mgr.Go(func() error { pruner.Start(ctx, &mgr); return nil })
				<-backend.listing
				switch scenario {
				case "invalid interval":
					assert.Equal(t, time.Hour, time.Since(started))
					cancel()
				case "cancel":
					cancel()
					synctest.Wait()
				case "referenced during scan":
					p := &fv1.Package{Name: "pkg", Namespace: "default"}
					p.Spec.Deployment.URL = "http://storagesvc/v1/archive?id=candidate"
					_, err := fc.CoreV1().Packages("default").Create(ctx, p, metav1.CreateOptions{})
					require.NoError(t, err)
				}
				close(backend.resume)
				synctest.Wait()
				cancel()
				require.NoError(t, mgr.Wait())
				if scenario == "orphan" {
					assert.Equal(t, []string{"candidate"}, backend.removed)
				} else {
					assert.Empty(t, backend.removed)
				}
			})
		})
	}
}

func TestArchivePrunerNamespaceCoverage(t *testing.T) {
	for _, tc := range []struct {
		name, mode, id string
		denied, orphan bool
	}{
		{"dynamic source", "dynamic", "_tenant_/late-tenant/file", false, false},
		{"cluster legacy", "cluster", "candidate", false, false},
		{"unknown static owner", "static", "_tenant_/late-tenant/file", false, false},
		{"denied cluster list", "dynamic", "candidate", true, false},
		{"dynamic orphan", "dynamic", "_tenant_/late-tenant/file", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FISSION_TENANCY_MODE", tc.mode)
			pkg := &fv1.Package{Name: "pkg", Namespace: "late-tenant"}
			pkg.Spec.Source.URL = "http://storagesvc/v1/archive?id=" + tc.id
			fc := fake.NewSimpleClientset(pkg)
			if tc.orphan {
				fc = fake.NewSimpleClientset()
			}
			if tc.denied {
				fc.PrependReactor("list", "packages", func(a ktesting.Action) (bool, runtime.Object, error) {
					if a.GetNamespace() == metav1.NamespaceAll {
						return true, nil, errors.New("denied")
					}
					return false, nil, nil
				})
			}
			backend := &pruneStore{listing: make(chan struct{}), resume: make(chan struct{}), candidate: tc.id}
			close(backend.resume)
			sc := &StorageClient{backend: backend, config: &storageConfig{storage: localStorage{}}, logger: logr.Discard()}
			pruner, err := MakeArchivePruner(logr.Discard(), pruneClients{client: fc}, sc, 1)
			require.NoError(t, err)
			pruner.getOrphanArchives(t.Context())
			if tc.orphan {
				assert.Equal(t, []string{tc.id}, backend.removed)
			} else {
				assert.Empty(t, backend.removed)
			}
			require.NotEmpty(t, fc.Actions())
			for _, a := range fc.Actions() {
				assert.Equal(t, tc.mode != "static", a.GetNamespace() == metav1.NamespaceAll)
			}
		})
	}
}

func TestArchivePrunerInvalidURL(t *testing.T) {
	t.Parallel()
	pkg := &fv1.Package{Name: "bad-archive", Namespace: "default"}
	pkg.Spec.Source.URL = "https://example.invalid/%zz?signature=private-marker"
	backend := &pruneStore{listing: make(chan struct{}), resume: make(chan struct{})}
	close(backend.resume)
	sc := &StorageClient{backend: backend, config: &storageConfig{storage: localStorage{}}, logger: logr.Discard()}
	var output string
	logger := funcr.NewJSON(func(line string) { output += line }, funcr.Options{})
	pruner, err := MakeArchivePruner(logger, pruneClients{client: fake.NewSimpleClientset(pkg)}, sc, 1)
	require.NoError(t, err)
	pruner.getOrphanArchives(t.Context())
	assert.Empty(t, backend.removed)
	assert.NotContains(t, output, "private-marker")
	assert.Contains(t, output, pkg.Name)
}

func TestArchivePrunerS3References(t *testing.T) {
	t.Parallel()
	const key = "team+one/_tenant_/default/75ae53fb-5785-4efd-b351-0ecbcdaef1cb"
	for _, tc := range []struct {
		name, raw string
		remove    bool
	}{
		{"cli source", "https://archives.s3.amazonaws.com/" + key, false},
		{"cli deployment", "https://archives.s3.amazonaws.com/team%2Bone/_tenant_/default/75ae53fb-5785-4efd-b351-0ecbcdaef1cb?versionId=old", false},
		{"regional", "https://archives.s3.us-east-1.amazonaws.com/" + key, false},
		{"path style", "https://s3.amazonaws.com/archives/" + key, false},
		{"virtual endpoint", "http://archives.minio.fission:9000/" + key, false},
		{"configured endpoint", "http://minio.fission:9000/archives/" + key, false},
		{"storage service", "http://storagesvc/v1/archive?id=" + url.QueryEscape(key), false},
		{"other bucket", "https://other.s3.amazonaws.com/" + key, true},
		{"other host", "https://example.org/archives/" + key, true},
		{"other object", "https://archives.s3.amazonaws.com/" + key + "2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pkg := &fv1.Package{Name: "pkg", Namespace: "default"}
			if tc.name == "cli deployment" {
				pkg.Spec.Deployment.URL = tc.raw
			} else {
				pkg.Spec.Source.URL = tc.raw
			}
			backend := &pruneStore{listing: make(chan struct{}), resume: make(chan struct{}), candidate: key}
			close(backend.resume)
			config := s3Storage{storageType: StorageTypeS3, bucketName: "archives", endpoint: "minio.fission:9000", subDir: "team+one"}
			sc := &StorageClient{backend: backend, config: &storageConfig{storage: config}, logger: logr.Discard()}
			pruner, err := MakeArchivePruner(logr.Discard(), pruneClients{client: fake.NewSimpleClientset(pkg)}, sc, 1)
			require.NoError(t, err)
			pruner.getOrphanArchives(t.Context())
			if tc.remove {
				assert.Equal(t, []string{key}, backend.removed)
			} else {
				assert.Empty(t, backend.removed)
			}
		})
	}
}
