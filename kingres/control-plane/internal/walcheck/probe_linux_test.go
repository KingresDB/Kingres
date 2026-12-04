// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package walcheck

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The checks of one server overlap (the move, the alerts and the console each ask), and each writes a probe file. The cluster test of the move was
// refused once with "holds .kingres-wal-probe, which is not an instance directory" because the listing of one check met the probe of another.
func TestOverlappingProbesDoNotFailAndLeaveNothing(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if err := (SystemHost{}).Probe(dir); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("a probe failed while others ran: %v", err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("the probes left %d files", len(ents))
	}
}

func TestAStaleProbeIsRemovedAndAFreshOneIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, ProbePrefix+".old")
	fresh := filepath.Join(dir, ProbePrefix+".new")
	for _, p := range []string{stale, fresh} {
		if err := os.WriteFile(p, []byte("probe\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-5 * time.Minute)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := (SystemHost{}).Probe(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("the stale probe file was not removed")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a fresh probe file (another check's) was removed")
	}
}
