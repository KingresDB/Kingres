// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/storageprobe"
)

// Two instances on one file system are one probe (C03): the second finds the result of the first and does not run its own.
func TestInstancesOnOneDeviceShareOneProbe(t *testing.T) {
	var c storageprobe.Cache
	runs := 0
	probe := func() storageprobe.Result { runs++; return storageprobe.Result{} }
	c.Get(probeKey("fd01", "/data/1"), probe)
	c.Get(probeKey("fd01", "/data/102"), probe)
	if runs != 1 {
		t.Fatalf("probes run for two instances of one device: %d", runs)
	}
	c.Get(probeKey("fd02", "/mnt/b/1"), probe)
	if runs != 2 {
		t.Fatalf("a second device is probed on its own: %d", runs)
	}
	if probeKey("", "/data/1") == probeKey("", "/data/2") {
		t.Fatal("directories of an unknown device share a key")
	}
}
