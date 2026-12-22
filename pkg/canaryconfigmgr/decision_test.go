// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package canaryconfigmgr

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

// changeDuringQuery puts an intervening write between the initial read and
// the canary decision, without depending on scheduling or wall time.
type changeDuringQuery func() float64

func (change changeDuringQuery) GetFunctionFailurePercentage(context.Context, failureQuery) (float64, error) {
	return change(), nil
}

func TestCanaryChangedTrigger(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace bool
		rate    float64
	}{
		{"replacement during promotion", true, 0},
		{"edit during rollback", false, 80},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			tr, cfg := canaryFixtures(map[string]int{"old": 20, "new": 80}, 30)
			tr.UID = "first"
			tr.Generation = 1
			mgr, _, c := newTestEnv(nil, tr, cfg)
			next := map[string]int{"old": 60, "new": 40}
			mgr.promClient = changeDuringQuery(func() float64 {
				live := getTrigger(t, c)
				live.Spec.FunctionReference.FunctionWeights = next
				if tc.replace {
					require.NoError(t, c.Delete(ctx, live))
					live.ResourceVersion = ""
					live.UID = "second"
					require.NoError(t, c.Create(ctx, live))
				} else {
					live.Generation++
					require.NoError(t, c.Update(ctx, live))
				}
				return tc.rate
			})
			out, err := mgr.step(ctx, cfg)
			assert.True(t, err != nil || out.requeue)
			assert.Empty(t, out.terminalStatus)
			assert.Equal(t, next, getTrigger(t, c).Spec.FunctionReference.FunctionWeights)
		})
	}
}

func TestCanaryChangedAlias(t *testing.T) {
	for _, mutation := range []string{"managed", "replaced", "retargeted trigger", "aborted rollout", "metadata only"} {
		t.Run(mutation, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			tr, cfg, alias, old, next := aliasCanaryFixtures(30, 10)
			alias.UID = "first"
			alias.Spec.Weight = new(20)
			alias.Spec.SecondaryVersion = next.Name
			mgr, _, c := newTestEnv(nil, tr, cfg, alias, old, next)
			mgr.promClient = changeDuringQuery(func() float64 {
				live := getAliasByName(t, c, alias.Name)
				switch mutation {
				case "managed":
					live.Annotations = map[string]string{fv1.SpecDeploymentUIDAnnotation: ""}
					require.NoError(t, c.Update(ctx, live))
				case "replaced":
					require.NoError(t, c.Delete(ctx, live))
					live.ResourceVersion = ""
					live.UID = "second"
					require.NoError(t, c.Create(ctx, live))
				case "retargeted trigger":
					trigger := getTrigger(t, c)
					trigger.Generation++
					trigger.Spec.FunctionReference.Alias = "other"
					require.NoError(t, c.Update(ctx, trigger))
				case "aborted rollout":
					cc := getConfig(t, c)
					cc.Status.Status = fv1.CanaryConfigStatusAborted
					require.NoError(t, c.Status().Update(ctx, cc))
				case "metadata only":
					live.Labels = map[string]string{"keep": "yes"}
					require.NoError(t, c.Update(ctx, live))
				}
				return 0
			})
			out, err := mgr.step(ctx, cfg)
			require.NoError(t, err)
			got := getAliasByName(t, c, alias.Name)
			if mutation == "metadata only" {
				assert.Equal(t, next.Name, got.Spec.Version)
				assert.Equal(t, "yes", got.Labels["keep"])
				assert.Equal(t, fv1.CanaryConfigStatusSucceeded, out.terminalStatus)
				return
			}
			assert.Equal(t, alias.Spec, got.Spec)
			assert.Empty(t, out.terminalStatus)
			assert.True(t, out.requeue)
		})
	}
}

func TestCanaryLateStatus(t *testing.T) {
	for _, change := range []string{"recreated", "aborted", "edited"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			_, cfg := canaryFixtures(nil, 10)
			cfg.UID = "first"
			_, r, c := newTestEnv(nil, cfg)
			observed := getConfig(t, c)
			live := observed.DeepCopy()
			ctx := t.Context()
			switch change {
			case "recreated":
				require.NoError(t, c.Delete(ctx, live))
				live.ResourceVersion = ""
				live.UID = "second"
				require.NoError(t, c.Create(ctx, live))
			case "aborted":
				live.Status.Status = fv1.CanaryConfigStatusAborted
				require.NoError(t, c.Status().Update(ctx, live))
			case "edited":
				live.Generation++
				live.Spec.WeightIncrement++
				require.NoError(t, c.Update(ctx, live))
			}
			before := getConfig(t, c)
			require.Error(t, r.writeStatus(ctx, observed, fv1.CanaryConfigStatusSucceeded, ""))
			assert.Equal(t, before.Status, getConfig(t, c).Status)
		})
	}
}

func TestCanaryStatusConflict(t *testing.T) {
	for _, abort := range []bool{true, false} {
		name := "metadata update"
		if abort {
			name = "abort"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, cfg := canaryFixtures(nil, 10)
			_, r, c := newTestEnv(nil, cfg)
			observed := getConfig(t, c)
			attempts := 0
			r.client = interceptor.NewClient(c, interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, cl client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					attempts++
					if attempts == 1 {
						live := getConfig(t, c)
						if abort {
							live.Status.Status = fv1.CanaryConfigStatusAborted
							require.NoError(t, c.Status().Update(ctx, live))
						} else {
							live.Labels = map[string]string{"keep": "yes"}
							require.NoError(t, c.Update(ctx, live))
						}
					}
					return cl.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			})
			err := r.writeStatus(t.Context(), observed, fv1.CanaryConfigStatusSucceeded, "")
			got := getConfig(t, c)
			if abort {
				require.Error(t, err)
				assert.Equal(t, 1, attempts)
				assert.Equal(t, fv1.CanaryConfigStatusAborted, got.Status.Status)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 2, attempts)
			assert.Equal(t, "yes", got.Labels["keep"])
			assert.Equal(t, fv1.CanaryConfigStatusSucceeded, got.Status.Status)
		})
	}
}

func TestAliasResultAfterStatusFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rate float64
		want string
	}{
		{"promotion", 0, fv1.CanaryConfigStatusSucceeded},
		{"rollback", 80, fv1.CanaryConfigStatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tr, cfg, alias, old, next := aliasCanaryFixtures(50, 10)
			tr.UID, cfg.UID, alias.UID = "trigger", "rollout", "alias"
			tr.Generation = 1
			alias.Spec.Weight = new(50)
			alias.Spec.SecondaryVersion = next.Name
			prom := &fakeFailureClient{pct: tc.rate}
			_, r, c := newTestEnv(prom, tr, cfg, alias, old, next)
			r.client = interceptor.NewClient(c, interceptor.Funcs{
				SubResourcePatch: func(context.Context, client.Client, string, client.Object, client.Patch, ...client.SubResourcePatchOption) error {
					return context.DeadlineExceeded
				},
			})
			_, err := reconcileCC(t, r)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Equal(t, fv1.CanaryConfigStatusPending, getConfig(t, c).Status.Status)
			committed := getAliasByName(t, c, alias.Name)
			require.Nil(t, committed.Spec.Weight)
			// The fake client does not increment generation on spec updates.
			committed.Generation++
			_, retry, store := newTestEnv(prom, tr, getConfig(t, c), committed, old, next)
			result, err := reconcileCC(t, retry)
			require.NoError(t, err)
			assert.Zero(t, result.RequeueAfter)
			assert.Equal(t, tc.want, getConfig(t, store).Status.Status)
			assert.Equal(t, committed.Spec, getAliasByName(t, store, alias.Name).Spec)
			assert.Len(t, prom.calls, 1)
		})
	}
}

func TestAliasResultIdentity(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"new rollout", "edited rollout", "new trigger", "edited trigger", "new alias", "edited alias", "weighted", "managed", "unrecorded"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			tr, cfg, alias, _, next := aliasCanaryFixtures(50, 10)
			tr.UID, cfg.UID, alias.UID = "trigger", "rollout", "alias"
			tr.Generation = 1
			alias.Spec.Version = next.Name
			alias.Annotations = map[string]string{aliasResultAnnotation: aliasResultKey(cfg, tr, alias, alias.Generation)}
			require.Equal(t, fv1.CanaryConfigStatusSucceeded, committedAliasResult(cfg, tr, alias))
			switch change {
			case "new rollout":
				cfg.UID = "replacement"
			case "edited rollout":
				cfg.Generation++
			case "new trigger":
				tr.UID = "replacement"
			case "edited trigger":
				tr.Generation++
			case "new alias":
				alias.UID = "replacement"
			case "edited alias":
				alias.Generation++
			case "weighted":
				alias.Spec.Weight = new(50)
			case "managed":
				alias.Annotations[fv1.SpecDeploymentUIDAnnotation] = ""
			case "unrecorded":
				alias.Annotations = nil
			}
			assert.Empty(t, committedAliasResult(cfg, tr, alias))
		})
	}
}
