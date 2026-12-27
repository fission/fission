// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils"
)

func TestUploadArchiveDigest(t *testing.T) {
	file := filepath.Join(t.TempDir(), "archive")
	original := bytes.Repeat([]byte("a"), int(fv1.ArchiveLiteralSizeLimit))
	require.NoError(t, os.WriteFile(file, original, 0600))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("X-FISSION-STORAGETYPE", "s3")
			w.Header().Set("X-FISSION-BUCKET", "archives")
			return
		}
		part, _, err := r.FormFile("uploadfile")
		if !assert.NoError(t, err) {
			w.WriteHeader(400)
			return
		}
		defer part.Close()
		got, err := io.ReadAll(part)
		assert.NoError(t, err)
		assert.True(t, bytes.Equal(original, got))
		assert.NoError(t, os.WriteFile(file, []byte("changed"), 0600))
		fmt.Fprint(w, `{"id":"saved"}`)
	}))
	defer server.Close()
	t.Setenv("FISSION_STORAGESVC_URL", server.URL)
	t.Setenv("FISSION_NAMESPACE", "fission")
	ar, err := UploadArchiveFile(t.Context(), archiveClient("fission"), file, "default")
	require.NoError(t, err)
	want, err := utils.GetChecksum(bytes.NewReader(original))
	require.NoError(t, err)
	assert.Equal(t, *want, ar.Checksum)
	assert.Equal(t, "http://storagesvc.fission/v1/archive?id=saved", ar.URL)
}
