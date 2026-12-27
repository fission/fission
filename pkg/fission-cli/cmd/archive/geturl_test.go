// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package archive

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/fission/fission/pkg/fission-cli/cmd"
)

func TestArchiveURL(t *testing.T) {
	t.Setenv("FISSION_NAMESPACE", "control")
	const id = "objects/_tenant_/team-a/a+b"
	svc := func(ns string) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{
			Name: "storage", Namespace: ns, Labels: map[string]string{"application": "fission-storage"},
		}}
	}
	client := cmd.Client{KubernetesClient: fake.NewClientset(svc("other"), svc("control"))}
	for _, tc := range []struct {
		name, backend string
		explicit      bool
		status        int
		wantErr       string
	}{
		{"local", "local", false, 200, ""},
		{"private S3", "s3", false, 200, ""},
		{"explicit endpoint", "s3", true, 200, ""},
		{"missing", "s3", false, 404, "404"},
		{"unknown", "unknown", true, 200, "unknown storage type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodHead, r.Method)
				assert.Equal(t, "/v1/archive", r.URL.Path)
				assert.Equal(t, id, r.URL.Query().Get("id"))
				w.Header().Set("X-FISSION-STORAGETYPE", tc.backend)
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(server.Close)
			endpoint, err := url.Parse(server.URL)
			require.NoError(t, err)
			base := "http://storage.control"
			t.Setenv("FISSION_STORAGESVC_URL", "")
			if tc.explicit {
				t.Setenv("FISSION_STORAGESVC_URL", server.URL)
				base = server.URL
			}
			got, err := archiveURL(t.Context(), client, id, endpoint)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, base+"/v1/archive?id="+url.QueryEscape(id), got)
		})
	}
}
