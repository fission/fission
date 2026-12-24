// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package healthcheck

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestCheckKubeVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ major, minor, problem string }{
		{"1", "33", "1.34.0 or more recent"},
		{"1", "33+", "1.34.0 or more recent"},
		{"1", "34", ""},
		{"1", "34+", ""},
		{"1", "37", ""},
		{"bad", "34", "invalid Kubernetes major"},
		{"1", "34bad", "invalid Kubernetes minor"},
	} {
		t.Run(tc.major+"."+tc.minor, func(t *testing.T) {
			t.Parallel()
			c := fake.NewClientset()
			discovery, ok := c.Discovery().(*fakediscovery.FakeDiscovery)
			require.True(t, ok)
			discovery.FakedServerVersion = &version.Info{Major: tc.major, Minor: tc.minor}
			hc := HealthChecker{kubeAPI: c}
			err := hc.CheckKubeVersion()
			if tc.problem != "" {
				assert.ErrorContains(t, err, tc.problem)
				return
			}
			assert.NoError(t, err)
		})
	}
}
