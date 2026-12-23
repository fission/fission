// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"

	"github.com/go-logr/logr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/statestore"
)

// spillThreshold is the inline step-I/O cap; larger documents live in the
// run's KV "io" keyspace and events carry the ref, keeping the log lean.
const spillThreshold = 64 * 1024

func ioScope(namespace, runName string) statestore.Scope {
	return statestore.Scope{
		Namespace: namespace,
		Owner:     "workflowrun/" + runName,
		Keyspace:  "io",
	}
}

func checkpointScope(namespace, runName string) statestore.Scope {
	return statestore.Scope{
		Namespace: namespace,
		Owner:     "workflowrun/" + runName,
		Keyspace:  "checkpoint",
	}
}

// Keep the name-based scope and opaque event references readable by older
// clients. Separate generations inside the scope so a delayed finalizer
// can remove only its own new-format keys.
func runKeyPrefix(uid string) string {
	return "uid/" + uid + "/"
}

type runWriter struct {
	kv     statestore.KVStore
	el     statestore.EventLog
	logger logr.Logger
}

// Every spill and checkpoint follows RunStarted. Cleanup trims the stream
// before listing keys, so either its scan sees this write or our read sees
// the trim. A read error proves nothing: keep the bytes, since another
// worker may already have committed the same content hash.
func (w runWriter) set(ctx context.Context, scope statestore.Scope, uid, key string, data []byte) error {
	key = runKeyPrefix(uid) + key
	if err := w.kv.Set(ctx, scope, key, data, statestore.SetOptions{}); err != nil {
		return err
	}
	first, err := w.el.Read(ctx, streamNameForUID(uid), 0, 1)
	if err != nil {
		w.logger.Error(err, "checking for workflow cleanup after write", "uid", uid, "keyspace", scope.Keyspace)
	} else if len(first) == 0 {
		if err := w.kv.Delete(ctx, scope, key, 0); err != nil && !errors.Is(err, statestore.ErrNotFound) {
			w.logger.Error(err, "removing late workflow write", "uid", uid, "keyspace", scope.Keyspace)
		}
	}
	return nil
}

// Workers spill before the log accepts one result. Key by content so a
// losing worker or a later visit cannot change bytes referenced by history.
// Run cleanup reclaims unreferenced writes along with accepted results.
func (w runWriter) spill(ctx context.Context, namespace, runName, uid string, doc jsontext.Value) (string, error) {
	key := fmt.Sprintf("sha256/%x", sha256.Sum256(doc))
	if err := w.set(ctx, ioScope(namespace, runName), uid, key, doc); err != nil {
		return "", fmt.Errorf("spilling %s: %w", key, err)
	}
	return runKeyPrefix(uid) + key, nil
}

// A pass-through workflow can finish with a large input or Catch
// document that never went through a task worker or a parallel join.
func (e *Engine) successEvent(ctx context.Context, run *fv1.WorkflowRun, output jsontext.Value, ref string) (Event, error) {
	if ref != "" {
		return Event{Type: EvRunSucceeded, OutputRef: ref}, nil
	}
	if len(output) <= spillThreshold {
		return Event{Type: EvRunSucceeded, Output: output}, nil
	}
	key, err := runWriter{e.kv, e.el, e.logger}.spill(ctx, run.Namespace, run.Name, string(run.UID), output)
	if err != nil {
		return Event{}, err
	}
	return Event{Type: EvRunSucceeded, OutputRef: key}, nil
}

// derefFor builds the fold's spill resolver for one run.
func (e *Engine) derefFor(run *fv1.WorkflowRun) derefFn {
	return func(ref string) (jsontext.Value, error) {
		v, err := e.kv.Get(context.Background(), ioScope(run.Namespace, run.Name), ref)
		if err != nil {
			return nil, fmt.Errorf("dereferencing spilled document %q: %w", ref, err)
		}
		return v.Data, nil
	}
}

// checkpointDoc binds a checkpoint to the run's UID: the checkpoint scope is
// keyed by name, so a delete-and-recreate under the same name would
// otherwise resurrect the OLD run's fold and livelock the engine (its
// LastSeq sits past the new, empty stream's head forever).
type checkpointDoc struct {
	UID   string    `json:"uid"`
	State *RunState `json:"state"`
}

// loadCheckpoint restores the fold checkpoint; absence, a decode failure
// (incompatible upgrade), or a UID mismatch (recreated run) all just mean
// folding from the start. Runs with only the old unprefixed checkpoint
// rebuild it from the durable event log on upgrade.
func (e *Engine) loadCheckpoint(ctx context.Context, run *fv1.WorkflowRun) (*RunState, error) {
	v, err := e.kv.Get(ctx, checkpointScope(run.Namespace, run.Name), runKeyPrefix(string(run.UID))+"state")
	if err != nil {
		if errors.Is(err, statestore.ErrNotFound) {
			return newRunState(), nil
		}
		return nil, fmt.Errorf("loading checkpoint: %w", err)
	}
	var doc checkpointDoc
	if jsonErr := json.Unmarshal(v.Data, &doc, docDecOpts); jsonErr != nil || doc.State == nil {
		e.logger.V(1).Info("discarding undecodable checkpoint (re-folding from scratch)", "run", run.Name, "error", jsonErr)
		return newRunState(), nil
	}
	if doc.UID != string(run.UID) {
		e.logger.Info("discarding checkpoint from a previous run with the same name", "run", run.Name)
		return newRunState(), nil
	}
	// A pre-upgrade checkpoint may have recorded a fired Wait without
	// its sequence. Replay the durable log to recover the same queue key
	// that a controller without this checkpoint would choose.
	if doc.State.missingWaitSequence() {
		return newRunState(), nil
	}
	// The JSON round trip nils out empty maps (omitempty); folding into a
	// nil map panics, and an unrecovered panic here crash-loops the head on
	// the same checkpoint forever.
	doc.State.normalize()
	return doc.State, nil
}

func (s *RunState) missingWaitSequence() bool {
	if s.LastWaitSeq == 0 && len(s.TimersFired) != 0 && s.Spec != nil {
		for name, st := range s.Spec.States {
			if st.Type == fv1.WorkflowStateWait && s.TimersFired[stepKey(name, waitAttempt)] {
				return true
			}
		}
	}
	for _, branch := range s.BranchRuns {
		if branch.missingWaitSequence() {
			return true
		}
	}
	return false
}

// saveCheckpoint is opportunistic: only every checkpointEvery events, and a
// failure is logged, never surfaced — checkpoints trade re-fold time, not
// correctness.
func (e *Engine) saveCheckpoint(ctx context.Context, run *fv1.WorkflowRun, s *RunState) {
	if s.LastSeq == 0 || s.LastSeq%checkpointEvery != 0 {
		return
	}
	data, err := json.Marshal(checkpointDoc{UID: string(run.UID), State: s}, docEncOpts)
	if err != nil {
		e.logger.Error(err, "encoding checkpoint", "run", run.Name)
		return
	}
	w := runWriter{e.kv, e.el, e.logger}
	if err := w.set(ctx, checkpointScope(run.Namespace, run.Name), string(run.UID), "state", data); err != nil {
		e.logger.V(1).Info("checkpoint write failed (harmless)", "run", run.Name, "error", err)
	}
}
