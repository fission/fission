# SPDX-FileCopyrightText: The Fission Authors
#
# SPDX-License-Identifier: Apache-2.0

# crd-ref-docs v0.3 renders empty marker values as escaped braces.
s/Optional: \\{\\} <br \/>/Optional <br \/>/g
s/Required: \\{\\} <br \/>/Required <br \/>/g

# The generator resolves Kubernetes types before knownTypes. These types
# have no anchor in the generated Kubernetes API reference.
s|https://kubernetes\.io/docs/reference/generated/kubernetes-api/v[0-9.]*/#uid-types-pkg)|https://pkg.go.dev/k8s.io/apimachinery/pkg/types#UID)|g
s|https://kubernetes\.io/docs/reference/generated/kubernetes-api/v[0-9.]*/#duration-v1-meta)|https://pkg.go.dev/k8s.io/apimachinery/pkg/apis/meta/v1#Duration)|g
s|https://kubernetes\.io/docs/reference/generated/kubernetes-api/v[0-9.]*/#quantity-resource-api)|https://pkg.go.dev/k8s.io/apimachinery/pkg/api/resource#Quantity)|g
