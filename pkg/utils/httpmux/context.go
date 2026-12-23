// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package httpmux

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

type ctxKey int

const matchKey ctxKey = iota

type pathMatch struct {
	vars    map[string]string
	pattern string
	path    string
}

// withMatch carries the concrete match when a template or escaped literal
// can differ from the decoded request path. Ordinary static routes still
// dispatch without a context allocation.
func withMatch(r *http.Request, match pathMatch, pattern string, encoded bool) *http.Request {
	if match.vars == nil {
		if !encoded || !strings.Contains(pattern, "%") {
			return r
		}
		match.path = pattern
	}
	if encoded {
		decoded, err := url.PathUnescape(match.path)
		if err != nil {
			// A partial escape cannot identify a decoded prefix.
			decoded = ""
		}
		match.path = decoded
	}
	match.pattern = pattern
	return r.WithContext(context.WithValue(r.Context(), matchKey, match))
}

// MatchedPath returns the registered pattern and the decoded portion it
// consumed for templates and escaped literals. Ordinary literal routes
// return empty strings because their pattern is already the matched path.
func MatchedPath(r *http.Request) (pattern, path string) {
	match, _ := r.Context().Value(matchKey).(pathMatch)
	return match.pattern, match.path
}

// Vars returns the original path variables, including their escapes when
// matching with WithEncodedPath.
func Vars(r *http.Request) map[string]string {
	match, _ := r.Context().Value(matchKey).(pathMatch)
	return match.vars
}
