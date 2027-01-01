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
		{"duplicate", 200, exposition + "rest_client_requests_total{code=\"200\"} 7\n", false},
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
			assert.Equal(t, "buildermgr", got["3"].component)
			assert.Equal(t, 123.0, got["3"].start)
			assert.Len(t, got["3"].calls, 2)
		})
	}
}

func TestAPICountersDelta(t *testing.T) {
	t.Parallel()
	pod := func(start, count float64) processCounters {
		return processCounters{start: start, calls: map[requestSeries]float64{{method: "GET"}: count}}
	}
	before := APICounters{"a": pod(1, 10), "b": pod(1, 20)}
	for _, tc := range []struct {
		name  string
		after APICounters
		want  float64
		ok    bool
	}{
		{"idle", before, 0, true},
		{"burst", APICounters{"a": pod(1, 12), "b": pod(1, 23)}, 5, true},
		{"masked reset", APICounters{"a": pod(1, 0), "b": pod(1, 50)}, 0, false},
		{"restart", APICounters{"a": pod(2, 15), "b": pod(1, 20)}, 0, false},
		{"replacement", APICounters{"a": pod(1, 10), "c": pod(1, 20)}, 0, false},
		{"lost pod", APICounters{"b": pod(1, 40)}, 0, false},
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

func TestAPICounterSeries(t *testing.T) {
	t.Parallel()
	const header = "# TYPE process_start_time_seconds gauge\nprocess_start_time_seconds 123\n# TYPE rest_client_requests_total counter\n"
	const get = "rest_client_requests_total{method=\"GET\",code=\"200\",host=\"a\"} "
	const post = "rest_client_requests_total{method=\"POST\",code=\"200\",host=\"a\"} "
	const other = "rest_client_requests_total{method=\"GET\",code=\"200\",host=\"b\"} "
	before, err := parseCounters([]byte(header + get + "7\n" + post + "2\n"))
	require.NoError(t, err)
	for _, tc := range []struct {
		name, body string
		want       float64
		ok         bool
	}{
		{"masked reset", get + "1\n" + post + "12\n", 0, false},
		{"missing series", post + "12\n", 0, false},
		{"host replaced", other + "10\n" + post + "2\n", 0, false},
		{"new host", get + "8\n" + other + "3\n" + post + "2\n", 4, true},
		{"reordered labels", post + "3\n" + "rest_client_requests_total{host=\"a\",code=\"200\",method=\"GET\"} 8\n", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			after, err := parseCounters([]byte(header + tc.body))
			require.NoError(t, err)
			beforePod := before
			beforePod.component, after.component = "executor", "executor"
			got, details, ok := APICounters{"a": after}.Breakdown(APICounters{"a": beforePod})
			if !tc.ok {
				assert.Nil(t, details)
			} else if tc.name == "new host" {
				assert.Equal(t, map[string]float64{"executor/GET/200": 4}, details)
			}
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestAPIRequestBreakdown(t *testing.T) {
	t.Parallel()
	pod := func(component string, get, conflict float64) processCounters {
		return processCounters{component: component, start: 1, calls: map[requestSeries]float64{
			{method: "GET", code: "200"}:   get,
			{method: "PATCH", code: "409"}: conflict,
		}}
	}
	before := APICounters{"a": pod("executor", 1, 0), "b": pod("executor", 2, 0), "c": pod("router", 5, 0)}
	after := APICounters{"a": pod("executor", 2, 1), "b": pod("executor", 4, 0), "c": pod("router", 9, 0)}
	total, details, ok := after.Breakdown(before)
	require.True(t, ok)
	assert.Equal(t, 8.0, total)
	assert.Equal(t, map[string]float64{"executor/GET/200": 3, "executor/PATCH/409": 1, "router/GET/200": 4}, details)

	after["c"] = pod("executor", 9, 0)
	_, details, ok = after.Breakdown(before)
	assert.False(t, ok)
	assert.Nil(t, details)
}
