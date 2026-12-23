// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestRollbackAfterDeadline(t *testing.T) {
	t.Parallel()
	// Use the HTTP client because the fake client ignores context cancellation.
	requests := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodDelete, r.Method)
		var opts metav1.DeleteOptions
		if !assert.NoError(t, json.UnmarshalRead(r.Body, &opts)) || !assert.NotNil(t, opts.Preconditions) || !assert.NotNil(t, opts.Preconditions.UID) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case requests <- r.URL.Path + " " + string(*opts.Preconditions.UID):
		default:
			t.Errorf("unexpected extra delete for %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/namespaces/team/services/fn" {
			// A new Service now occupies the name. The Deployment is still ours.
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","code":409}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success","code":200}`))
	}))
	defer server.Close()
	kube, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	require.NoError(t, err)
	expired, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	require.ErrorIs(t, expired.Err(), context.DeadlineExceeded)
	RollbackCreate(expired, kube, logr.Discard(), "team", "fn", "original-service", "original-deployment")
	require.Len(t, requests, 2)
	assert.ElementsMatch(t, []string{"/api/v1/namespaces/team/services/fn original-service", "/apis/apps/v1/namespaces/team/deployments/fn original-deployment"}, []string{<-requests, <-requests})
}
