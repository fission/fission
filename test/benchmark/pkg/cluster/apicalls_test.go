// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const exposition = `# TYPE process_start_time_seconds gauge
process_start_time_seconds 123
# TYPE rest_client_requests_total counter
rest_client_requests_total{code="200"} 7
rest_client_requests_total{code="404"} 2
`

func TestReadAPICounters(t *testing.T) {
	t.Parallel()
	const pods = "/api/v1/namespaces/fission/pods"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		valid  bool
	}{
		{"complete", 200, exposition, true},
		{"forbidden", 403, "denied", false},
		{"missing counters", 200, "", false},
		{"malformed", 200, "not a sample", false},
		{"nonfinite", 200, exposition + "rest_client_requests_total NaN\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			mux.HandleFunc(pods, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "svc in (router,executor,buildermgr)", r.URL.Query().Get("labelSelector"))
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"kind":"PodList","apiVersion":"v1","items":[
					{"metadata":{"name":"rt","uid":"1","labels":{"svc":"router"}}},
					{"metadata":{"name":"ex","uid":"2","labels":{"svc":"executor"}}},
					{"metadata":{"name":"bm","uid":"3","labels":{"svc":"buildermgr"}}}]}`)
			})
			for _, name := range []string{"rt", "ex", "bm"} {
				mux.HandleFunc(pods+"/http:"+name+":8080/proxy/metrics", func(w http.ResponseWriter, r *http.Request) {
					if name == "bm" {
						w.WriteHeader(tc.status)
						_, _ = fmt.Fprint(w, tc.body)
						return
					}
					_, _ = fmt.Fprint(w, exposition)
				})
			}
			srv := httptest.NewServer(mux)
			defer srv.Close()
			kube, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
			require.NoError(t, err)
			got, err := ReadAPICounters(t.Context(), kube, "fission")
			if !tc.valid {
				require.Error(t, err)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			require.Len(t, got, 3)
			assert.Equal(t, processCounters{start: 123, calls: 9}, got["3"])
		})
	}
}

func TestAPICountersDelta(t *testing.T) {
	t.Parallel()
	before := APICounters{"a": {1, 10}, "b": {1, 20}}
	for _, tc := range []struct {
		name  string
		after APICounters
		want  float64
		ok    bool
	}{
		{"idle", before, 0, true},
		{"burst", APICounters{"a": {1, 12}, "b": {1, 23}}, 5, true},
		{"masked reset", APICounters{"a": {1, 0}, "b": {1, 50}}, 0, false},
		{"restart", APICounters{"a": {2, 15}, "b": {1, 20}}, 0, false},
		{"replacement", APICounters{"a": {1, 10}, "c": {1, 20}}, 0, false},
		{"lost pod", APICounters{"b": {1, 40}}, 0, false},
		{"no snapshot", nil, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := tc.after.Delta(before)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
