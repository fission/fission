// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package canaryconfigmgr

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

func TestCanaryWindow(t *testing.T) {
	for _, tc := range []struct {
		name string
		rate float64
		want string
	}{
		{"just over", 10.5, fv1.CanaryConfigStatusFailed},
		{"equal", 10, fv1.CanaryConfigStatusSucceeded},
		{"invalid", math.NaN(), ""},
		{"counter reset", -2, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tr, cfg := canaryFixtures(map[string]int{"old": 20, "new": 80}, 30)
			mgr, _, c := newTestEnv(&fakeFailureClient{pct: tc.rate}, tr, cfg)
			out, err := mgr.step(t.Context(), cfg)
			require.NoError(t, err)
			assert.Equal(t, tc.want, out.terminalStatus)
			if tc.want == "" {
				assert.True(t, out.requeue)
				assert.Equal(t, 80, getTrigger(t, c).Spec.FunctionReference.FunctionWeights["new"])
			}

			at, ac, a, v1, v2 := aliasCanaryFixtures(30, 10)
			a.Spec.Weight = new(20)
			a.Spec.SecondaryVersion = v2.Name
			am, _, aliases := newTestEnv(&fakeFailureClient{pct: tc.rate}, at, ac, a, v1, v2)
			out, err = am.step(t.Context(), ac)
			require.NoError(t, err)
			assert.Equal(t, tc.want, out.terminalStatus)
			if tc.want == "" {
				assert.True(t, out.requeue)
				assert.Equal(t, a.Spec, getAliasByName(t, aliases, a.Name).Spec)
			}
		})
	}
}

func TestCanaryLargeIncrement(t *testing.T) {
	t.Parallel()
	tr, cfg := canaryFixtures(map[string]int{"old": 50, "new": 50}, math.MaxInt)
	mgr, _, c := newTestEnv(&fakeFailureClient{pct: 1}, tr, cfg)
	out, err := mgr.step(t.Context(), cfg)
	require.NoError(t, err)
	assert.Equal(t, fv1.CanaryConfigStatusSucceeded, out.terminalStatus)
	assert.Equal(t, map[string]int{"old": 0, "new": 100}, getTrigger(t, c).Spec.FunctionReference.FunctionWeights)
}
