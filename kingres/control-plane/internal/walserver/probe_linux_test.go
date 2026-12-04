// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package walserver

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// The probe of the copy rate writes a file below the root. Two probes at the same time must not truncate and remove each other's file (a false
// wal_root_unusable or a wrong rate), and a file that a kill left must not make the root look as if it held something that is not ours.
func TestConcurrentRateProbesDoNotDisturbEachOther(t *testing.T) {
	dir := t.TempDir()
	s := &Server{Root: dir}
	// a sampler of the directory: every file that exists while the probes run must carry the probe prefix (a name of its own, so a check does not
	// count it) and the probes must not share one name
	seen := map[string]bool{}
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		for {
			select {
			case <-stop:
				return
			default:
			}
			ents, _ := os.ReadDir(dir)
			for _, e := range ents {
				seen[e.Name()] = true
			}
			time.Sleep(time.Millisecond)
		}
	}()
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	rates := make(chan int64, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.probe()
			if err != nil {
				errs <- err
				return
			}
			rates <- r.CopyRate
		}()
	}
	wg.Wait()
	close(stop)
	<-sampled
	close(errs)
	close(rates)
	for err := range errs {
		t.Errorf("a probe failed while another ran: %v", err)
	}
	for r := range rates {
		if r <= 0 {
			t.Errorf("a rate of %d", r)
		}
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("the probes left %d files", len(ents))
	}
	if len(seen) < 2 {
		t.Errorf("the sampler saw %d probe files; the probes did not run side by side or share one name: %v", len(seen), seen)
	}
	for n := range seen {
		if !strings.HasPrefix(n, walcheck.ProbePrefix+".") {
			t.Errorf("a probe file is named %q, not %s.<suffix>", n, walcheck.ProbePrefix)
		}
	}
}

func TestALeftoverRateProbeIsNoContentOfTheRootAndIsRemovedWhenOld(t *testing.T) {
	dir := t.TempDir()
	left := filepath.Join(dir, walcheck.ProbePrefix+".rate.0123456789ab")
	if err := os.WriteFile(left, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	// a probe does not trip over it
	if _, err := (&Server{Root: dir}).probe(); err != nil {
		t.Fatalf("a probe next to a leftover: %v", err)
	}
	if _, err := os.Stat(left); err != nil {
		t.Fatal("a fresh leftover was removed by a rate probe")
	}
	// the write probe of a check removes it once it is old
	old := time.Now().Add(-5 * time.Minute)
	if err := os.Chtimes(left, old, old); err != nil {
		t.Fatal(err)
	}
	if err := (walcheck.SystemHost{}).Probe(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); err == nil {
		t.Fatal("an old leftover of a rate probe was not removed by the write probe")
	}
}
