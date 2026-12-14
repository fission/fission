// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	// Leave room in the Package for inline archives and JSON escaping.
	maxBuildLogBytes = 128 << 10
	truncatedLog     = "[Earlier output omitted. See the builder pod logs.]\n"
	maxLineChunk     = 32 << 10
)

// LimitBuildLog keeps the last diagnostics and makes arbitrary command
// output safe to encode as a JSON string.
func LimitBuildLog(log string) string {
	if len(log) <= maxBuildLogBytes {
		return strings.ToValidUTF8(log, "?")
	}
	tail := log[len(log)-maxBuildLogBytes+len(truncatedLog):]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return truncatedLog + strings.ToValidUTF8(tail, "?")
}

// buildOutput sends all output to the pod. Only the tail travels back to
// the manager. Both buffers stay bounded even for a single long line.
type buildOutput struct {
	pod        io.Writer
	line, logs bytes.Buffer
}

func (o *buildOutput) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		for len(line) > maxLineChunk-o.line.Len() {
			take := maxLineChunk - o.line.Len()
			o.line.Write(line[:take])
			line = line[take:]
			o.emit(false)
		}
		o.line.Write(line)
		if complete {
			o.emit(true)
		}
		p = rest
	}
	return n, nil
}

func (o *buildOutput) emit(end bool) {
	text := o.line.String()
	if end {
		text = strings.TrimSuffix(text, "\r")
	}
	text = sanitizeBuildLogLine(text)
	if end {
		text += "\n"
	}
	fmt.Fprint(o.pod, text)
	o.logs.WriteString(text)
	// Keep one extra byte so a full tail and an exact fit remain distinct.
	if extra := o.logs.Len() - maxBuildLogBytes - 1; extra > 0 {
		o.logs.Next(extra)
	}
	o.line.Reset()
}

func (o *buildOutput) tail() string { return LimitBuildLog(o.logs.String()) }
