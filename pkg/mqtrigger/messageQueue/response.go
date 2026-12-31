// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package messageQueue

import (
	"fmt"
	"io"
)

// MaxResponseBytes matches the statestore response limit and the default
// Kafka producer message limit. Kafka also accounts for record overhead.
const MaxResponseBytes = 1 << 20

// ReadTopicResponse returns a complete function response or no payload.
// Read one byte past the limit so a chunked response that is too large
// cannot be mistaken for a complete message exactly at the limit.
func ReadTopicResponse(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, MaxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading function response: %w", err)
	}
	if len(data) > MaxResponseBytes {
		return nil, fmt.Errorf("function response exceeds %d bytes", MaxResponseBytes)
	}
	return data, nil
}
