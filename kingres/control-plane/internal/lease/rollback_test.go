// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
)

// A rollback to a version without epochs, a failover there and the upgrade again: the directory that was left behind has the higher epoch
// and must not win by it.
func TestEpochsAreVoidAfterARollback(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	root := t.TempDir()
	dir, marker := filepath.Join(root, "lease"), filepath.Join(root, "lease-epochs")
	open := func() *Grantor {
		g, err := OpenGrantor(clk, margin, dir, marker, true)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	decide := func(g *Grantor, holder string, req Request) Reply {
		req.Group, req.DurationMs = 1, dur.Milliseconds()
		r, err := g.Decide(holder, req, dur)
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(3 * (dur + margin))
		return r
	}
	g := open()
	if !decide(g, "a", Request{Epoch: 1, Claim: true}).Granted {
		t.Fatal("epoch 1 of a")
	}
	// 0.5.6 gives the group to b and rewrites the file.
	if err := os.WriteFile(filepath.Join(dir, GrantsFile), []byte(`{"version":1,"grants":[{"group":1,"holder":"b","durationMs":1000}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	clk.Advance(3 * (dur + margin))
	g = open()
	clk.Advance(3 * (dur + margin))
	if r := decide(g, "a", Request{Epoch: 1}); r.Granted || !r.RolledBack {
		t.Fatalf("the directory left behind: %+v", r)
	}
	// The old primary, started first and with its epoch taken away: the file named b last.
	if r := decide(g, "a", Request{Epoch: 0}); r.Granted {
		t.Fatalf("an older primary without an epoch: %+v", r)
	}
	if !decide(g, "b", Request{Epoch: 0}).Granted {
		t.Fatal("the current primary, without an epoch")
	}
	g = open() // it stays so over a restart
	clk.Advance(3 * (dur + margin))
	if decide(g, "a", Request{Epoch: 1}).Granted {
		t.Fatal("the directory left behind, after a restart")
	}
	// The activation by the running primary ends it.
	if !decide(g, "b", Request{Epoch: 2, Claim: true}).Granted {
		t.Fatal("the activation")
	}
	if r := decide(g, "a", Request{Epoch: 1}); r.Granted || r.Epoch != 2 {
		t.Fatalf("%+v", r)
	}
}

// The epoch of a directory is void only when a majority of the members names its server as the last holder: not on the word of its own
// files, and also when those were never rewritten.
func TestForgetTheEpochOnlyOnTheWordOfAMajority(t *testing.T) {
	for name, c := range map[string]struct {
		holders []string // whom each of s0, s1, s2 names ("" means its file was not rewritten: it keeps its epochs)
		forgets bool
	}{
		"a majority names this server":     {[]string{"s0", "s0", "s0"}, true},
		"only its own files name it":       {[]string{"s0", "s1", "s1"}, false},
		"its own file was never rewritten": {[]string{"", "s0", "s0"}, true},
		"one of three":                     {[]string{"", "s0", "s1"}, false},
	} {
		w := newWorld(t, 1, 3, false, false)
		w.ticks(10)
		s0 := w.servers["s0"]
		had := s0.dir.epoch
		for i, h := range c.holders {
			if h == "" {
				continue
			}
			g := w.servers[w.members[i]].g
			g.mu.Lock()
			g.rolledBack, g.epochs = true, map[int32]EpochRecord{mg: {Owner: h}}
			g.mu.Unlock()
		}
		w.clk.Advance(3 * (dur + margin))
		s0.m.Renew(context.Background())
		s0.m.wg.Wait()
		s0.m.fl.waitAll()
		if (s0.dir.epoch == 0) != c.forgets {
			t.Errorf("%s: epoch %d, had %d, held %q", name, s0.dir.epoch, had, s0.m.HeldReason())
		}
		w.drain()
	}
}
