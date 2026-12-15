// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package transfer copies archive data between storage and HTTP streams.
package transfer

import (
	"context"
	"io"
)

// Copy checks cancellation between reads. A blocked Read still needs
// cancellation support from the underlying transport.
func Copy(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	return io.Copy(dst, reader{ctx: ctx, src: src})
}

type reader struct {
	ctx context.Context
	src io.Reader
}

func (r reader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}
