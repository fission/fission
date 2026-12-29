// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestPoolEnv(t *testing.T) {
	t.Parallel()
	meta := metav1.ObjectMeta{Namespace: "team", Name: "settings"}
	load := FunctionLoadRequest{EnvVersion: 2, FunctionMetadata: &meta, FilePath: "/code", FunctionName: "fn"}
	secret := &core.Secret{ObjectMeta: meta, Data: map[string][]byte{"token": []byte("private-marker")}}
	cm := &core.ConfigMap{ObjectMeta: meta, Data: map[string]string{"token": "overridden", "mode": "debug"}}
	k := fake.NewClientset(secret, cm)
	f := Fetcher{kubeClient: k, logger: logr.Discard()}
	sources := &PoolEnvSources{
		EnvFrom: []core.EnvFromSource{{ConfigMapRef: &core.ConfigMapEnvSource{Name: "settings"}}, {SecretRef: &core.SecretEnvSource{Name: "settings"}}, {Prefix: "P_", ConfigMapRef: &core.ConfigMapEnvSource{Name: "settings"}}},
		Env:     []core.EnvVar{{Name: "mode", Value: "literal"}, {Name: "renamed", ValueFrom: &core.EnvVarSource{SecretKeyRef: &core.SecretKeySelector{Name: "settings", Key: "token"}}}},
	}
	values, err := f.resolvePoolEnv(t.Context(), load, sources)
	require.NoError(t, err)
	require.Len(t, k.Actions(), 2)
	require.Equal(t, map[string]string{"mode": "literal", "token": "private-marker", "P_token": "overridden", "P_mode": "debug", "renamed": "private-marker"}, values)
	wire, err := json.Marshal(FunctionSpecializeRequest{FetchReq: FunctionFetchRequest{PoolEnv: sources}, LoadReq: load})
	require.NoError(t, err)
	require.NotContains(t, string(wire), "private-marker")
	for _, tc := range []struct {
		status int
		body   string
		ok     bool
	}{
		{200, PoolEnvAck, true}, {200, "", false}, {200, "{}", false}, {200, `{"envApplied":false}`, false}, {200, PoolEnvAck + "x", false}, {202, PoolEnvAck, false}, {204, PoolEnvAck, false}, {500, "private-marker", false}, {200, `{"envApplied":true,"envApplied":false}`, false},
	} {
		f.httpClient = &http.Client{Transport: archiveTransport(func(r *http.Request) (*http.Response, error) {
			require.Equal(t, "http://127.0.0.1:8888/v2/specialize-env", r.URL.String())
			data, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.NoError(t, r.Body.Close())
			var got runtimeEnvRequest
			require.NoError(t, json.Unmarshal(data, &got))
			require.Equal(t, runtimeEnvRequest{"/code", "fn", values}, got)
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		_, err = f.loadWithEnv(t.Context(), load, values)
		if tc.ok {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private-marker")
		}
	}
	sources.EnvFrom[1].Prefix = "FISSION_"
	_, err = f.resolvePoolEnv(t.Context(), load, sources)
	require.Error(t, err)
	sources.EnvFrom = nil
	ref := sources.Env[1].ValueFrom.SecretKeyRef
	ref.Key = "missing"
	_, err = f.resolvePoolEnv(t.Context(), load, sources)
	require.Error(t, err)
	ref.Optional = new(true)
	_, err = f.resolvePoolEnv(t.Context(), load, sources)
	require.NoError(t, err)
	ref.Name = "fission-internal-auth-keys"
	_, err = f.resolvePoolEnv(t.Context(), load, sources)
	require.Error(t, err)
}

func TestRejectUpgradeBeforeReading(t *testing.T) {
	t.Parallel()
	body := readChunk(func([]byte) (int, error) {
		t.Fatal("unexpected read from upgraded runtime connection")
		return 0, io.EOF
	})
	status, err := checkEnvAck(&http.Response{StatusCode: http.StatusSwitchingProtocols, Body: io.NopCloser(body)})
	require.Error(t, err)
	require.Equal(t, http.StatusBadGateway, status)
}
