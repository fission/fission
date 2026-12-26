// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	hmacauth "github.com/fission/fission/pkg/auth/hmac"
)

func TestUploadSpool(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	key := make([]byte, 32)
	rand.Read(key)
	const size = uploadMemoryLimit + 1
	content := strings.Repeat("x", size)
	verify := hmacauth.ServiceVerifier(key, nil, hmacauth.ServiceStoragesvc, hmacauth.VerifierOpts{SkewSec: 60, SpoolThresholdBytes: uploadMemoryLimit})
	server := httptest.NewServer(verify(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Greater(t, r.ContentLength, int64(size))
		assert.Equal(t, strconv.Itoa(size), r.Header.Get("X-File-Size"))
		reader, err := r.MultipartReader()
		if !assert.NoError(t, err) {
			return
		}
		part, err := reader.NextPart()
		if !assert.NoError(t, err) {
			return
		}
		assert.Equal(t, "uploadfile", part.FormName())
		h := sha256.New()
		n, err := io.Copy(h, part)
		assert.NoError(t, err)
		assert.Equal(t, int64(size), n)
		assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(content))), fmt.Sprintf("%x", h.Sum(nil)))
		fmt.Fprint(w, `{"id":"archive"}`)
	})))
	t.Cleanup(server.Close)
	for _, tc := range []struct {
		name   string
		size   int64
		reject bool
	}{
		{"signed", size, false}, {"rejected", size, true}, {"short", size + 1, false}, {"grew", size - 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signingKey := key
			if tc.reject {
				signingKey = []byte("different")
			}
			id, sum, err := UploadWithChecksum(t.Context(), MakeClient(server.URL, signingKey), "archive", strings.NewReader(content), tc.size)
			switch {
			case tc.reject:
				require.ErrorContains(t, err, "401")
			case tc.size != size:
				require.ErrorContains(t, err, "archive size changed")
			default:
				require.NoError(t, err)
				assert.Equal(t, "archive", id)
				assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(content))), sum.Sum)
			}
			files, err := os.ReadDir(dir)
			require.NoError(t, err)
			assert.Empty(t, files)
		})
	}
}
