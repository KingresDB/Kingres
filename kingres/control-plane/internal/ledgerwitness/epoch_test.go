// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"crypto/ed25519"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

func TestEpochHeadsAreVerifiedAndTheStatementIsRecordedOnlyForADeclaredSuccessor(t *testing.T) {
	e := newEnv(t)
	w1, _ := e.add("w1", 21, true)
	w2, _ := e.add("w2", 22, true)
	e.pub.publish(3, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	origin := e.pub.log.Origin
	keys := []ed25519.PublicKey{e.pub.signer.Public()}
	heads, k, err := e.svc.EpochHeads(bg, origin, keys)
	if err != nil || len(heads) != 2 || k != 0 {
		t.Fatalf("%+v %d %v", heads, k, err)
	}
	for _, h := range heads {
		if h.Err != "" || h.None || h.Size < 1 || len(h.Root) != 32 {
			t.Fatalf("%+v", h)
		}
	}
	// keys that are not the log's: the checkpoint the witness serves is not accepted as a head
	other := []ed25519.PublicKey{ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey)}
	bad, _, _ := e.svc.EpochHeads(bg, origin, other)
	for _, h := range bad {
		if h.Err == "" {
			t.Fatalf("a head that is not signed by the log was accepted: %+v", h)
		}
	}
	// a witness that never cosigned this origin
	none, _, _ := e.svc.EpochHeads(bg, origin+"/other", keys)
	for _, h := range none {
		if !h.None {
			t.Fatalf("%+v", h)
		}
	}
	// the statement
	newOrigin := origin + "-e2"
	cl := witness.Closing{Old: origin, Size: uint64(heads[0].Size), New: newOrigin, Epoch: 2}
	copy(cl.Root[:], heads[0].Root)
	note, err := ledgerlog.SignNote(bg, []byte(cl.Text()), origin, e.pub.signer)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := note.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	err = e.svc.EpochClose(bg, "w1", raw)
	if err == nil || !strings.Contains(err.Error(), "successors") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("an undeclared successor: %v", err)
	}
	w1.mu.Lock()
	w1.declared = []string{newOrigin}
	w1.mu.Unlock()
	if err := e.svc.EpochClose(bg, "w1", raw); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EpochClose(bg, "w1", raw); err != nil {
		t.Fatalf("a repeat: %v", err)
	}
	if st := w1.held(origin); st == nil || st.Closed == nil || st.Closed.Successor != newOrigin {
		t.Fatalf("%+v", st)
	}
	if st := w2.held(origin); st.Closed != nil {
		t.Fatal("w2 was not asked")
	}
	if err := e.svc.EpochClose(bg, "nobody", raw); err == nil {
		t.Fatal("an unknown witness")
	}
	off := false
	// a disabled witness is not asked
	if _, err := e.svc.Update(bg, 2, api.LedgerWitnessUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if h, _, _ := e.svc.EpochHeads(bg, origin, keys); len(h) != 1 {
		t.Fatalf("%d heads", len(h))
	}
}

// N4: a head that no witness cosigned within the maximum age does not count (nothing refreshes it after a restore).
func TestAStaleHeadIsNotAHead(t *testing.T) {
	e := newEnv(t)
	e.add("w1", 21, true)
	if _, err := e.svc.UpdateSettings(bg, api.LedgerWitnessSettingsUpdate{MaxCosignatureAgeSeconds: ptr(3600)}); err != nil {
		t.Fatal(err)
	}
	e.pub.publish(3, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	keys := []ed25519.PublicKey{e.pub.signer.Public()}
	heads, _, _ := e.svc.EpochHeads(bg, e.pub.log.Origin, keys)
	if len(heads) != 1 || heads[0].Err != "" {
		t.Fatalf("%+v", heads)
	}
	e.clk.Add(2 * time.Hour)
	heads, _, _ = e.svc.EpochHeads(bg, e.pub.log.Origin, keys)
	if len(heads) != 1 || !strings.Contains(heads[0].Err, "maximum age") {
		t.Fatalf("a head cosigned two hours ago was accepted with a maximum age of one: %+v", heads)
	}
}

// N7: a witness that keeps refusing is left alone for longer each time (a minute, ten minutes, an hour), and an acceptance starts over.
func TestARefusingWitnessIsAskedLessAndLessOften(t *testing.T) {
	e := newEnv(t)
	w, r := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	w.status = 422
	wait := func() time.Duration {
		e.svc.mu.Lock()
		defer e.svc.mu.Unlock()
		return e.svc.backoff[r.ID].until.Sub(e.clk.Now())
	}
	for i, want := range []time.Duration{RefusedBackoff, RefusedBackoffSlow, RefusedBackoffMax, RefusedBackoffMax} {
		_ = e.pass()
		if got := wait(); got != want {
			t.Fatalf("refusal %d: the next try is in %s, expected %s", i+1, got, want)
		}
		e.clk.Add(want + time.Second)
	}
	w.status = 0
	_ = e.pass()
	e.svc.mu.Lock()
	_, left := e.svc.backoff[r.ID]
	e.svc.mu.Unlock()
	if left {
		t.Fatal("an acceptance did not clear the backoff")
	}
}
