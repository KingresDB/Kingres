// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerlog

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func resumeLog(t *testing.T, n int) (*MemStore, Appended) {
	t.Helper()
	st := NewMemStore()
	lg, err := Create(context.Background(), "ledger.test/resume", st)
	if err != nil {
		t.Fatal(err)
	}
	var es [][]byte
	for i := 0; i < n; i++ {
		es = append(es, []byte(fmt.Sprintf("entry %d", i)))
	}
	app, err := lg.Append(context.Background(), es)
	if err != nil {
		t.Fatal(err)
	}
	return st, app
}

// A range of leaves audited in steps, the frontier saved and parsed again between the steps, gives the verdict of Audit.
func TestAuditResumeInStepsEqualsAudit(t *testing.T) {
	ctx := context.Background()
	st, app := resumeLog(t, 700)
	var fr Frontier
	for from := uint64(0); from < 700; from += 100 {
		to := from + 100
		var err error
		fr, err = AuditResume(ctx, st, 700, app.Root, fr, from, to)
		if err != nil {
			t.Fatalf("range %d to %d: %v", from, to, err)
		}
		if fr, err = ParseFrontier(fr.Marshal()); err != nil {
			t.Fatal(err)
		}
	}
	if fr.Size() != 700 || fr.Root() != app.Root {
		t.Errorf("the frontier at the end: %d", fr.Size())
	}
}

// A damaged bundle is found by the step that reads it, not by the steps before, and a frontier of another size is refused.
func TestAuditResumeFindsDamageInALaterStepAndRefusesAWrongFrontier(t *testing.T) {
	ctx := context.Background()
	st, app := resumeLog(t, 700)
	var key TileKey
	for _, k := range st.Keys() {
		if k.Level < 0 && k.Index == 2 {
			key = k
		}
	}
	d, _ := st.GetTile(ctx, key)
	bad := append([]byte(nil), d...)
	bad[len(bad)/2] ^= 1
	st.Corrupt(key, bad)
	fr, err := AuditResume(ctx, st, 700, app.Root, Frontier{}, 0, 256)
	if err != nil {
		t.Fatalf("the first step reads the intact part only: %v", err)
	}
	if _, err := AuditResume(ctx, st, 700, app.Root, fr, 256, 700); !errors.Is(err, ErrTilesMismatch) && !errors.Is(err, ErrTileMalformed) {
		t.Errorf("the damage is not found: %v", err)
	}
	if _, err := AuditResume(ctx, st, 700, app.Root, Frontier{}, 100, 200); err == nil {
		t.Error("a frontier of size 0 was accepted for a range from 100")
	}
	if _, err := AuditResume(ctx, st, 700, app.Root, Frontier{}, 0, 701); err == nil {
		t.Error("a range beyond the size was accepted")
	}
}
