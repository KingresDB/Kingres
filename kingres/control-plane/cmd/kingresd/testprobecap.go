// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"os"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/storageprobe"
)

// The plan of a clone or a snapshot measures the copy speed of every instance with a sample of up to 4 GiB; a cluster test on a small machine caps it:
// KINGRES_TEST_PROBE_SAMPLE_BYTES is the most the sample may be. Only a build with the tag kingres_testhooks has this code.
func init() {
	if n, err := strconv.ParseInt(os.Getenv("KINGRES_TEST_PROBE_SAMPLE_BYTES"), 10, 64); err == nil && n > 0 {
		storageprobe.SetTestSampleCap(n)
	}
}
