// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"sync"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	pkgutil "github.com/fission/fission/pkg/fission-cli/cmd/package/util"
	"github.com/fission/fission/pkg/fission-cli/util"
)

// sharedArchiveID recognizes the two URL forms produced by the CLI.
// Spec uploads can have consumers in multiple namespaces, so never reuse
// a namespace-scoped ID, even when its digest matches.
func sharedArchiveID(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" {
		return ""
	}
	var id string
	switch {
	case u.Scheme == "http" && u.Path == fv1.StorageServiceArchivePath:
		id = u.Query().Get("id")
	case u.Scheme == "https" && strings.HasSuffix(u.Host, ".s3.amazonaws.com") && u.RawQuery == "":
		id = strings.TrimPrefix(u.Path, "/")
	}
	parts := strings.Split(id, "/")
	if slices.Contains(parts, "_tenant_") || slices.Contains(parts, "..") || strings.ContainsRune(id, '\\') {
		return ""
	}
	return id
}

func newArchiveLookup(ctx context.Context, client cmd.Client, live []fv1.Package) func(fv1.Checksum) string {
	candidates := make(map[fv1.Checksum][]string)
	for _, pkg := range live {
		for _, ar := range []fv1.Archive{pkg.Spec.Source, pkg.Spec.Deployment} {
			if ar.Type == fv1.ArchiveTypeUrl && ar.SecretRef == nil && ar.Checksum.Type == fv1.ChecksumTypeSHA256 && ar.Checksum.Sum != "" {
				candidates[ar.Checksum] = append(candidates[ar.Checksum], ar.URL)
			}
		}
	}
	// Open at most one port forward, and only when a local file has a match.
	storageURL := sync.OnceValues(func() (*url.URL, error) { return util.GetStorageURL(ctx, client) })
	verified := make(map[fv1.Checksum]string)
	return func(sum fv1.Checksum) string {
		if result, ok := verified[sum]; ok {
			return result
		}
		verified[sum] = ""
		for _, raw := range candidates[sum] {
			id := sharedArchiveID(raw)
			if id == "" {
				continue
			}
			server, err := storageURL()
			if err != nil {
				return ""
			}
			// Only contact the configured service. Never issue a request to the
			// candidate URL, which came from a user-supplied Package.
			canonical, err := pkgutil.GetArchiveURL(ctx, client, id, server)
			if err == nil && canonical == raw {
				verified[sum] = canonical
				return canonical
			}
		}
		return ""
	}
}
