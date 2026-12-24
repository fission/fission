// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package serial_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/fission/fission/test/integration/framework"
)

// TestExecutorRoute exercises the same port-forward used by direct
// specialization. In HA mode only the elected executor returns 200.
func TestExecutorRoute(t *testing.T) {
	f := framework.Connect(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Deployment status may settle while a port-forward to the retiring
	// executor is closing. Redial on EOF only. Any HTTP response is final.
	client := f.ExecutorClient()
	err := wait.PollUntilContextCancel(ctx, 250*time.Millisecond, true, func(ctx context.Context) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.ExecutorBaseURL()+"/readyz", nil)
		if err != nil {
			return false, err
		}
		resp, err := client.Do(req)
		if errors.Is(err, io.EOF) {
			client.CloseIdleConnections()
			return false, nil
		}
		if err != nil {
			return false, err
		}
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return true, nil
	})
	require.NoError(t, err)
}
