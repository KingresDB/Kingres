// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import "bytes"

// maxManifestBytes is the largest manifest that a backup keeps in memory while it is stored (a manifest lists every file of the cluster with its checksum). A larger one is
// read back from the repository.
const maxManifestBytes = 256 << 20

// limitedCapture copies what is written to it into buf until max bytes; a larger manifest leaves buf above max, which the caller reads as "not kept".
type limitedCapture struct {
	buf *bytes.Buffer
	max int
}

func (c *limitedCapture) Write(p []byte) (int, error) {
	if c.buf.Len() <= c.max {
		c.buf.Write(p)
	}
	return len(p), nil
}
