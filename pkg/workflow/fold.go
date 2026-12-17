// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/statestore"
	"github.com/fission/fission/pkg/workflow/expr"
)

// derefFn resolves a spilled document by its KV ref. Spilled entries are
// immutable (keyed by content), so dereferencing keeps
// the fold deterministic: same log → same refs → same content.
type derefFn func(ref string) (jsontext.Value, error)

// stepResult is one recorded (state, attempt) outcome.
type stepResult struct {
	Succeeded bool           `json:"succeeded"`
	ErrorType string         `json:"errorType,omitempty"`
	Cause     jsontext.Value `json:"cause,omitempty"`
}

// maxRecentEvents bounds the status tail (etcd visibility only; the full
// history is the stream).
const maxRecentEvents = 20

// RunState is the deterministic fold of a run's events — everything decide
// works from. JSON-serializable for checkpointing; losing a checkpoint only
// costs a longer re-fold, never correctness.
type RunState struct {
	Spec  *fv1.WorkflowSpec `json:"spec,omitempty"`
	Input jsontext.Value    `json:"input,omitempty"`

	// Current is the state whose turn it is ("" before RunStarted). Doc /
	// DocRef is the document flowing into it (already shaped by the previous
	// step's worker). Choice states are resolved during advancement, so
	// Current is always a Task, Succeed, or Fail state — only Task states
	// append step events, matching workflowfold.tla's task-step model.
	Current string         `json:"current,omitempty"`
	Doc     jsontext.Value `json:"doc,omitempty"`
	DocRef  string         `json:"docRef,omitempty"`

	// Attempts is each state's highest scheduled attempt (TLA AttemptsOf);
	// Results records outcomes keyed "state/attempt" (TLA HasResult).
	Attempts map[string]int32      `json:"attempts,omitempty"`
	Results  map[string]stepResult `json:"results,omitempty"`
	// TimerFired records consumed backoff timers keyed "state/attempt".
	TimersFired map[string]bool `json:"timersFired,omitempty"`

	// LastWaitSeq changes only when this machine consumes a Wait timer.
	// Sibling events advance the stream head without starting a new visit.
	LastWaitSeq int64 `json:"lastWaitSeq,omitempty"`

	// BranchRuns holds the live parallel region's per-branch mini-runs,
	// keyed by branch index ("0", "1", ...). A branch is a run in miniature:
	// same fold machinery, spec synthesized from the branch definition
	// (checkpointed as-is — at <=10 branches / <=100 items with bounded
	// branch specs, correctness-simple beats a custom spec-stripping
	// marshal). Non-nil exactly while Current is a Parallel/Map state.
	// RegionID names this region instance ("state@entrySeq"); branch events
	// carry it so a drained straggler from a CLOSED region can never be
	// mistaken for the live one.
	BranchRuns map[string]*RunState `json:"branchRuns,omitempty"`
	RegionID   string               `json:"regionID,omitempty"`

	// PendingCompletion is set when advancement reached the end (End=true or
	// a Succeed state): decide appends the terminal event.
	PendingCompletion bool `json:"pendingCompletion,omitempty"`
	// PendingError is a fold-level failure awaiting terminal/catch routing:
	// NoChoiceMatched, or a Fail state reached.
	PendingError string `json:"pendingError,omitempty"`

	// Terminal is set by a terminal event; nothing folds after it (W4).
	Terminal  fv1.WorkflowRunPhase `json:"terminal,omitempty"`
	Output    jsontext.Value       `json:"output,omitempty"`
	OutputRef string               `json:"outputRef,omitempty"`
	ErrorType string               `json:"errorType,omitempty"`
	Cause     jsontext.Value       `json:"cause,omitempty"`

	StartedAt time.Time `json:"startedAt,omitempty"`
	LastSeq   int64     `json:"lastSeq,omitempty"`

	Recent []fv1.WorkflowRunEventSummary `json:"recent,omitempty"`
}

func newRunState() *RunState {
	return &RunState{
		Attempts:    map[string]int32{},
		Results:     map[string]stepResult{},
		TimersFired: map[string]bool{},
	}
}

// normalize re-initializes the maps a JSON round trip nils out (all map
// fields are omitempty, so a checkpoint of a fresh mini-run — or of a run
// that never retried — restores nil maps, and the next fold would panic on
// assignment). Walks BranchRuns.
func (s *RunState) normalize() {
	if s.Attempts == nil {
		s.Attempts = map[string]int32{}
	}
	if s.Results == nil {
		s.Results = map[string]stepResult{}
	}
	if s.TimersFired == nil {
		s.TimersFired = map[string]bool{}
	}
	for _, mini := range s.BranchRuns {
		mini.normalize()
	}
}

func stepKey(state string, attempt int32) string {
	return fmt.Sprintf("%s/%d", state, attempt)
}

// fold applies events (ascending seq) onto s. Pure given deref (immutable
// refs). The log is CAS-protected, so an impossible sequence is corruption:
// fail loud, never guess.
func (s *RunState) fold(events []statestore.Event, deref derefFn) error {
	for _, se := range events {
		if se.Seq != s.LastSeq+1 {
			return fmt.Errorf("fold: event sequence %d does not follow %d", se.Seq, s.LastSeq)
		}
		e, err := decodeEvent(se)
		if err != nil {
			return err
		}
		if s.Terminal != "" {
			// Older releases could append a timer after termination.
			// Keep those histories replayable.
			if e.Type == EvTimerFired {
				s.LastSeq = se.Seq
				continue
			}
			return fmt.Errorf("fold: %s at seq %d after terminal %s (W4 violated — corrupt stream)", e.Type, se.Seq, s.Terminal)
		}
		if e.Branch != "" && e.Region != s.RegionID &&
			(e.Type == EvStepSucceeded || e.Type == EvStepFailed || e.Type == EvTimerFired) {
			// A draining sibling's result (or timer) from a CLOSED region —
			// after a join, fail-fast, or catch routing (even one that
			// entered ANOTHER region reusing the same branch keys, which is
			// why the match is on RegionID, not just region liveness). This
			// is a DOCUMENTED deviation from the model's strict W8: the TLA
			// reconcilers replan from a fresh read after a lost CAS, so no
			// branch event can ever follow the join there — but our
			// appendGuarded retries at the new head, and a sibling in flight
			// when the region closed can append before the terminal lands.
			// The event changes nothing (the region's outcome was decided by
			// an earlier event, identically for every replayer); schedules
			// with a stale region remain corruption (they only come from
			// CAS-fenced decide appends and cannot go stale).
			s.LastSeq = se.Seq
			continue
		}
		if err := s.apply(e, se, deref); err != nil {
			return fmt.Errorf("fold: seq %d (%s): %w", se.Seq, e.Type, err)
		}
		s.LastSeq = se.Seq
		s.pushRecent(e, se)
	}
	return nil
}

func (s *RunState) apply(e Event, se statestore.Event, deref derefFn) error {
	if e.Branch != "" {
		return s.applyBranchEvent(e, se, deref)
	}
	switch e.Type {
	case EvBranchesJoined:
		if s.BranchRuns == nil {
			return fmt.Errorf("joined without a live parallel region (W8)")
		}
		for key, mini := range s.BranchRuns {
			if !mini.PendingCompletion {
				return fmt.Errorf("joined while branch %s is not complete (W7)", key)
			}
		}
		// The event carries the shaped post-join document, like a step result.
		s.Doc, s.DocRef = e.Output, e.OutputRef
		st := s.Spec.States[s.Current]
		s.BranchRuns, s.RegionID = nil, ""
		if st.End {
			s.Current = ""
			s.PendingCompletion = true
			return nil
		}
		return s.advance(st.Next, deref)

	case EvRunStarted:
		if s.Spec != nil {
			return fmt.Errorf("duplicate RunStarted")
		}
		if e.Spec == nil {
			return fmt.Errorf("RunStarted without a spec snapshot")
		}
		s.Spec = e.Spec
		s.Input = e.Input
		s.StartedAt = se.At
		s.Doc = e.Input
		return s.advance(e.Spec.StartAt, deref)

	case EvStepScheduled:
		if e.State != s.Current {
			return fmt.Errorf("scheduled %q but current state is %q", e.State, s.Current)
		}
		if s.Spec == nil || s.Spec.States[e.State].Type != fv1.WorkflowStateTask {
			return fmt.Errorf("scheduled non-task state %q", e.State)
		}
		// A loop may revisit a completed task. Use the same decision as
		// the writer to distinguish that visit from an unresolved attempt
		// or a retry whose backoff timer has not fired.
		next := decideStep(s, "", e.State, nil)
		if next.kind != actScheduleStep || e.Attempt <= 0 || e.Attempt != next.attempt {
			return fmt.Errorf("unexpected schedule for %q attempt %d (W1/W5)", e.State, e.Attempt)
		}
		s.Attempts[e.State] = e.Attempt
		return nil

	case EvStepSucceeded, EvStepFailed:
		key := stepKey(e.State, e.Attempt)
		if e.Attempt <= 0 || e.Attempt > s.Attempts[e.State] {
			return fmt.Errorf("result for unscheduled %s (W3)", key)
		}
		if _, dup := s.Results[key]; dup {
			return fmt.Errorf("duplicate result for %s (W2)", key)
		}
		if e.Type == EvStepFailed {
			s.Results[key] = stepResult{ErrorType: e.ErrorType, Cause: e.Cause}
			return s.applyStepFailure(e, deref)
		}
		s.Results[key] = stepResult{Succeeded: true}
		// The event carries the next state's (already shaped) document.
		s.Doc, s.DocRef = e.Output, e.OutputRef
		st, ok := s.Spec.States[e.State]
		if !ok {
			return fmt.Errorf("state %q not in snapshot", e.State)
		}
		if st.End {
			s.Current = ""
			s.PendingCompletion = true
			return nil
		}
		return s.advance(st.Next, deref)

	case EvTimerFired:
		s.TimersFired[stepKey(e.State, e.Attempt)] = true
		// A Wait state's pause ends with its timer: advance through Next/End
		// with the document unchanged (a wait is a pure pass-through).
		if s.Current == e.State {
			if st, ok := s.Spec.States[e.State]; ok && st.Type == fv1.WorkflowStateWait {
				s.LastWaitSeq = se.Seq
				if st.End {
					s.Current = ""
					s.PendingCompletion = true
					return nil
				}
				return s.advance(st.Next, deref)
			}
		}
		return nil

	case EvRunSucceeded:
		s.Terminal = fv1.WorkflowRunSucceeded
		s.Output, s.OutputRef = e.Output, e.OutputRef
		return nil
	case EvRunFailed:
		s.Terminal = fv1.WorkflowRunFailed
		s.ErrorType, s.Cause = e.ErrorType, e.Cause
		return nil
	case EvRunCancelled:
		s.Terminal = fv1.WorkflowRunCancelled
		return nil
	case EvRunTimedOut:
		s.Terminal = fv1.WorkflowRunTimedOut
		s.ErrorType = fv1.WorkflowErrTimeout
		return nil
	default:
		return fmt.Errorf("unhandled event type %q", e.Type)
	}
}

// maxMapItems caps Map fan-out (the RFC's "cap ItemsPath length in v1").
const maxMapItems = 100

// applyBranchEvent routes a branch-tagged event into its mini-run, then
// handles region-level consequences: a branch failing terminally is
// fail-fast (workflowbranch.tla) — route the region's Catch on
// Fission.BranchFailed or fail the run.
func (s *RunState) applyBranchEvent(e Event, se statestore.Event, deref derefFn) error {
	if s.BranchRuns == nil {
		return fmt.Errorf("branch %q event without a live parallel region (W8 violated — corrupt stream)", e.Branch)
	}
	// Stale results and timers were filtered by fold. A schedule is a
	// CAS append and must belong to this exact region, even on reentry.
	if e.Region != s.RegionID {
		return fmt.Errorf("branch %q belongs to region %q, current region is %q", e.Branch, e.Region, s.RegionID)
	}
	switch e.Type {
	case EvStepScheduled, EvStepSucceeded, EvStepFailed, EvTimerFired:
	default:
		return fmt.Errorf("unexpected %s for branch %q", e.Type, e.Branch)
	}
	mini, ok := s.BranchRuns[e.Branch]
	if !ok {
		return fmt.Errorf("event for undeclared branch %q", e.Branch)
	}

	// The mini-run applies the event with the SAME machinery (its own
	// current-state assertions, attempts, results, catch routing within the
	// branch); strip the branch/region tags so its bookkeeping is
	// branch-local.
	inner := e
	inner.Branch, inner.Region = "", ""
	if err := mini.apply(inner, se, deref); err != nil {
		return fmt.Errorf("branch %s: %w", e.Branch, err)
	}

	if mini.PendingError != "" {
		next, err := s.failRegion(e.Branch, mini, deref)
		if err != nil || next == "" {
			return err
		}
		return s.advance(next, deref)
	}
	return nil
}

// catchError is the error object a Catch route makes the flowing document
// (or merges at its ResultPath): the Step Functions error shape a catch
// handler reads. Cause is embedded verbatim — it is already JSON, either the
// failing step's cause or the encoded branchErrorCause.
//
// Field order is deliberate. It matches the sorted-key order encoding/json
// used for the map literal this replaced, so the encoded bytes are unchanged:
// the object lands in RunState.Doc/Cause, which are persisted and fed to the
// StepScheduled InputHash, and a reordering would refingerprint documents on
// runs that are already in flight.
type catchError struct {
	Cause     jsontext.Value `json:"cause"`
	ErrorType string         `json:"errorType"`
}

// branchErrorCause is the Cause payload of a Fission.BranchFailed failure: it
// names the branch that failed and carries its own error through. Field order
// is sorted for the same byte-stability reason as catchError.
type branchErrorCause struct {
	Branch    string         `json:"branch"`
	Cause     jsontext.Value `json:"cause"`
	ErrorType string         `json:"errorType"`
}

// failRegion dissolves the live region because branch failed terminally:
// the region fails with Fission.BranchFailed, routable by a Catch on the
// fan-out state. Shared by event-driven fail-fast and seed-time failures (a
// branch whose StartAt resolves straight to a Fail state or an unmatched
// Choice never produces an event, and MUST still route — otherwise decide
// would join a failed region and poison the log against its own fold).
func (s *RunState) failRegion(branch string, mini *RunState, deref derefFn) (string, error) {
	cause, err := json.Marshal(branchErrorCause{
		Branch:    branch,
		Cause:     nonEmpty(mini.Cause),
		ErrorType: mini.PendingError,
	}, docEncOpts)
	if err != nil {
		return "", fmt.Errorf("encoding branch error object: %w", err)
	}
	st := s.Spec.States[s.Current]
	s.BranchRuns, s.RegionID = nil, ""
	if route := matchCatch(st.Catch, fv1.WorkflowErrBranchFailed); route != nil {
		errObject := catchError{Cause: cause, ErrorType: fv1.WorkflowErrBranchFailed}
		next := any(errObject)
		if route.ResultPath != "" {
			doc, derr := s.currentDoc(deref)
			if derr != nil {
				return "", derr
			}
			p, perr := expr.Parse(route.ResultPath)
			if perr == nil {
				next, perr = p.SetResult(doc, errObject)
			}
			if perr != nil {
				s.Current = ""
				s.PendingError = fv1.WorkflowErrInvalidPath
				s.Cause = causeOf(fmt.Errorf("catch resultPath %q: %v", route.ResultPath, perr))
				return "", nil
			}
		}
		errObj, err := json.Marshal(next, docEncOpts)
		if err != nil {
			return "", fmt.Errorf("encoding error object: %w", err)
		}
		s.Doc, s.DocRef = errObj, ""
		return route.Next, nil
	}
	s.Current = ""
	s.PendingError = fv1.WorkflowErrBranchFailed
	s.Cause = cause
	return "", nil
}

// enterRegion initializes the parallel region's mini-runs when advancement
// reaches a Parallel/Map state. Deterministic from the log: branch inputs
// derive from the flowing document (deref'd spill refs are immutable), and
// the region ID from the fold position. Deterministic entry-time failures
// (unshapeable input, non-array items, a branch failing at seed) become
// PendingError/failRegion — NEVER a fold error, which would livelock the
// run with no terminal path (decide would never run again).
// Return a caught seed failure's target to advance so it can detect cycles.
func (s *RunState) enterRegion(name string, st fv1.WorkflowState, doc flowDocument, deref derefFn) (string, error) {
	failEntry := func(cause string) {
		s.Current = ""
		s.PendingError = fv1.WorkflowErrPermanentError
		s.Cause, _ = json.Marshal(cause, docEncOpts)
	}

	regionInput, err := applyInputPath(st, doc.value)
	if err != nil {
		failEntry(fmt.Sprintf("applying inputPath to region input: %v", err))
		return "", nil
	}
	if len(st.Branches) == 0 {
		// Admission-impossible, but snapshots outlive dialects and
		// webhook-bypassed writes exist — a panic here would crash-loop the
		// whole head on every re-fold.
		failEntry(fmt.Sprintf("state %s has no branches", name))
		return "", nil
	}

	type branchSeed struct {
		branch fv1.WorkflowBranch
		input  jsontext.Value
	}
	var seeds []branchSeed
	switch st.Type {
	case fv1.WorkflowStateParallel:
		// Parallel branches share the same immutable encoded input.
		raw, err := json.Marshal(regionInput, docEncOpts)
		if err != nil {
			failEntry(fmt.Sprintf("encoding branch 0 input: %v", err))
			return "", nil
		}
		for _, b := range st.Branches {
			seeds = append(seeds, branchSeed{branch: b, input: raw})
		}
	case fv1.WorkflowStateMap:
		itemsPath, err := expr.Parse(st.ItemsPath)
		if err != nil {
			failEntry(fmt.Sprintf("itemsPath %s does not parse under this dialect: %v", st.ItemsPath, err))
			return "", nil
		}
		items, matched := itemsPath.Get(regionInput)
		arr, ok := items.([]any)
		if !matched || !ok {
			failEntry(fmt.Sprintf("itemsPath %s did not select an array", st.ItemsPath))
			return "", nil
		}
		if len(arr) > maxMapItems {
			failEntry(fmt.Sprintf("map has %d items; at most %d in v1", len(arr), maxMapItems))
			return "", nil
		}
		for i, item := range arr {
			raw, err := json.Marshal(item, docEncOpts)
			if err != nil {
				failEntry(fmt.Sprintf("encoding branch %d input: %v", i, err))
				return "", nil
			}
			seeds = append(seeds, branchSeed{branch: st.Branches[0], input: raw})
		}
	}

	s.Current = name
	// The region ID must be deterministic across replays: LastSeq is the seq
	// of the previous applied event at this exact fold position.
	s.RegionID = fmt.Sprintf("%s@%d", name, s.LastSeq)
	s.BranchRuns = make(map[string]*RunState, len(seeds))
	for i, seed := range seeds {
		mini := newRunState()
		mini.Spec = &fv1.WorkflowSpec{
			StartAt: seed.branch.StartAt,
			States:  seed.branch.StatesAsWorkflow(),
			// The workflow-level retry default reaches branch tasks
			// (retryPolicy falls back to Spec.DefaultRetry).
			DefaultRetry: s.Spec.DefaultRetry,
		}
		mini.Doc = seed.input
		if err := mini.advance(seed.branch.StartAt, deref); err != nil {
			return "", fmt.Errorf("branch %d: %w", i, err)
		}
		// A Fail or an unmatched Choice can terminate a branch at entry.
		// No event orders simultaneous failures. Use the first failing
		// branch in declaration or item order so every replay agrees on
		// the cause, including the document passed to a Catch route.
		key := strconv.Itoa(i)
		if mini.PendingError != "" {
			return s.failRegion(key, mini, deref)
		}
		s.BranchRuns[key] = mini
	}
	return "", nil
}

// applyStepFailure routes a recorded failure — all deterministic from the
// log (policy, attempt, class), so routing lives in the fold, not decide.
// Retryable with budget left: stay on the state (decide arms the timer and
// reschedules). Otherwise: the first matching Catch route advances with the
// error object as the flowing document, or the failure goes run-level.
func (s *RunState) applyStepFailure(e Event, deref derefFn) error {
	if s.shouldRetry(e.State, e.Attempt, e.ErrorType) {
		return nil
	}
	st := s.Spec.States[e.State]
	if route := matchCatch(st.Catch, e.ErrorType); route != nil {
		errObject := catchError{Cause: nonEmpty(e.Cause), ErrorType: e.ErrorType}
		next := any(errObject)
		if route.ResultPath != "" {
			// Merge the error into the flowing document so the catch target
			// keeps the business data; replacement is the SF-parity default.
			doc, err := s.currentDoc(deref)
			if err != nil {
				return err
			}
			p, err := expr.Parse(route.ResultPath)
			if err == nil {
				next, err = p.SetResult(doc, errObject)
			}
			if err != nil {
				// Admission validates the path; an unwritable one here (e.g.
				// setting under a scalar) is as permanent as a Fail state.
				s.Current = ""
				s.PendingError = fv1.WorkflowErrInvalidPath
				s.Cause = causeOf(fmt.Errorf("catch resultPath %q: %v", route.ResultPath, err))
				return nil
			}
		}
		raw, err := json.Marshal(next, docEncOpts)
		if err != nil {
			return fmt.Errorf("encoding error object: %w", err)
		}
		s.Doc, s.DocRef = raw, ""
		return s.advance(route.Next, deref)
	}
	s.Current = ""
	s.PendingError = e.ErrorType
	s.Cause = e.Cause
	return nil
}

// shouldRetry keeps failure routing and timer decisions consistent even
// when a Catch path returns to a state that has a recorded failure.
func (s *RunState) shouldRetry(state string, attempt int32, errorType string) bool {
	return isRetryable(errorType) && int(attempt) < s.maxAttempts(state)
}

// isRetryable: only transport-class failures retry; permanent classes and
// function-typed errors (the author's own vocabulary) go straight to Catch.
func isRetryable(errorType string) bool {
	return errorType == fv1.WorkflowErrFunctionError || errorType == fv1.WorkflowErrTimeout
}

// maxAttempts resolves the state's attempt budget; no declared policy means
// one attempt (Step Functions parity: no retry unless asked for).
func (s *RunState) maxAttempts(state string) int {
	p := s.retryPolicy(state)
	if p.MaxAttempts == nil {
		return 1
	}
	return *p.MaxAttempts
}

// matchCatch returns the first route matching the error type (exact match
// first-wins in declaration order; Fission.All matches anything).
func matchCatch(routes []fv1.WorkflowCatchRoute, errorType string) *fv1.WorkflowCatchRoute {
	for i, r := range routes {
		if r.ErrorType == errorType || r.ErrorType == fv1.WorkflowErrAll {
			return &routes[i]
		}
	}
	return nil
}

func nonEmpty(raw jsontext.Value) jsontext.Value {
	if len(raw) == 0 {
		return jsontext.Value("null")
	}
	return raw
}

// advance moves Current to the named state, resolving consecutive Choice
// states against the flowing document (Choice states never append events —
// they are fold-internal, matching the TLA task-step model). It stops at a
// Task (awaiting schedule), flags completion at Succeed, and flags a
// pending error at Fail or an unmatched Choice.
func (s *RunState) advance(to string, deref derefFn) error {
	raw, err := s.documentBytes(deref)
	if err != nil {
		return err
	}
	doc, err := decodeDocument(raw)
	if err != nil {
		return err
	}
	// Choice and caught branch-entry failures can revisit a state
	// without a log event. On the same document their decisions repeat
	// forever. Scope visits to this advance so a later event starts fresh.
	type visit struct {
		state string
		input [sha256.Size]byte
	}
	seen := make(map[visit]struct{})
	var input [sha256.Size]byte
	for {
		st, ok := s.Spec.States[to]
		if !ok {
			return fmt.Errorf("advance: state %q not in snapshot", to)
		}
		switch st.Type {
		case fv1.WorkflowStateChoice, fv1.WorkflowStateParallel, fv1.WorkflowStateMap:
			if len(seen) == 0 {
				input = sha256.Sum256(doc.raw)
			}
			key := visit{state: to, input: input}
			if _, repeated := seen[key]; repeated {
				s.Current = ""
				s.PendingError = fv1.WorkflowErrPermanentError
				s.Cause = causeOf(fmt.Errorf("workflow cycle at state %q without a change in input", to))
				return nil
			}
			seen[key] = struct{}{}
		}
		switch st.Type {
		case fv1.WorkflowStateTask, fv1.WorkflowStateWait:
			s.Current = to
			return nil
		case fv1.WorkflowStateParallel, fv1.WorkflowStateMap:
			next, err := s.enterRegion(to, st, doc, deref)
			if err != nil || next == "" {
				return err
			}
			// A Catch route replaces or merges the input before advancing.
			doc, err = decodeDocument(s.Doc)
			if err != nil {
				return err
			}
			input = sha256.Sum256(doc.raw)
			to = next
		case fv1.WorkflowStateSucceed:
			s.Current = ""
			s.PendingCompletion = true
			return nil
		case fv1.WorkflowStateFail:
			s.Current = ""
			s.PendingError = fv1.WorkflowErrFailed
			return nil
		case fv1.WorkflowStateChoice:
			next, matched := evalChoice(st, doc.value)
			if !matched {
				s.Current = ""
				s.PendingError = fv1.WorkflowErrNoChoiceMatched
				return nil
			}
			to = next
		default:
			return fmt.Errorf("advance: unsupported state type %q", st.Type)
		}
	}
}

// currentDoc decodes the flowing document, dereferencing a spill if needed.
func (s *RunState) currentDoc(deref derefFn) (any, error) {
	raw, err := s.documentBytes(deref)
	if err != nil {
		return nil, err
	}
	doc, err := decodeDocument(raw)
	return doc.value, err
}

func (s *RunState) documentBytes(deref derefFn) (jsontext.Value, error) {
	if s.DocRef == "" {
		return s.Doc, nil
	}
	if deref == nil {
		return nil, fmt.Errorf("document %q is spilled but no deref is available", s.DocRef)
	}
	raw, err := deref(s.DocRef)
	if err != nil {
		return nil, fmt.Errorf("dereferencing %q: %w", s.DocRef, err)
	}
	return raw, nil
}

// Keep the encoded bytes used for cycle detection with the JSON tree
// used for path evaluation. A Catch transition replaces both together.
type flowDocument struct {
	raw   jsontext.Value
	value any
}

func decodeDocument(raw jsontext.Value) (flowDocument, error) {
	if len(raw) == 0 {
		return flowDocument{}, nil
	}
	var doc any
	if err := json.Unmarshal(raw, &doc, docDecOpts); err != nil {
		return flowDocument{}, fmt.Errorf("decoding flowing document: %w", err)
	}
	return flowDocument{raw: raw, value: doc}, nil
}

// retryPolicy resolves the effective policy for a state (state override,
// then workflow default, then no retries — Step Functions parity).
func (s *RunState) retryPolicy(state string) fv1.RetryPolicy {
	st := s.Spec.States[state]
	if st.Retry != nil {
		return *st.Retry
	}
	if s.Spec.DefaultRetry != nil {
		return *s.Spec.DefaultRetry
	}
	return fv1.RetryPolicy{}
}

func (s *RunState) pushRecent(e Event, se statestore.Event) {
	s.Recent = append(s.Recent, fv1.WorkflowRunEventSummary{
		Seq:     se.Seq,
		Type:    string(e.Type),
		State:   e.State,
		Attempt: e.Attempt,
		At:      metav1.Time{Time: se.At},
		Note:    e.ErrorType,
	})
	if len(s.Recent) > maxRecentEvents {
		s.Recent = s.Recent[len(s.Recent)-maxRecentEvents:]
	}
}
