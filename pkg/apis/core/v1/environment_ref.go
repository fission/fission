// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package v1

// WithDefaultNamespace resolves a named environment relative to the function
// or package that references it. An explicit namespace is preserved for validation.
func (ref EnvironmentReference) WithDefaultNamespace(namespace string) EnvironmentReference {
	if ref.Name != "" && ref.Namespace == "" {
		ref.Namespace = namespace
	}
	return ref
}

// ReferencesEnvironment matches a named environment in the function's namespace.
func (fn *Function) ReferencesEnvironment(namespace, name string) bool {
	ref := fn.Spec.Environment.WithDefaultNamespace(fn.Namespace)
	return fn.Namespace == namespace && ref.Name != "" && ref.Name == name && ref.Namespace == namespace
}
