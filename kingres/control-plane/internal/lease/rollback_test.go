// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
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
	if _, rolled, err := RolledBack(dir, marker); err != nil || rolled {
		t.Fatalf("a file of this version: %t %v", rolled, err)
	}
	// 0.5.6 gives the group to b and rewrites the file.
	if err := os.WriteFile(filepath.Join(dir, GrantsFile), []byte(`{"version":1,"grants":[{"group":1,"holder":"b","durationMs":1000}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	holders, rolled, err := RolledBack(dir, marker)
	if err != nil || !rolled || holders[1] != "b" {
		t.Fatalf("%v %t %v", holders, rolled, err)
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
	if _, rolled, _ := RolledBack(dir, marker); rolled {
		t.Fatal("found twice")
	}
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
