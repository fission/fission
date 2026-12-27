// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/cmd/spec/types"
	"github.com/fission/fission/pkg/utils"
)

func TestSpecArchiveReuse(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodHead {
			t.Errorf("unexpected method %s", r.Method)
		}
		switch r.URL.Query().Get("id") {
		case "abc":
			w.Header().Set("X-FISSION-STORAGETYPE", "local")
		case "folder/abc":
			w.Header().Set("X-FISSION-STORAGETYPE", "s3")
			w.Header().Set("X-FISSION-BUCKET", "packages")
		case "missing":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Error("unexpected archive lookup")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	t.Setenv("FISSION_STORAGESVC_URL", server.URL)
	t.Setenv("FISSION_NAMESPACE", "fission")
	client := cmd.Client{KubernetesClient: fake.NewClientset(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "storagesvc", Namespace: "fission", Labels: map[string]string{"application": "fission-storage"}}})}
	root := t.TempDir()
	path := filepath.Join(root, "source")
	require.NoError(t, os.WriteFile(path, make([]byte, fv1.ArchiveLiteralSizeLimit), 0600))
	checksum, err := utils.GetFileChecksum(path)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, url string
		reuse     bool
	}{
		{"legacy", "http://storagesvc.fission/v1/archive?id=abc", true},
		{"other namespace", "http://storagesvc.fission/v1/archive?id=_tenant_%2Fother%2Fabc", false},
		{"missing", "http://storagesvc.fission/v1/archive?id=missing", false},
		{"wrong service", "http://another.invalid/v1/archive?id=abc", false},
		{"s3 through service", "http://storagesvc.fission/v1/archive?id=folder%2Fabc", true},
		{"legacy s3", "https://packages.s3.amazonaws.com/folder/abc", false},
		{"other bucket", "https://other.s3.amazonaws.com/folder/abc", false},
		{"scoped s3", "https://packages.s3.amazonaws.com/_tenant_/other/abc", false},
		{"external", "https://example.invalid/releases/latest.zip", false},
	} {
		t.Run(tc.name, func(t *testing.T) {

			fr := &FissionResources{
				ArchiveUploadSpecs: []types.ArchiveUploadSpec{{Name: "data", RootDir: root, IncludeGlobs: []string{"source"}}},
				Packages:           []fv1.Package{{ObjectMeta: metav1.ObjectMeta{Namespace: "target"}, Spec: fv1.PackageSpec{Source: fv1.Archive{URL: ARCHIVE_URL_PREFIX + "data"}}}},
			}
			live := []fv1.Package{{ObjectMeta: metav1.ObjectMeta{Namespace: "other"}, Spec: fv1.PackageSpec{Source: fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: tc.url, Checksum: *checksum}}}}
			require.NoError(t, applyArchives(fakeInput{ctx: t.Context()}, client, "specs", fr, live, true))
			want := path
			if tc.reuse {
				want = tc.url
			}
			require.Equal(t, want, fr.Packages[0].Spec.Source.URL)
		})
	}
	candidate := fv1.Archive{Type: fv1.ArchiveTypeUrl, URL: "http://storagesvc.fission/v1/archive?id=abc", Checksum: *checksum}
	live := []fv1.Package{{Spec: fv1.PackageSpec{Deployment: candidate}}}
	lookup := newArchiveLookup(t.Context(), client, live)
	other := *checksum
	other.Sum = "different"
	require.Empty(t, lookup(other))
	require.Equal(t, candidate.URL, lookup(*checksum))
	require.Equal(t, candidate.URL, lookup(*checksum))
	live[0].Spec.Deployment.SecretRef = &corev1.LocalObjectReference{Name: "private"}
	require.Empty(t, newArchiveLookup(t.Context(), client, live)(*checksum))
	require.Equal(t, int32(5), requests.Load())
}
