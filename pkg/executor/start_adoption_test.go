// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package executor

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/executortype"
)

type adoptionExecutor struct {
	executortype.ExecutorType
	adopt   func()
	err     error
	cleaned bool
}

func (a *adoptionExecutor) AdoptExistingResources(context.Context) error {
	if a.adopt != nil {
		a.adopt()
	}
	return a.err
}
func (a *adoptionExecutor) CleanupOldExecutorObjects(context.Context) { a.cleaned = true }

func TestCanceledAdoptionSkipsCleanup(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		et := &adoptionExecutor{adopt: cancel}
		runAdoptCleanup(ctx, logr.Discard(), map[fv1.ExecutorType]executortype.ExecutorType{fv1.ExecutorTypePoolmgr: et}, true)
		synctest.Wait()
		assert.False(t, et.cleaned, "leadership ended during adoption")
	})
}

func TestExecutorStartupCancellation(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"before sync", "during sync", "after sync"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				api := &Executor{}
				calls := 0
				c := executorControllers{api: api, logger: logr.Discard(), waitForSync: func(context.Context) bool {
					calls++
					if scenario == "during sync" {
						cancel()
					}
					return true
				}}
				if scenario == "before sync" {
					cancel()
				}
				done := make(chan error, 1)
				go func() { done <- c.Start(ctx) }()
				synctest.Wait()
				if scenario == "after sync" {
					assert.True(t, api.isLeader.Load())
					assert.True(t, api.cachesSynced.Load())
					cancel()
				}
				require.NoError(t, <-done)
				synctest.Wait()
				if scenario == "before sync" {
					assert.Zero(t, calls)
				}
				assert.False(t, api.isLeader.Load())
				assert.False(t, api.cachesSynced.Load(), "shutdown must revoke readiness")
			})
		})
	}
}

func TestIncompleteAdoption(t *testing.T) {
	t.Parallel()
	for name, adopt := range map[string]bool{"enabled": true, "disabled": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			incomplete := &adoptionExecutor{err: context.DeadlineExceeded}
			complete := &adoptionExecutor{}
			runAdoptCleanup(t.Context(), logr.Discard(), map[fv1.ExecutorType]executortype.ExecutorType{
				fv1.ExecutorTypeNewdeploy: incomplete,
				fv1.ExecutorTypeContainer: complete,
			}, adopt)
			assert.Equal(t, !adopt, incomplete.cleaned)
			assert.True(t, complete.cleaned)
		})
	}
}
