// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package messageQueue

import (
	"net/http"
	"os"
	"time"

	hmacauth "github.com/fission/fission/pkg/auth/hmac"
)

// NewDeliveryClient uses the provider's connection pool for router invocations.
// Only the direct function response can settle an attempt. Return a redirect
// to the provider so its usual retry and error-topic rules apply.
func NewDeliveryClient(rt http.RoundTripper) *http.Client {
	if master := os.Getenv("FISSION_INTERNAL_AUTH_SECRET"); master != "" {
		rt = hmacauth.ServiceSigner([]byte(master), hmacauth.ServiceRouterInternal, rt, time.Now)
	}
	return &http.Client{
		Transport: rt,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
