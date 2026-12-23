// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package helm

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// TestExecutorRolloutPosture pins the two chart defaults that make poolmgr's
// warm pods survive a helm upgrade (RFC-0028 mechanism A and C):
//
//   - overlap-free rollout (maxSurge 0 / maxUnavailable 1) — the executor is
//     a single-writer control plane keyed on its instance ID; the k8s default
//     surges a SECOND executor with a different ID and no leader election,
//     and the incoming one's cleanup deletes the objects the outgoing one is
//     still stamping. Expressed within RollingUpdate, NOT type Recreate: a
//     live Deployment carries a defaulted rollingUpdate block, and the API
//     forbids it alongside Recreate — flipping the type fails every real
//     helm upgrade ("spec.strategy.rollingUpdate: Forbidden", found the hard
//     way by the upgrade gate).
//   - adoptExistingResources — with adoption off, startup cleanup deletes
//     every pod whose instance annotation belongs to the previous executor,
//     which is exactly the specialized warm pods and only them.
func TestExecutorRolloutPosture(t *testing.T) {
	executor := func(docs manifests) *appsv1.Deployment {
		return deployment(t, docs, "executor")
	}

	t.Run("defaults: overlap-free rollout + adoption on", func(t *testing.T) {
		docs := render(t)
		d := executor(docs)

		strategy := d.Spec.Strategy
		assert.Equal(t, appsv1.RollingUpdateDeploymentStrategyType, strategy.Type,
			"the type must stay RollingUpdate — flipping to Recreate fails API validation against every live install")
		require.NotNil(t, strategy.RollingUpdate)
		assert.Equal(t, intstr.FromInt32(0), *strategy.RollingUpdate.MaxSurge,
			"maxSurge 0 is the single-writer guarantee: never two executors at once")
		assert.Equal(t, intstr.FromInt32(1), *strategy.RollingUpdate.MaxUnavailable,
			"maxUnavailable 1 lets the old pod die before the new one starts")

		env := containerEnv(t, d)
		assert.Equal(t, "true", env["ADOPT_EXISTING_RESOURCES"],
			"adoption must default on, or every executor restart deletes the specialized warm pods")
	})

	t.Run("overrides that DIFFER from the defaults are honored", func(t *testing.T) {
		// A --set restating a default pins nothing. Render the documented HA
		// posture (surge with a standby) and the adoption opt-out.
		docs := render(t,
			"--set", "executor.adoptExistingResources=false",
			"--set", "executor.strategy.rollingUpdate.maxSurge=1",
			"--set", "executor.strategy.rollingUpdate.maxUnavailable=0")
		d := executor(docs)

		ru := d.Spec.Strategy.RollingUpdate
		require.NotNil(t, ru)
		assert.Equal(t, intstr.FromInt32(1), *ru.MaxSurge, "the HA surge escape hatch must stay open")
		assert.Equal(t, intstr.FromInt32(0), *ru.MaxUnavailable)

		env := containerEnv(t, d)
		assert.Equal(t, "false", env["ADOPT_EXISTING_RESOURCES"])
	})

	// The opt-out RELEASES.md advertises must render a VALID Deployment: the
	// API rejects a rollingUpdate block alongside Recreate, and helm --set
	// MERGES into the default's rollingUpdate — the template must drop the
	// block when the type is Recreate, or the opt-out is a hard upgrade
	// failure (the exact trap the upgrade gate caught when Recreate was
	// briefly the default).
	t.Run("Recreate opt-out renders a valid strategy", func(t *testing.T) {
		d := executor(render(t, "--set", "executor.strategy.type=Recreate"))
		assert.Equal(t, appsv1.RecreateDeploymentStrategyType, d.Spec.Strategy.Type)
		assert.Nil(t, d.Spec.Strategy.RollingUpdate,
			"Recreate + rollingUpdate is rejected by the API server")
	})

	// Clearing the strategy entirely must also work (k8s default applies).
	t.Run("null strategy renders no strategy block", func(t *testing.T) {
		d := executor(render(t, "--set", "executor.strategy=null"))
		assert.Equal(t, appsv1.DeploymentStrategy{}, d.Spec.Strategy,
			"a nulled strategy must fall back to the Kubernetes default")
	})
}

func TestExecutorLeaderElection(t *testing.T) {
	t.Parallel()
	t.Run("single replica", func(t *testing.T) {
		t.Parallel()
		docs := render(t)
		assert.Equal(t, "false", containerEnv(t, deployment(t, docs, "executor"))["LEADER_ELECTION_ENABLED"])
		assert.Nil(t, docs.find("EndpointSlice", "executor-leader-ipv4"))
		assert.Equal(t, "/readyz", deployment(t, docs, "executor").Spec.Template.Spec.Containers[0].ReadinessProbe.HTTPGet.Path)
		assert.Equal(t, map[string]string{"svc": "executor"}, findAs[corev1.Service](t, docs, "Service", "executor").Spec.Selector)
		assert.Nil(t, docs.find("Role", "fission-executor-election"))
		assert.Nil(t, docs.find("RoleBinding", "fission-executor-election"))
	})
	t.Run("multiple writers rejected", func(t *testing.T) {
		t.Parallel()
		_, err := renderErr(t, "--set", "executor.replicas=2")
		require.ErrorContains(t, err, "executor.leaderElection.enabled=true")
	})
	t.Run("lease follows the control plane", func(t *testing.T) {
		t.Parallel()
		docs := render(t, "--set", "executor.replicas=2", "--set", "executor.leaderElection.enabled=true", "--set", "defaultNamespace=workloads")
		dep := deployment(t, docs, "executor")
		require.Equal(t, int32(2), *dep.Spec.Replicas)
		require.Equal(t, "true", containerEnv(t, dep)["LEADER_ELECTION_ENABLED"])
		assert.Equal(t, "/replica-readyz", dep.Spec.Template.Spec.Containers[0].ReadinessProbe.HTTPGet.Path)
		svc := findAs[corev1.Service](t, docs, "Service", "executor")
		require.NotEmpty(t, svc.Spec.Selector["fission.io/executor-routing"])
		assert.NotContains(t, dep.Spec.Template.Labels, "fission.io/executor-routing")
		for suffix, family := range map[string]discoveryv1.AddressType{"ipv4": discoveryv1.AddressTypeIPv4, "ipv6": discoveryv1.AddressTypeIPv6} {
			slice := findAs[discoveryv1.EndpointSlice](t, docs, "EndpointSlice", "executor-leader-"+suffix)
			assert.Equal(t, family, slice.AddressType)
			assert.Equal(t, svc.Name, slice.Labels[discoveryv1.LabelServiceName])
			assert.Equal(t, "executor.fission.io", slice.Labels[discoveryv1.LabelManagedBy])
			require.Len(t, slice.Ports, 1)
			assert.Equal(t, svc.Spec.Ports[0].TargetPort.IntVal, *slice.Ports[0].Port)
			assert.Empty(t, slice.Endpoints)
		}
		role := findAs[rbacv1.Role](t, docs, "Role", "fission-executor-election")
		require.Equal(t, "fission", role.Namespace)
		binding := findAs[rbacv1.RoleBinding](t, docs, "RoleBinding", role.Name)
		assert.Equal(t, role.Namespace, binding.Namespace)
		assert.Equal(t, rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: role.Name}, binding.RoleRef)
		assert.Equal(t, []rbacv1.Subject{{Kind: "ServiceAccount", Name: dep.Spec.Template.Spec.ServiceAccountName, Namespace: role.Namespace}}, binding.Subjects)
		assert.ElementsMatch(t, []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"services"}, ResourceNames: []string{"executor"}, Verbs: []string{"get"}},
			{APIGroups: []string{"discovery.k8s.io"}, Resources: []string{"endpointslices"}, ResourceNames: []string{"executor-leader-ipv4", "executor-leader-ipv6"}, Verbs: []string{"get", "update"}},
			{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, Verbs: []string{"create"}},
			{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, ResourceNames: []string{"fission-executor"}, Verbs: []string{"get", "update"}},
			{APIGroups: []string{""}, Resources: []string{"events"}, Verbs: []string{"create", "patch"}},
		}, role.Rules)
	})
}
