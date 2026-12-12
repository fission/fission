// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package error

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsNotFound(t *testing.T) {
	errs := map[error]bool{
		nil: false,
		MakeError(ErrorNotFound, "someone not found"):                                             true,
		MakeError(ErrorTooManyRequests, "too many requests"):                                      false,
		fmt.Errorf("other information: %w", MakeError(ErrorNotFound, "someone not found")):        true,
		fmt.Errorf("other information: %w", MakeError(ErrorTooManyRequests, "too many requests")): false,
	}

	for err, want := range errs {
		require.Equal(t, want, IsNotFound(err))
	}
}

func TestGetHTTPError(t *testing.T) {
	errs := map[int]error{
		http.StatusBadRequest:      MakeError(ErrorInvalidArgument, ""),
		http.StatusConflict:        fmt.Errorf("%w", MakeError(ErrorNameExists, "")),
		http.StatusNotFound:        fmt.Errorf("%w", MakeError(ErrorNotFound, "")),
		http.StatusTooManyRequests: fmt.Errorf("other information: %w", MakeError(ErrorTooManyRequests, "too many requests")),
	}
	for want, err := range errs {
		code, _ := GetHTTPError(err)
		require.Equal(t, want, code)
	}
}

func TestHTTPStatusRoundTrip(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusServiceUnavailable, 499} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			err := MakeErrorFromHTTP(&http.Response{StatusCode: status, Body: http.NoBody})
			var fe Error
			require.ErrorAs(t, err, &fe)
			require.NotEmpty(t, fe.Description())
			got, _ := GetHTTPError(err)
			require.Equal(t, status, got)
		})
	}
}
