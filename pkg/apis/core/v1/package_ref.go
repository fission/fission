// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package v1

// WithDefaultNamespace resolves a named reference without changing the stored spec.
func (ref PackageRef) WithDefaultNamespace(namespace string) PackageRef {
	if ref.Name != "" && ref.Namespace == "" {
		ref.Namespace = namespace
	}
	return ref
}

// ResolvedPackageRef defaults an omitted package namespace to the function's namespace.
func (fn *Function) ResolvedPackageRef() PackageRef {
	return fn.Spec.Package.PackageRef.WithDefaultNamespace(fn.Namespace)
}

// ReferencesPackage matches only packages in the function's own namespace.
func (fn *Function) ReferencesPackage(pkg *Package) bool {
	ref := fn.ResolvedPackageRef()
	return fn.Namespace == pkg.Namespace && ref.Name != "" && ref.Name == pkg.Name && ref.Namespace == pkg.Namespace
}
