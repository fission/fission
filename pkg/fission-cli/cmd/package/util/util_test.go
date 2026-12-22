// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cmd"
)

func TestUploadArchiveFileS3URL(t *testing.T) {
	const archiveID = "packages/fission-tenant/team-a/c4c15f47-bb49-47c5-b382-526a6539841d"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/archive" {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodPost:
			_, _ = io.WriteString(w, `{"id":"`+archiveID+`"}`)
		case http.MethodHead:
			assert.Equal(t, archiveID, r.URL.Query().Get("id"))
			w.Header().Set("X-FISSION-STORAGETYPE", "s3")
			w.Header().Set("X-FISSION-BUCKET", "minio-packages")
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("FISSION_STORAGESVC_URL", server.URL)

	client := cmd.Client{KubernetesClient: fake.NewClientset(&corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "storagesvc",
			Namespace: "fission",
			Labels:    map[string]string{"application": "fission-storage"},
		},
	})}
	file := filepath.Join(t.TempDir(), "source.zip")
	require.NoError(t, os.WriteFile(file, make([]byte, fv1.ArchiveLiteralSizeLimit), 0o600))

	archive, err := UploadArchiveFile(t.Context(), client, file, "team-a")
	require.NoError(t, err)
	assert.Equal(t, fv1.ArchiveTypeUrl, archive.Type)
	assert.Equal(t, "http://storagesvc.fission/v1/archive?id=packages%2Ffission-tenant%2Fteam-a%2Fc4c15f47-bb49-47c5-b382-526a6539841d", archive.URL)
}

func TestPrintPackageSummary(t *testing.T) {

	pkg := &fv1.Package{
		Name:      "foobar",
		Namespace: "dummy",
		Status: fv1.PackageStatus{
			BuildStatus: "failed",
			BuildLog:    "dummy-build-log",
		},
	}

	expected := `Name:        foobar\nEnvironment: \nStatus:      failed\nDeployment:  none\nBuild Logs:\ndummy-build-log`
	writer := &bytes.Buffer{}
	PrintPackageSummary(writer, pkg)

	gotWriter := strings.ReplaceAll(writer.String(), "\n", `\n`)
	if gotWriter != expected {
		t.Errorf("PrintPackageBuildLog() = %v, want %v", gotWriter, expected)
	}
}

func TestValidArchiveURL(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		expected bool
	}{
		{
			name:     "Valid Archive URL",
			url:      "http://storagesvc.fission/v1/archive?id=/fission/fission-functions/Fc4c15f47-bb49-47c5-b382-526a6539841d",
			expected: true,
		},
		{
			name:     "Invalid Archive URL",
			url:      "https://raw.githubusercontent.com/imaginery/training/refs/heads/fission/hello-go?token=ABCD",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validArchiveURL(tt.url)
			if err != nil {
				t.Errorf("got error %v", err)
			}

			if got != tt.expected {
				t.Errorf("expected %t got %t", got, tt.expected)
			}
		})
	}
}
