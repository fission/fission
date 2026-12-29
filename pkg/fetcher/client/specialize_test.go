// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/fetcher"
)

type replyFunc func(*http.Request) (*http.Response, error)

func (f replyFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestSpecializationReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		attempts int
	}{
		{"dial", 2}, {"prepare", 2}, {"reset", 1}, {"runtime", 1}, {"rate limited", 1}, {"redirect", 1}, {"upgrade", 1}, {"accepted", 1}, {"connected", 1}, {"fetch", 2}, {"upload", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				c := makeClientWithTransport(logr.Discard(), "http://fetcher", replyFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					require.NoError(t, r.Body.Close())
					resp := &http.Response{Request: r, StatusCode: 503, Header: make(http.Header), Body: http.NoBody}
					if calls > 1 {
						resp.StatusCode = 200
						resp.Body = io.NopCloser(strings.NewReader("{}"))
						return resp, nil
					}
					switch tc.name {
					case "dial":
						return nil, &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
					case "connected":
						if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.GotConn != nil {
							tr.GotConn(httptrace.GotConnInfo{})
						}
						return nil, syscall.ECONNREFUSED
					case "prepare":
						resp.Header.Set("X-Fission-Specialize-Retry", "before-load")
					case "reset":
						return nil, syscall.ECONNRESET
					case "upgrade":
						resp.StatusCode = http.StatusSwitchingProtocols
						resp.Header.Set(fetcher.SpecializeRetryHeader, fetcher.RetryBeforeLoad)
					case "accepted":
						resp.StatusCode = http.StatusAccepted
						resp.Header.Set(fetcher.SpecializeRetryHeader, fetcher.RetryBeforeLoad)
					case "redirect":
						resp.Header.Set(fetcher.SpecializeRetryHeader, fetcher.RetryBeforeLoad)
						resp.StatusCode = 307
						resp.Header.Set("Location", "/other")
					case "rate limited":
						resp.StatusCode = 429
					}
					return resp, nil
				}))
				var err error
				switch tc.name {
				case "fetch":
					err = c.Fetch(t.Context(), &fetcher.FunctionFetchRequest{})
				case "upload":
					_, err = c.Upload(t.Context(), &fetcher.ArchiveUploadRequest{})
				default:
					err = c.Specialize(t.Context(), &fetcher.FunctionSpecializeRequest{})
				}
				assert.Equal(t, tc.attempts, calls)
				if tc.attempts == 1 {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
			})
		})
	}
}

func TestPoolEnvRequiresFetcherAck(t *testing.T) {
	t.Parallel()
	req := &fetcher.FunctionSpecializeRequest{FetchReq: fetcher.FunctionFetchRequest{PoolEnv: &fetcher.PoolEnvSources{}}}
	for _, reply := range []string{"", "{}", fetcher.PoolEnvAck} {
		c := makeClientWithTransport(logr.Discard(), "http://fetcher", replyFunc(func(r *http.Request) (*http.Response, error) {
			require.Equal(t, "/specialize-env", r.URL.Path)
			require.NoError(t, r.Body.Close())
			return &http.Response{Request: r, StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
		}))
		err := c.Specialize(t.Context(), req)
		if reply == fetcher.PoolEnvAck {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
	}
}
