// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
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
	if len(heads) != 1 || !heads[0].Stale || heads[0].Err != "" || heads[0].Size < 1 {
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

// N9: the dry run records nothing, says whether the witness has the statement already, and tells a refusal from "not known".
func TestTheDryRunOfAClosingStatementRecordsNothingAndSeparatesARefusalFromAnUnknown(t *testing.T) {
	e := newEnv(t)
	w1, _ := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	origin := e.pub.log.Origin
	keys := []ed25519.PublicKey{e.pub.signer.Public()}
	heads, _, _ := e.svc.EpochHeads(bg, origin, keys)
	newOrigin := origin + "-e2"
	cl := witness.Closing{Old: origin, Size: uint64(heads[0].Size), New: newOrigin, Epoch: 2}
	copy(cl.Root[:], heads[0].Root)
	note, err := ledgerlog.SignNote(bg, []byte(cl.Text()), origin, e.pub.signer)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := note.Marshal()
	// not declared: a refusal, and not "unknown"
	if _, err := e.svc.EpochCheck(bg, "w1", raw); err == nil || errors.Is(err, ledgerround.ErrWitnessUnknown) || !strings.Contains(err.Error(), "successors") {
		t.Fatalf("%v", err)
	}
	w1.set(func(w *fakeWitness) { w.declared = []string{newOrigin} })
	recorded, err := e.svc.EpochCheck(bg, "w1", raw)
	if err != nil || recorded {
		t.Fatalf("%v %v", recorded, err)
	}
	if st := w1.held(origin); st.Closed != nil || w1.held(newOrigin) != nil {
		t.Fatal("the dry run recorded the statement")
	}
	if err := e.svc.EpochClose(bg, "w1", raw); err != nil {
		t.Fatal(err)
	}
	if recorded, err := e.svc.EpochCheck(bg, "w1", raw); err != nil || !recorded {
		t.Fatalf("after the closing: %v %v", recorded, err)
	}
	// a witness that fails is "not known"
	w1.set(func(w *fakeWitness) { w.status = 500 })
	if _, err := e.svc.EpochCheck(bg, "w1", raw); !errors.Is(err, ledgerround.ErrWitnessUnknown) {
		t.Fatalf("%v", err)
	}
	if _, err := e.svc.EpochCheck(bg, "nobody", raw); err == nil {
		t.Fatal("an unknown witness")
	}
}

// N9: the witness job submits nothing of a log that an epoch start froze.
func TestAFrozenAggregateLogIsNotSubmittedToTheWitnesses(t *testing.T) {
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	if err := e.pass(); err != nil {
		t.Fatal(err)
	}
	n := w.count()
	frozen := "epoch-closing 1:" + strings.Repeat("00", 32)
	if err := e.pub.store.SetState(bg, 1, e.pub.log.ID, ledgerpub.StateActive, frozen); err != nil {
		t.Fatal(err)
	}
	e.pub.publish(2, e.clk.Now())
	_ = e.pass()
	if w.count() != n {
		t.Fatal("a frozen log was submitted to a witness")
	}
	if err := e.pub.store.SetState(bg, 1, e.pub.log.ID, ledgerpub.StateActive, ""); err != nil {
		t.Fatal(err)
	}
	_ = e.pass()
	if w.count() == n {
		t.Fatal("the log is not submitted after the freeze ended")
	}
}

// N12: a change of the witness's row clears the wait after refusals.
func TestAChangedWitnessIsAskedAtOnceAfterItRefused(t *testing.T) {
	e := newEnv(t)
	w, r := e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	w.status = 422
	_ = e.pass()
	if rows, _ := e.store.Witnesses(bg); e.svc.due(rows[0]) {
		t.Fatal("not waiting after a refusal")
	}
	w.status = 0
	if _, err := e.svc.Update(bg, r.ID, api.LedgerWitnessUpdate{Operator: ptrString("someone else")}); err != nil {
		t.Fatal(err)
	}
	rows, _ := e.store.Witnesses(bg)
	if !e.svc.due(rows[0]) {
		t.Fatal("a changed witness still waits")
	}
}

// N12: the longest wait after a refusal is a quarter of an hour.
func TestTheRefusalBackoffIsCappedLow(t *testing.T) {
	if RefusedBackoffMax > 15*time.Minute || RefusedBackoffSlow >= RefusedBackoffMax {
		t.Fatalf("%s %s", RefusedBackoffSlow, RefusedBackoffMax)
	}
}

// N10: the refresh of an unchanged head is not asked for sooner than the witness reuses its cosignature, so it is a new cosignature.
func TestTheRefreshWaitsLongerThanTheWitnessReusesItsCosignature(t *testing.T) {
	e := newEnv(t)
	w, _ := e.add("w1", 21, true)
	if _, err := e.svc.UpdateSettings(bg, api.LedgerWitnessSettingsUpdate{MaxCosignatureAgeSeconds: ptr(600)}); err != nil {
		t.Fatal(err)
	}
	e.pub.publish(3, e.clk.Now())
	_ = e.pass()
	n := w.count()
	e.clk.Add(3 * time.Minute) // over a quarter of the age (150 s): the old rule asked now and got the stored cosignature
	_ = e.pass()
	if w.count() != n {
		t.Fatal("asked inside the interval in which the witness answers the stored cosignature")
	}
	e.clk.Add(witness.RefreshInterval)
	_ = e.pass()
	if w.count() == n {
		t.Fatal("not asked after the interval")
	}
	if v := cosigsOf(t, e, w); len(v) != 1 || v[0].Time != e.clk.Now().Unix() {
		t.Fatalf("the refresh gave no new time: %+v", v)
	}
}

func ptrString(s string) *string { return &s }

// N13: a freeze that lasts more than a few minutes is an alert that says what to do, and it clears when the freeze ends.
func TestAFrozenAggregateLogRaisesAnAlertThatClearsWhenTheFreezeEnds(t *testing.T) {
	e := newEnv(t)
	e.add("w1", 21, true)
	e.pub.publish(3, e.clk.Now())
	_ = e.pass()
	frozen := "epoch-closing 3:" + strings.Repeat("00", 32)
	if err := e.pub.store.SetState(bg, 1, e.pub.log.ID, ledgerpub.StateActive, frozen); err != nil {
		t.Fatal(err)
	}
	e.clk.Add(FrozenAlertAfter - time.Minute)
	_ = e.pass()
	if e.al.has(AlertEpochStartFrozen) {
		t.Fatal("an alert before the freeze lasted long enough")
	}
	e.clk.Add(2 * time.Minute)
	_ = e.pass()
	if !e.al.has(AlertEpochStartFrozen) {
		t.Fatal("no alert for a freeze that lasts")
	}
	if err := e.pub.store.SetState(bg, 1, e.pub.log.ID, ledgerpub.StateActive, ""); err != nil {
		t.Fatal(err)
	}
	_ = e.pass()
	if e.al.has(AlertEpochStartFrozen) {
		t.Fatal("the alert stays after the freeze ended")
	}
}
