// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"context"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/statestore/memory"
)

type interruptedResponse func(*http.Request) (*http.Response, error)

func (f interruptedResponse) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type interruptedBody func() error

func (f interruptedBody) Read([]byte) (int, error) { return 0, f() }

// The next controller must make the same decision whether or not the
// function flushed its headers before the request was interrupted.
func TestWorkflowResponseInterruption(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want actionKind
	}{
		{"shutdown", actInvoke},
		{"deadline", actCompleteRun},
		{"disconnect", actFailRun},
	} {
		for _, phase := range []string{"request", "body"} {
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					ctx := t.Context()
					base, stop := context.WithCancel(ctx)
					defer stop()
					transport := interruptedResponse(func(req *http.Request) (*http.Response, error) {
						interrupt := func() error {
							switch tc.name {
							case "shutdown":
								stop()
							case "deadline":
								<-req.Context().Done()
							default:
								return io.ErrUnexpectedEOF
							}
							return req.Context().Err()
						}
						if phase == "request" {
							return nil, interrupt()
						}
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(interruptedBody(interrupt))}, nil
					})
					checkResponseDecision(t, base, transport, tc.want)
				})
			})
		}
	}
}

func checkResponseDecision(t *testing.T, base context.Context, transport http.RoundTripper, want actionKind) {
	t.Helper()
	store, err := memory.New()
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	el, err := store.EventLog()
	require.NoError(t, err)
	spec := pipelineSpec()
	task := spec.States["a"]
	task.Timeout = &metav1.Duration{Duration: time.Second}
	task.Catch = []fv1.WorkflowCatchRoute{{ErrorType: fv1.WorkflowErrTimeout, Next: "done"}}
	spec.States["a"] = task
	head, err := el.Append(t.Context(), "run", 0, wfLog(t,
		Event{Type: EvRunStarted, Spec: spec},
		Event{Type: EvStepScheduled, State: "a", Attempt: 1},
	))
	require.NoError(t, err)
	inv := NewInvoker(InvokerOptions{
		BaseCtx: base, Client: &http.Client{Transport: transport}, RouterURL: "http://router.test",
		EventLog: el, Wake: func(types.NamespacedName) {},
	})
	inv.run(invocation{stream: "run", expectedSeq: head, namespace: "default", state: "a", stateSpec: task, attempt: 1})
	events, err := el.Read(t.Context(), "run", 0, 10)
	require.NoError(t, err)
	s := newRunState()
	require.NoError(t, s.fold(events, nil))
	next := decide(s, false, time.Now(), nil)
	require.Len(t, next, 1)
	assert.Equal(t, want, next[0].kind, "result: %v", s.Results)
}
