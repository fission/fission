// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package function

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
)

// fakeDLQInput embeds cli.Input (nil) and overrides only the accessors the DLQ
// actioners use.
type fakeDLQInput struct {
	cli.Input
	s   map[string]string
	b   map[string]bool
	i   map[string]int
	set map[string]bool
}

func (f fakeDLQInput) String(k string) string   { return f.s[k] }
func (f fakeDLQInput) Bool(k string) bool       { return f.b[k] }
func (f fakeDLQInput) Int(k string) int         { return f.i[k] }
func (f fakeDLQInput) IsSet(k string) bool      { return f.set[k] }
func (f fakeDLQInput) Context() context.Context { return context.Background() }

// recordedReq captures one request the mock router received.
type recordedReq struct {
	Method string
	Path   string
	Query  string
	Auth   string
	Body   string
}

// mockRouter starts an httptest.Server standing in for the router internal DLQ API,
// points FISSION_ROUTER_INTERNAL_URL at it, and records every request. handler
// returns the JSON body per request.
func mockRouter(t *testing.T, handler func(r *http.Request) (int, string)) *[]recordedReq {
	t.Helper()
	var got []recordedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, recordedReq{
			Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
			Auth: r.Header.Get("Authorization"), Body: string(body),
		})
		code, resp := handler(r)
		w.WriteHeader(code)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("FISSION_ROUTER_INTERNAL_URL", srv.URL)
	return &got
}

func TestDLQCLIList(t *testing.T) {
	got := mockRouter(t, func(*http.Request) (int, string) {
		return http.StatusOK, `{"messages":[{"id":"asyncinv/1","namespace":"ns","function":"fn","reason":"http_4xx","attempts":3}]}`
	})
	in := fakeDLQInput{
		s:   map[string]string{flagkey.Namespace: "ns"},
		i:   map[string]int{flagkey.DlqLimit: 50},
		set: map[string]bool{flagkey.DlqLimit: true},
	}
	require.NoError(t, (&dlqSubCommand{}).list(in))

	require.Len(t, *got, 1)
	req := (*got)[0]
	assert.Equal(t, http.MethodGet, req.Method)
	assert.Equal(t, dlqAPIList, req.Path)
	assert.Contains(t, req.Query, "namespace=ns")
	assert.Contains(t, req.Query, "limit=50", "per-page limit is capped to the requested max")
}

// TestDLQCLIListPagesAllResults proves list follows nextToken across pages rather
// than showing only the first — the operator sees the whole (large) DLQ.
func TestDLQCLIListPagesAllResults(t *testing.T) {
	page := 0
	got := mockRouter(t, func(*http.Request) (int, string) {
		page++
		if page == 1 {
			return http.StatusOK, `{"messages":[{"id":"a"},{"id":"b"}],"nextToken":"b"}`
		}
		return http.StatusOK, `{"messages":[{"id":"c"}]}`
	})
	// max=0 (no --limit) → fetch every page.
	msgs, more, err := (&dlqSubCommand{}).fetchDeadLetters(fakeDLQInput{}, "", 0)
	require.NoError(t, err)
	assert.False(t, more)
	assert.Len(t, msgs, 3, "both pages accumulated")
	require.Len(t, *got, 2, "followed nextToken to the second page")
	assert.Contains(t, (*got)[1].Query, "token=b", "second page continues from nextToken")
}

func TestDLQCLIShow(t *testing.T) {
	got := mockRouter(t, func(*http.Request) (int, string) {
		return http.StatusOK, `{"id":"asyncinv/7","namespace":"ns","function":"fn","envelope":{"function":"fn"}}`
	})
	in := fakeDLQInput{s: map[string]string{flagkey.DlqID: "asyncinv/7"}}
	require.NoError(t, (&dlqSubCommand{}).show(in))

	require.Len(t, *got, 1)
	assert.Equal(t, dlqAPIShow, (*got)[0].Path)
	assert.Contains(t, (*got)[0].Query, "id=asyncinv%2F7")
}

func TestDLQCLIRedriveByID(t *testing.T) {
	got := mockRouter(t, func(*http.Request) (int, string) {
		return http.StatusOK, `{"count":1}`
	})
	in := fakeDLQInput{s: map[string]string{flagkey.DlqID: "asyncinv/3"}}
	require.NoError(t, (&dlqSubCommand{}).redrive(in))

	require.Len(t, *got, 1)
	req := (*got)[0]
	assert.Equal(t, http.MethodPost, req.Method)
	assert.Equal(t, dlqAPIRedrive, req.Path)
	var body dlqRedriveReq
	require.NoError(t, json.Unmarshal([]byte(req.Body), &body))
	assert.Equal(t, []string{"asyncinv/3"}, body.IDs)
}

func TestDLQCLIRedriveAll(t *testing.T) {
	got := mockRouter(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodGet {
			return http.StatusOK, `{"messages":[{"id":"a"},{"id":"b"}]}`
		}
		return http.StatusOK, `{"count":2}`
	})
	in := fakeDLQInput{b: map[string]bool{flagkey.DlqAll: true}}
	require.NoError(t, (&dlqSubCommand{}).redrive(in))

	require.Len(t, *got, 2, "redrive --all lists then redrives")
	assert.Equal(t, http.MethodGet, (*got)[0].Method)
	assert.Equal(t, http.MethodPost, (*got)[1].Method)
	var body dlqRedriveReq
	require.NoError(t, json.Unmarshal([]byte((*got)[1].Body), &body))
	assert.Equal(t, []string{"a", "b"}, body.IDs)
}

func TestDLQCLIRedriveArgErrors(t *testing.T) {
	mockRouter(t, func(*http.Request) (int, string) { return http.StatusOK, `{}` })
	// Neither --id nor --all.
	err := (&dlqSubCommand{}).redrive(fakeDLQInput{})
	assert.ErrorContains(t, err, "one of --id or --all")
	// Both.
	err = (&dlqSubCommand{}).redrive(fakeDLQInput{
		s: map[string]string{flagkey.DlqID: "x"}, b: map[string]bool{flagkey.DlqAll: true},
	})
	assert.ErrorContains(t, err, "mutually exclusive")
}

func TestDLQCLIPurge(t *testing.T) {
	got := mockRouter(t, func(*http.Request) (int, string) { return http.StatusOK, `{"count":5}` })
	require.NoError(t, (&dlqSubCommand{}).purge(fakeDLQInput{}))
	require.Len(t, *got, 1)
	assert.Equal(t, http.MethodPost, (*got)[0].Method)
	assert.Equal(t, dlqAPIPurge, (*got)[0].Path)
}

func TestDLQCLIDisabled501(t *testing.T) {
	mockRouter(t, func(*http.Request) (int, string) {
		return http.StatusNotImplemented, "async invocation is not enabled on this cluster\n"
	})
	err := (&dlqSubCommand{}).purge(fakeDLQInput{})
	assert.ErrorContains(t, err, "not enabled")
}

func TestDLQCLIServerError(t *testing.T) {
	mockRouter(t, func(*http.Request) (int, string) {
		return http.StatusInternalServerError, "boom\n"
	})
	err := (&dlqSubCommand{}).purge(fakeDLQInput{})
	assert.ErrorContains(t, err, "500")
	assert.ErrorContains(t, err, "boom")
}

func TestDLQCLIRedriveLargeQueue(t *testing.T) {
	// SQL IDs use the queue name plus 32 hex digits. A single request
	// containing this list exceeds the router's 1 MiB body limit.
	const total = 24001
	want := make([]string, total)
	for i := range want {
		want[i] = fmt.Sprintf("asyncinv/%032x", i)
	}
	got := mockRouter(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodPost {
			if r.ContentLength > 1<<20 {
				return http.StatusRequestEntityTooLarge, "redrive body too large"
			}
			return http.StatusOK, `{"count":1}`
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("token"))
		end := min(start+dlqPageSize, total)
		resp := dlqListResp{}
		for _, id := range want[start:end] {
			resp.Messages = append(resp.Messages, dlqMessage{ID: id})
		}
		if end < total {
			resp.NextToken = strconv.Itoa(end)
		}
		body, err := json.Marshal(resp)
		assert.NoError(t, err)
		return http.StatusOK, string(body)
	})
	in := fakeDLQInput{b: map[string]bool{flagkey.DlqAll: true}}
	require.NoError(t, (&dlqSubCommand{}).redrive(in))
	var submitted []string
	for _, req := range *got {
		if req.Method == http.MethodGet {
			require.Empty(t, submitted, "finish listing before mutating the queue")
			continue
		}
		var batch dlqRedriveReq
		require.NoError(t, json.Unmarshal([]byte(req.Body), &batch))
		require.LessOrEqual(t, len(batch.IDs), dlqPageSize)
		submitted = append(submitted, batch.IDs...)
	}
	assert.Equal(t, want, submitted)
}

func TestDLQCLIRedrivePartialFailure(t *testing.T) {
	var posts atomic.Int32
	got := mockRouter(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodGet {
			page, _ := strconv.Atoi(r.URL.Query().Get("token"))
			resp := dlqListResp{}
			for i := range dlqPageSize {
				resp.Messages = append(resp.Messages, dlqMessage{ID: fmt.Sprint(page*dlqPageSize + i)})
			}
			if page < 2 {
				resp.NextToken = strconv.Itoa(page + 1)
			}
			body, err := json.Marshal(resp)
			assert.NoError(t, err)
			return http.StatusOK, string(body)
		}
		if posts.Add(1) == 1 {
			return http.StatusOK, `{"count":997}`
		}
		return http.StatusServiceUnavailable, "store unavailable"
	})
	in := fakeDLQInput{b: map[string]bool{flagkey.DlqAll: true}, s: map[string]string{flagkey.DlqQueue: "mq-egress-kafka"}}
	err := (&dlqSubCommand{}).redrive(in)
	require.ErrorContains(t, err, "997")
	assert.ErrorContains(t, err, "store unavailable")
	assert.Equal(t, int32(2), posts.Load())
	for _, req := range *got {
		assert.Contains(t, req.Query, "queue=mq-egress-kafka")
	}
}
