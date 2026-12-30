// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fetcher"
	"github.com/fission/fission/pkg/fetcher/client"
	fake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestSpecializeRetryProtocol(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"success", 200}, {"node loaded", 202}, {"upgrade", 101}, {"runtime unavailable", 503}, {"lost response", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var loads, requests atomic.Int32
			runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				loads.Add(1)
				assert.Equal(t, "/v2/specialize", r.URL.Path)
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.status)
			}))
			defer runtime.Close()
			rt := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, runtime.Listener.Addr().String())
			}}
			defer rt.CloseIdleConnections()
			pkg := &fv1.Package{Name: "fn", Namespace: "default"}
			pkg.Spec.Deployment.Literal = []byte("function")
			pkg.Status.BuildStatus = fv1.BuildStatusPending
			fc := fake.NewClientset()
			fc.PrependReactor("get", "packages", func(ktesting.Action) (bool, k8sruntime.Object, error) {
				current := pkg.DeepCopy()
				if requests.Load() > 1 {
					current.Status.BuildStatus = fv1.BuildStatusSucceeded
				}
				return true, current, nil
			})
			f := fetcher.NewSpecializationTestFetcher(t, fc, rt)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				f.SpecializeHandler(w, r)
			}))
			defer server.Close()
			c := client.MakeClient(logr.Discard(), server.URL, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := c.Specialize(ctx, &fetcher.FunctionSpecializeRequest{
				FetchReq: fetcher.FunctionFetchRequest{Package: pkg.ObjectMeta, Filename: "deploy", FetchType: fv1.FETCH_DEPLOYMENT},
				LoadReq:  fetcher.FunctionLoadRequest{EnvVersion: 2, FunctionName: "run"},
			})
			assert.EqualValues(t, 2, requests.Load())
			assert.EqualValues(t, 1, loads.Load())
			if tc.status == http.StatusOK || tc.status == http.StatusAccepted {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
