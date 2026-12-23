// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/statestore"
	"github.com/fission/fission/pkg/statestore/memory"
)

// harness is a full engine wired to the memory statestore and a scripted
// httptest router.
type harness struct {
	t      *testing.T
	caps   statestore.Capabilities
	el     statestore.EventLog
	q      statestore.Queue
	kv     statestore.KVStore
	engine *Engine
	run    *fv1.WorkflowRun
	spec   *fv1.WorkflowSpec
	server *httptest.Server

	mu    sync.Mutex
	calls map[string]int // function name -> invocations

	// script maps function name to per-call HTTP status; missing = 200.
	script map[string][]int

	wakes atomic.Int64
}

func newHarness(t *testing.T, spec *fv1.WorkflowSpec) *harness {
	t.Helper()

	caps, err := memory.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = caps.Close() })

	el, err := caps.EventLog()
	require.NoError(t, err)
	q, err := caps.Queue()
	require.NoError(t, err)
	kv, err := caps.KV()
	require.NoError(t, err)

	h := &harness{t: t, caps: caps, el: el, q: q, kv: kv, spec: spec,
		calls: map[string]int{}, script: map[string][]int{}}

	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /fission-function/<name> (default ns is folded).
		name := strings.TrimPrefix(r.URL.Path, "/fission-function/")
		h.mu.Lock()
		h.calls[name]++
		call := h.calls[name]
		status := http.StatusOK
		if s := h.script[name]; call <= len(s) {
			status = s[call-1]
		}
		h.mu.Unlock()

		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"failed":true}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"fn":"` + name + `","call":` + strconv.Itoa(call) + `}`))
	}))
	t.Cleanup(h.server.Close)

	h.run = &fv1.WorkflowRun{
		Name: "run-1", Namespace: "default", UID: types.UID("uid-run-1"),
		Spec: fv1.WorkflowRunSpec{
			WorkflowRef: "wf",
			Input:       &apiextensionsv1.JSON{Raw: []byte(`{"seed":1}`)},
		},
	}

	h.engine = h.newEngine()
	return h
}

// newEngine builds a fresh engine over the SAME statestore — the
// crash-and-resume primitive.
func (h *harness) newEngine() *Engine {
	wake := func(types.NamespacedName) { h.wakes.Add(1) }
	inv := NewInvoker(InvokerOptions{
		Logger: logr.Discard(), Client: h.server.Client(), RouterURL: h.server.URL,
		EventLog: h.el, KV: h.kv, Wake: wake, Workers: 4,
	})
	return NewEngine(EngineOptions{
		Logger: logr.Discard(), EventLog: h.el, Queue: h.q, KV: h.kv,
		Invoker: inv, Wake: wake,
		Rand: func() float64 { return 0.5 }, // deterministic backoff
	})
}

func (h *harness) fetch(context.Context) (*fv1.WorkflowSpec, error) { return h.spec, nil }

// drive reconciles + drains timers until the run reaches a terminal phase or
// the deadline passes. It polls: production wakes are event-driven, but the
// test loop only needs eventual progress.
func (h *harness) drive(t *testing.T, e *Engine, deadline time.Duration) *RunState {
	t.Helper()
	ctx := t.Context()
	var s *RunState
	require.Eventually(t, func() bool {
		e.timerPollOnce(ctx)
		var err error
		s, err = e.Reconcile(ctx, h.run, h.fetch)
		require.NoError(t, err)
		return s.Terminal != ""
	}, deadline, 10*time.Millisecond)
	return s
}

func (h *harness) log(t *testing.T) []Event {
	t.Helper()
	raw, err := h.el.Read(t.Context(), streamName(h.run), 0, 10_000)
	require.NoError(t, err)
	out := make([]Event, 0, len(raw))
	for _, se := range raw {
		e, err := decodeEvent(se)
		require.NoError(t, err)
		out = append(out, e)
	}
	return out
}

// callCount reads the harness invocation counter under the lock. The
// counter is written from the httptest handler goroutine, and a duplicate
// delivery can still be in flight when the run reaches terminal, so an
// unsynchronised read here is a real race, not a formality.
func (h *harness) callCount(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[name]
}

// attempts counts the attempts the LOG records for a state.
//
// Assert retry policy here rather than on the harness call counter. The
// engine guarantees exactly one EvStepScheduled and one result per attempt
// (W1/W2) — it does not guarantee exactly one HTTP delivery per attempt.
// Functions can use X-Fission-Workflow-Attempt-Key to deduplicate
// deliveries. The harness counts every call, including duplicate results
// discarded by the append guard.
func attempts(log []Event, state string) int {
	n := 0
	for _, e := range log {
		if e.Type == EvStepScheduled && e.State == state {
			n++
		}
	}
	return n
}

// assertInvariants re-verifies W1-W6 over the final log.
func assertInvariants(t *testing.T, log []Event, maxAttempts int) {
	t.Helper()
	scheds := map[string]int{}
	results := map[string]int{}
	terminalAt := -1
	for i, e := range log {
		switch e.Type {
		case EvStepScheduled:
			scheds[stepKey(e.State, e.Attempt)]++
			assert.LessOrEqual(t, int(e.Attempt), maxAttempts, "W6: attempt within budget")
		case EvStepSucceeded, EvStepFailed:
			key := stepKey(e.State, e.Attempt)
			results[key]++
			assert.Positive(t, scheds[key], "W3: result only after its schedule")
		case EvRunSucceeded, EvRunFailed, EvRunCancelled, EvRunTimedOut:
			terminalAt = i
		}
	}
	for key, n := range scheds {
		assert.Equal(t, 1, n, "W1: %s scheduled once", key)
	}
	for key, n := range results {
		assert.Equal(t, 1, n, "W2: one result for %s", key)
	}
	require.GreaterOrEqual(t, terminalAt, 0, "run reached a terminal event")
	assert.Equal(t, len(log)-1, terminalAt, "W4: terminal is last")
}

func TestEngineLinearPipeline(t *testing.T) {
	t.Parallel()

	h := newHarness(t, pipelineSpec())
	s := h.drive(t, h.engine, 10*time.Second)

	assert.Equal(t, fv1.WorkflowRunSucceeded, s.Terminal)
	assert.JSONEq(t, `{"fn":"fn-b","call":1}`, string(s.Output))
	log := h.log(t)
	assertInvariants(t, log, 1)
	assert.Equal(t, 1, attempts(log, "a"), "one attempt per state")
	assert.Equal(t, 1, attempts(log, "b"), "one attempt per state")
	assert.GreaterOrEqual(t, h.callCount("fn-a"), 1, "at-least-once execution")
	assert.GreaterOrEqual(t, h.callCount("fn-b"), 1, "at-least-once execution")
}

func TestEngineRetryThenCatch(t *testing.T) {
	t.Parallel()

	spec := pipelineSpec()
	a := spec.States["a"]
	a.Retry = &fv1.RetryPolicy{
		MaxAttempts: new(2),
		BackoffBase: &metav1.Duration{Duration: time.Millisecond},
		BackoffCap:  &metav1.Duration{Duration: 2 * time.Millisecond},
	}
	a.Catch = []fv1.WorkflowCatchRoute{{ErrorType: fv1.WorkflowErrAll, Next: "b"}}
	spec.States["a"] = a

	h := newHarness(t, spec)
	h.script["fn-a"] = []int{500, 500} // both attempts fail

	s := h.drive(t, h.engine, 10*time.Second)

	assert.Equal(t, fv1.WorkflowRunSucceeded, s.Terminal, "catch routed to b, which succeeded")
	log := h.log(t)
	assertInvariants(t, log, 2)
	assert.Equal(t, 2, attempts(log, "a"), "retried to budget")
	assert.Equal(t, 1, attempts(log, "b"), "the catch target runs once")
	assert.GreaterOrEqual(t, h.callCount("fn-a"), 2, "at-least-once per attempt")
	assert.GreaterOrEqual(t, h.callCount("fn-b"), 1, "at-least-once execution")
}

// TestEngineCatchResultPathKeepsDocument pins the catch resultPath contract:
// the error object merges into the flowing document instead of replacing it
// (the SF-parity default), so the catch target still sees the business data —
// the shape a dunning flow needs to retry a charge after a grace period.
func TestEngineCatchResultPathKeepsDocument(t *testing.T) {
	t.Parallel()

	spec := pipelineSpec()
	a := spec.States["a"]
	a.Catch = []fv1.WorkflowCatchRoute{{ErrorType: "CardDeclined", Next: "b", ResultPath: "$.lastError"}}
	spec.States["a"] = a

	h := newHarness(t, spec)
	h.run.Spec.Input = &apiextensionsv1.JSON{Raw: []byte(`{"card":"past-due"}`)}

	var mu sync.Mutex
	bodies := map[string]string{}
	h.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/fission-function/")
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies[name] = string(body)
		mu.Unlock()
		if name == "fn-a" {
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"errorType":"CardDeclined","cause":{"reason":"past due"}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	s := h.drive(t, h.engine, 10*time.Second)
	require.Equal(t, fv1.WorkflowRunSucceeded, s.Terminal)

	mu.Lock()
	defer mu.Unlock()
	assert.JSONEq(t,
		`{"card":"past-due","lastError":{"errorType":"CardDeclined","cause":{"reason":"past due"}}}`,
		bodies["fn-b"], "catch target keeps the document with the error merged at resultPath")
}

func TestEnginePermanentErrorFailsRun(t *testing.T) {
	t.Parallel()

	h := newHarness(t, pipelineSpec())
	h.script["fn-a"] = []int{400} // permanent, no catch declared

	s := h.drive(t, h.engine, 10*time.Second)

	assert.Equal(t, fv1.WorkflowRunFailed, s.Terminal)
	assert.Equal(t, fv1.WorkflowErrPermanentError, s.ErrorType)
	log := h.log(t)
	assert.Equal(t, 1, attempts(log, "a"), "4xx never retries")
	assertInvariants(t, log, 1)
}

func TestEngineCancellation(t *testing.T) {
	t.Parallel()

	h := newHarness(t, pipelineSpec())
	h.run.Annotations = map[string]string{CancelAnnotation: "true"}

	s := h.drive(t, h.engine, 5*time.Second)
	assert.Equal(t, fv1.WorkflowRunCancelled, s.Terminal)
}

// TestEngineCrashPointResume is the RFC's flagship verification: kill the
// engine at every point of the step lifecycle, resume with a fresh instance
// over the same store, and assert convergence with the invariants intact.
// Crash points are expressed as "reconcile/poll N times, then switch
// engines" — each bounded prefix of the drive loop IS a crash point (the
// abandoned instance simply never runs again).
func TestEngineCrashPointResume(t *testing.T) {
	t.Parallel()

	spec := pipelineSpec()
	a := spec.States["a"]
	a.Retry = &fv1.RetryPolicy{
		MaxAttempts: new(2),
		BackoffBase: &metav1.Duration{Duration: time.Millisecond},
		BackoffCap:  &metav1.Duration{Duration: 2 * time.Millisecond},
	}
	spec.States["a"] = a

	// 0..6 pre-crash iterations walk the crash window across: before
	// RunStarted, after schedule/before result, between result and next
	// schedule, between fail and timer, after timer/before reschedule.
	for crashAfter := range 7 {
		t.Run(map[bool]string{true: "crash-early"}[crashAfter < 2]+string(rune('0'+crashAfter)), func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, spec)
			h.script["fn-a"] = []int{500} // first attempt fails, second succeeds

			first := h.engine
			ctx := t.Context()
			for range crashAfter {
				first.timerPollOnce(ctx)
				_, err := first.Reconcile(ctx, h.run, h.fetch)
				require.NoError(t, err)
				time.Sleep(5 * time.Millisecond) // let dispatched workers land
			}

			// The first engine is abandoned mid-flight; a fresh instance
			// resumes from the same store.
			s := h.drive(t, h.newEngine(), 10*time.Second)

			assert.Equal(t, fv1.WorkflowRunSucceeded, s.Terminal)
			assertInvariants(t, h.log(t), 2)
			assert.GreaterOrEqual(t, h.callCount("fn-a"), 1, "at-least-once execution")
		})
	}
}

// TestEngineConcurrentReconcilers races two engine instances over the same
// run under -race: CAS must keep the log consistent (the TLA model's racing
// reconcilers).
func TestEngineConcurrentReconcilers(t *testing.T) {
	t.Parallel()

	h := newHarness(t, pipelineSpec())
	second := h.newEngine()

	ctx := t.Context()
	var wg sync.WaitGroup
	for _, e := range []*Engine{h.engine, second} {
		wg.Go(func() {
			for range 50 {
				e.timerPollOnce(ctx)
				_, err := e.Reconcile(ctx, h.run, h.fetch)
				if err != nil {
					// A conflict surfaced as error would be a bug; record it.
					assert.NoError(t, err)
					return
				}
				time.Sleep(2 * time.Millisecond)
			}
		})
	}
	wg.Wait()

	s := h.drive(t, h.engine, 10*time.Second)
	assert.Equal(t, fv1.WorkflowRunSucceeded, s.Terminal)
	assertInvariants(t, h.log(t), 1)
}

// TestEngineInputPathSelectsRequestBody pins that a function receives the
// InputPath-selected view while ResultPath still merges into the raw flowing
// document (ASL semantics). The regression this guards: InputPath accepted
// at admission but silently ignored at invoke time.
func TestEngineInputPathSelectsRequestBody(t *testing.T) {
	t.Parallel()

	spec := pipelineSpec()
	a := spec.States["a"]
	a.InputPath = "$.order"
	a.ResultPath = "$.charge"
	spec.States["a"] = a
	b := spec.States["b"]
	b.InputPath = "$.charge"
	spec.States["b"] = b

	h := newHarness(t, spec)
	h.run.Spec.Input = &apiextensionsv1.JSON{Raw: []byte(`{"order":{"id":4711},"noise":true}`)}

	var mu sync.Mutex
	bodies := map[string]string{}
	h.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/fission-function/")
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies[name] = string(body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"txn":"t-1"}`))
	})

	s := h.drive(t, h.engine, 10*time.Second)
	require.Equal(t, fv1.WorkflowRunSucceeded, s.Terminal)

	mu.Lock()
	defer mu.Unlock()
	assert.JSONEq(t, `{"id":4711}`, bodies["fn-a"], "fn-a sees only $.order")
	assert.JSONEq(t, `{"txn":"t-1"}`, bodies["fn-b"], "fn-b sees $.charge merged by fn-a's ResultPath")
}

// TestEnginePlainTextFunction pins the lenient success contract: a function
// returning non-JSON (plain text) folds as a JSON string instead of wedging
// the run in a decode-retry loop.
func TestEnginePlainTextFunction(t *testing.T) {
	t.Parallel()

	h := newHarness(t, pipelineSpec())
	h.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello, world!\n"))
	})

	s := h.drive(t, h.engine, 10*time.Second)
	assert.Equal(t, fv1.WorkflowRunSucceeded, s.Terminal)
	assert.JSONEq(t, `"hello, world!\n"`, string(s.Output))
}

// TestEngineSpillsLargeOutputs pins the 64KiB spill path end to end.
func TestEngineSpillsLargeOutputs(t *testing.T) {
	t.Parallel()

	spec := pipelineSpec()
	h := newHarness(t, spec)

	// fn-a returns a >64KiB payload.
	big := `{"blob":"` + strings.Repeat("x", spillThreshold+1024) + `"}`
	h.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/fission-function/")
		h.mu.Lock()
		h.calls[name]++
		h.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		if name == "fn-a" {
			_, _ = w.Write([]byte(big))
			return
		}
		_, _ = w.Write([]byte(`{"small":true}`))
	})

	s := h.drive(t, h.engine, 10*time.Second)
	assert.Equal(t, fv1.WorkflowRunSucceeded, s.Terminal)

	var sawRef bool
	for _, e := range h.log(t) {
		if e.Type == EvStepSucceeded && e.State == "a" {
			assert.Empty(t, e.Output, "large output must not inline")
			assert.NotEmpty(t, e.OutputRef)
			sawRef = true
		}
	}
	assert.True(t, sawRef)
}

func TestW11ReplayWinningBytes(t *testing.T) {
	t.Parallel()
	h := newHarness(t, pipelineSpec())
	stream := streamName(h.run)
	head, err := h.el.Append(t.Context(), stream, 0, wfLog(t,
		Event{Type: EvRunStarted},
		Event{Type: EvStepScheduled, State: "a", Attempt: 1},
	))
	require.NoError(t, err)
	iv := invocation{
		runKey:    types.NamespacedName{Namespace: h.run.Namespace, Name: h.run.Name},
		namespace: h.run.Namespace, runUID: string(h.run.UID), stream: stream, expectedSeq: head,
		state: "a", stateSpec: h.spec.States["a"], attempt: 1,
	}
	large := func(s string) []byte { return []byte(`"` + strings.Repeat(s, spillThreshold+1) + `"`) }
	winner := large("a")
	for _, body := range [][]byte{winner, large("b")} {
		seq, err := h.engine.invoker.appendResult(iv, outcome{succeeded: true, body: body})
		require.NoError(t, err)
		require.Equal(t, head+1, seq)
	}
	events := h.log(t)
	require.Len(t, events, 3)
	require.Equal(t, EvStepSucceeded, events[2].Type)
	require.NotEmpty(t, events[2].OutputRef)
	got, err := h.newEngine().derefFor(h.run)(events[2].OutputRef)
	require.NoError(t, err)
	assert.True(t, string(got) == string(winner), "late result overwrote the accepted result")
}

func TestEngineRetryThenCatchAndReturn(t *testing.T) {
	t.Parallel()
	spec := pipelineSpec()
	a, b := spec.States["a"], spec.States["b"]
	a.Next, b.Next = "done", "a"
	a.Retry = &fv1.RetryPolicy{
		MaxAttempts: new(2),
		BackoffBase: &metav1.Duration{Duration: time.Millisecond},
	}
	a.Catch = []fv1.WorkflowCatchRoute{{ErrorType: fv1.WorkflowErrAll, Next: "b"}}
	spec.States["a"], spec.States["b"] = a, b
	h := newHarness(t, spec)
	// Script by durable attempt so a duplicate request cannot change the
	// outcome. The third invocation is the visit after b recovered.
	h.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/fn-a") && r.Header.Get("X-Fission-Workflow-Attempt") != "3" {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = w.Write([]byte(`{}`))
	})
	state := h.drive(t, h.engine, 10*time.Second)
	require.Equal(t, fv1.WorkflowRunSucceeded, state.Terminal)
	history := h.log(t)
	assert.Equal(t, 3, attempts(history, "a"))
	assert.Equal(t, 1, attempts(history, "b"))
	var timers []int32
	for _, ev := range history {
		if ev.Type == EvTimerFired {
			timers = append(timers, ev.Attempt)
		}
	}
	assert.Equal(t, []int32{1}, timers, "only the retry before Catch needs backoff")
}

// Pause a reader at the last empty page while another controller closes
// the run. The reader still holds a valid scheduled task in memory.
type afterTailRead struct {
	statestore.EventLog
	once     sync.Once
	closeRun func()
}

func (l *afterTailRead) Read(ctx context.Context, stream string, from int64, limit int) ([]statestore.Event, error) {
	page, err := l.EventLog.Read(ctx, stream, from, limit)
	if err == nil && len(page) == 0 {
		l.once.Do(l.closeRun)
	}
	return page, err
}

func TestDispatchAfterTailRead(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"cancel", "cleanup"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, pipelineSpec())
			ctx := t.Context()
			run := h.run
			stream := streamName(run)
			// Loop until a scheduled task falls on a real checkpoint boundary.
			task := h.spec.States["a"]
			task.Next = "a"
			h.spec.States["a"] = task
			events := []Event{{Type: EvRunStarted, Spec: h.spec}}
			for attempt := int32(1); len(events) < checkpointEvery; attempt++ {
				events = append(events, Event{Type: EvStepScheduled, State: "a", Attempt: attempt})
				if len(events) < checkpointEvery {
					events = append(events, Event{Type: EvStepSucceeded, State: "a", Attempt: attempt, Output: []byte("null")})
				}
			}
			head, err := h.el.Append(ctx, stream, 0, wfLog(t, events...))
			require.NoError(t, err)
			checkpoint := newRunState()
			require.NoError(t, h.engine.foldTail(ctx, stream, checkpoint, nil))
			h.engine.saveCheckpoint(ctx, run, checkpoint)
			restored, err := h.engine.loadCheckpoint(ctx, run)
			require.NoError(t, err)
			require.EqualValues(t, checkpointEvery, restored.LastSeq)
			e := h.newEngine()
			e.el = &afterTailRead{EventLog: h.el, closeRun: func() {
				if mode == "cleanup" {
					require.NoError(t, h.engine.CleanupRun(ctx, run.Namespace, run.Name, run.UID))
				} else {
					_, err := h.engine.appendAt(ctx, stream, head, Event{Type: EvRunCancelled})
					require.NoError(t, err)
				}
			}}
			s, err := e.Reconcile(ctx, run, h.fetch)
			e.invoker.mu.Lock()
			_, dispatched := e.invoker.done[string(run.UID)]
			e.invoker.mu.Unlock()
			assert.False(t, dispatched, "dispatched a task after %s", mode)
			if mode == "cleanup" {
				require.ErrorContains(t, err, "missing events")
			} else {
				require.NoError(t, err)
				assert.Equal(t, fv1.WorkflowRunCancelled, s.Terminal)
			}
		})
	}
}

func TestWorkflowHistoryGap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, pipelineSpec())
	stream := streamName(h.run)
	history := wfLog(t, Event{Type: EvRunStarted, Spec: h.spec}, Event{Type: EvRunCancelled},
		Event{Type: EvTimerFired, State: "a", Attempt: 1})
	head, err := h.el.Append(ctx, stream, 0, history)
	require.NoError(t, err)
	require.NoError(t, h.el.Trim(ctx, stream, head))
	state := newRunState()
	require.NoError(t, state.fold(history[:1], nil))
	assert.ErrorContains(t, h.engine.foldTail(ctx, stream, state, nil), "sequence")
	_, err = appendGuarded(ctx, h.el, stream, 1, Event{Type: EvTimerFired}, func(ev Event) bool {
		return isTerminalEvent(ev.Type)
	})
	require.NoError(t, err)
	after, err := h.el.Head(ctx, stream)
	require.NoError(t, err)
	assert.Equal(t, head, after, "retried across a missing terminal event")
}

func TestNoTimerAfterCleanup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	spec := waitSpec()
	spec.States["pause"].Duration.Duration = 0
	h := newHarness(t, spec)
	e := h.newEngine()
	_, err := h.el.Append(ctx, streamName(h.run), 0, wfLog(t, Event{Type: EvRunStarted, Spec: spec}))
	require.NoError(t, err)
	e.el = &afterTailRead{EventLog: h.el, closeRun: func() {
		require.NoError(t, h.engine.CleanupRun(ctx, h.run.Namespace, h.run.Name, h.run.UID))
	}}
	_, err = e.Reconcile(ctx, h.run, h.fetch)
	require.ErrorContains(t, err, "missing events")
	assert.Zero(t, e.timerPollOnce(ctx), "stale timer reached the queue")
}
