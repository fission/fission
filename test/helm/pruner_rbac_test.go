// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package helm

import (
	"testing"

	"github.com/stretchr/testify/assert"
	rbacv1 "k8s.io/api/rbac/v1"
)

func TestArchivePrunerRBAC(t *testing.T) {
	t.Parallel()
	const name = "demo-storagesvc-pruner"
	for _, mode := range []string{"static", "dynamic", "cluster"} {
		for _, enabled := range []string{"true", "false"} {
			t.Run(mode+"/"+enabled, func(t *testing.T) {
				t.Parallel()
				docs := renderAs(t, "demo", "--set", "tenancy.mode="+mode, "--set", "storagesvc.archivePruner.enabled="+enabled)
				if mode == "static" || enabled == "false" {
					assert.Nil(t, docs.find("ClusterRole", name))
					assert.Nil(t, docs.find("ClusterRoleBinding", name))
					return
				}
				role := findAs[rbacv1.ClusterRole](t, docs, "ClusterRole", name)
				assert.Equal(t, []rbacv1.PolicyRule{{APIGroups: []string{"fission.io"}, Resources: []string{"packages"}, Verbs: []string{"list"}}}, role.Rules)
				binding := findAs[rbacv1.ClusterRoleBinding](t, docs, "ClusterRoleBinding", name)
				assert.Equal(t, rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name}, binding.RoleRef)
				assert.Equal(t, []rbacv1.Subject{{Kind: "ServiceAccount", Name: "fission-storagesvc", Namespace: "fission"}}, binding.Subjects)
			})
		}
	}
}
