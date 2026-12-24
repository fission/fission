// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	ferror "github.com/fission/fission/pkg/error"
	fetcherConfig "github.com/fission/fission/pkg/fetcher/config"
	fakefission "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

// A successful fetch can return newer code for a stale router snapshot.
// Change the owner inside the HTTP request so a pre-load check cannot pass.
func TestColdStartOwner(t *testing.T) {
	for _, tc := range []struct {
		name          string
		pinned, valid bool
	}{
		{"current", false, true}, {"updated", false, false}, {"replaced", false, false}, {"deleted", false, false}, {"pinned", true, true}, {"retired", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := fnForService("hello", 1)
			live := fn.DeepCopy()
			v := &fv1.FunctionVersion{Name: "hello-v1", Namespace: fn.Namespace, Spec: fv1.FunctionVersionSpec{FunctionName: fn.Name, FunctionUID: fn.UID, FunctionGeneration: 1}}
			if tc.pinned {
				fn.Labels = map[string]string{fv1.FUNCTION_VERSION: v.Name}
			}
			fc := fakefission.NewClientset(live, v)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				functions := fc.CoreV1().Functions(fn.Namespace)
				switch tc.name {
				case "deleted":
					assert.NoError(t, functions.Delete(r.Context(), fn.Name, metav1.DeleteOptions{}))
				case "retired":
					assert.NoError(t, fc.CoreV1().FunctionVersions(fn.Namespace).Delete(r.Context(), v.Name, metav1.DeleteOptions{}))
				case "updated", "pinned", "replaced":
					next := live.DeepCopy()
					if tc.name == "replaced" {
						next.UID = "new"
					} else {
						next.Generation++
					}
					_, err := functions.Update(r.Context(), next, metav1.UpdateOptions{})
					assert.NoError(t, err)
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			t.Setenv("TEST_FETCHER_URL", server.URL+"/")
			cfg, err := fetcherConfig.MakeFetcherConfig("/userfunc")
			require.NoError(t, err)
			gp := &GenericPool{logger: logr.Discard(), env: newTestEnv(), fissionClient: fc, fetcherConfig: cfg}
			pod := &apiv1.Pod{Status: apiv1.PodStatus{PodIP: "127.0.0.1"}}
			err = gp.snapshot().specializePod(t.Context(), pod, fn)
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			code, _ := ferror.GetHTTPError(err)
			assert.Equal(t, http.StatusServiceUnavailable, code)
		})
	}
}
