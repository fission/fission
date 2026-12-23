// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

func TestReleaseGroup(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var g ReleaseGroup
		require.NoError(t, g.Wait(t.Context()))
		first, second := make(chan struct{}), make(chan struct{})
		g.Go(func() { <-first })
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		short, long := make(chan error, 1), make(chan error, 1)
		go func() { short <- g.Wait(ctx) }()
		go func() { long <- g.Wait(t.Context()) }()
		synctest.Wait()
		g.Go(func() { <-second })
		close(first)
		synctest.Wait()
		assert.Empty(t, long)
		require.ErrorIs(t, <-short, context.DeadlineExceeded)
		assert.Empty(t, long)
		close(second)
		require.NoError(t, <-long)
		require.NoError(t, g.Wait(t.Context()))
	})
}

func TestFailedConfirmationDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newTestClient(&errorRecordingSink{}, "http://executor")
		finish := make(chan struct{})
		c.httpClient.Transport = admissionTransport(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			if req.URL.Path == "/v2/confirmAdmission" {
				return nil, errors.New("lost reply")
			}
			assert.Equal(t, "/v2/unTapService", req.URL.Path)
			<-finish
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		group := ReleasesFor(c)
		var id string
		_, err := c.acceptAddress(t.Context(), &fv1.Function{}, &id, "", `{"Address":"pod:8888","ID":"offer"}`)
		require.Error(t, err)
		result := make(chan error, 1)
		go func() { result <- group.Wait(t.Context()) }()
		synctest.Wait()
		assert.Empty(t, result)
		close(finish)
		require.NoError(t, <-result)
	})
}
