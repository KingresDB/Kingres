// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerround

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
)

// N9, the example of the review: n = 5, k = 4, the successor declared at 3 witnesses only. The start is refused before anything is sent,
// nothing is frozen, the log goes on, and once a fourth witness declares the successor the start completes.
func TestAStartThatFewerThanKWitnessesWouldRecordIsRefusedBeforeAnythingIsSentAndFreezesNothing(t *testing.T) {
	a := newChain(1, 3)
	e := newEnv(t, a)
	e.round()
	m := e.witnessed(5)
	m.threshold = 4
	old := e.openAggregate()
	m.cosignAll(old)
	plan := e.plan()
	for _, w := range m.ws[:3] {
		w.declared = []string{plan.NextOrigin}
	}
	res, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if !errors.Is(err, ErrCannotClose) || !errors.Is(err, ErrEpochRefused) || !strings.Contains(err.Error(), "3 of 5") || !strings.Contains(err.Error(), "nothing was sent") {
		t.Fatalf("%v", err)
	}
	if len(res.Accepted) != 0 || m.closes != 0 {
		t.Fatalf("something was sent: %+v, %d closing statements", res, m.closes)
	}
	for _, w := range m.ws {
		if w.states[old.Origin].Closed != nil {
			t.Fatalf("%s closed the log", w.name)
		}
	}
	if Frozen(e.openAggregate()) || e.plan().Frozen {
		t.Fatal("a refused start froze the log")
	}
	// the log goes on: a new leaf and checkpoint, and every witness can follow it
	a.add(2)
	e.round()
	grown := e.openAggregate()
	if grown.Size <= old.Size {
		t.Fatalf("the log did not grow after the refusal: %d, was %d", grown.Size, old.Size)
	}
	m.cosignAll(grown)
	// the fourth witness declares the successor: the start completes with the head the witnesses hold now
	m.ws[3].declared = []string{plan.NextOrigin}
	res, err = e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if err != nil || len(res.Accepted) < 4 || res.ClosingSize != grown.Size {
		t.Fatalf("%+v %v", res, err)
	}
	if o := e.openAggregate(); o.Origin != plan.NextOrigin || Frozen(o) {
		t.Fatalf("%+v", o)
	}
}

// N9: a start whose dry run passed and whose statement then reached fewer than k witnesses leaves the log frozen at the head: a round does not
// extend it, no later start can pick another head, and the repeat completes with the same head.
func TestAStartThatReachedFewerThanKFreezesTheLogAtTheHeadAndTheRepeatReusesIt(t *testing.T) {
	a := newChain(1, 3)
	e := newEnv(t, a)
	e.round()
	m := e.witnessed(3)
	m.threshold = 3
	old := e.openAggregate()
	m.cosignAll(old)
	plan := e.plan()
	declare(m, plan.NextOrigin)
	m.failClose = map[string]bool{"w3.example": true} // the dry run says yes, the statement does not arrive
	before := len(e.logs())
	res, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if !errors.Is(err, ErrTooFewAccepted) || !strings.Contains(err.Error(), "2 accepted, 3 needed") || !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("%v", err)
	}
	if len(res.Accepted) != 2 {
		t.Fatalf("%+v", res)
	}
	open := e.openAggregate()
	if open.ID != old.ID || !Frozen(open) || len(e.logs()) != before {
		t.Fatalf("the log is not frozen at the head: %+v", open)
	}
	if p := e.plan(); !p.Frozen || !strings.HasPrefix(p.FrozenHead, itoa(old.Size)+":") {
		t.Fatalf("%+v", p)
	}
	// rounds do not extend the frozen log, whatever the chains do: no leaf, no checkpoint
	a.add(4)
	e.round()
	e.round()
	still := e.openAggregate()
	if still.Size != old.Size || string(still.Root) != string(old.Root) {
		t.Fatalf("the frozen log grew: %d, was %d", still.Size, old.Size)
	}
	cps, _ := e.store.LatestCheckpoint(bg, old.ID)
	if cps.Size != old.Size {
		t.Fatalf("a checkpoint was made of the frozen log: %d", cps.Size)
	}
	// the witnesses that recorded the statement hold the head, the third still can follow it, and the repeat completes with the same head
	m.failClose = nil
	res, err = e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if err != nil || len(res.Accepted) != 3 || res.ClosingSize != old.Size {
		t.Fatalf("%+v %v", res, err)
	}
	if o := e.openAggregate(); o.Origin != plan.NextOrigin || Frozen(o) {
		t.Fatalf("%+v", o)
	}
}

func itoa(n int64) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{digits[n%10]}, b...)
	}
	return string(b)
}

// N9: the start can be abandoned (unfrozen) while no witness recorded the statement, and not after one did.
func TestAnAbandonedStartUnfreezesTheLogOnlyWhileNoWitnessRecordedTheStatement(t *testing.T) {
	a := newChain(1, 3)
	e := newEnv(t, a)
	e.round()
	m := e.witnessed(3)
	old := e.openAggregate()
	m.cosignAll(old)
	plan := e.plan()
	declare(m, plan.NextOrigin)
	if err := e.coll.AbandonAggregateEpochStart(bg, "shop", "admin"); !errors.Is(err, ErrNotFrozen) {
		t.Fatalf("nothing under way: %v", err)
	}
	// a start that froze the log and was interrupted before anything was sent
	crashed := false
	e.coll.cfg.Hook = func(p string) error {
		if p == "after-freeze" && !crashed {
			crashed = true
			return errors.New("crash after the freeze")
		}
		return nil
	}
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); err == nil {
		t.Fatal("no crash")
	}
	if !Frozen(e.openAggregate()) || m.closes != 0 {
		t.Fatalf("not frozen or something was sent (%d)", m.closes)
	}
	// a witness that cannot be asked blocks the abandonment (it may have recorded the statement)
	m.failCheck = map[string]bool{"w2.example": true}
	if err := e.coll.AbandonAggregateEpochStart(bg, "shop", "admin"); !errors.Is(err, ErrAbandonRefused) || !Frozen(e.openAggregate()) {
		t.Fatalf("%v", err)
	}
	m.failCheck = nil
	if err := e.coll.AbandonAggregateEpochStart(bg, "shop", "admin"); err != nil {
		t.Fatal(err)
	}
	if Frozen(e.openAggregate()) {
		t.Fatal("still frozen")
	}
	a.add(3)
	e.round()
	if e.openAggregate().Size <= old.Size {
		t.Fatal("the log does not grow after the abandonment")
	}
	m.cosignAll(e.openAggregate())
	// a start that reached one witness and then failed: the abandonment is refused, the way on is the same head
	m.failClose = map[string]bool{"w2.example": true, "w3.example": true}
	m.threshold = 3
	head := e.openAggregate()
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); !errors.Is(err, ErrTooFewAccepted) {
		t.Fatalf("%v", err)
	}
	err := e.coll.AbandonAggregateEpochStart(bg, "shop", "admin")
	if !errors.Is(err, ErrAbandonRefused) || !strings.Contains(err.Error(), "w1.example") {
		t.Fatalf("a witness recorded the statement: %v", err)
	}
	if !Frozen(e.openAggregate()) || e.openAggregate().Size != head.Size {
		t.Fatal("the refused abandonment changed the log")
	}
}

// N9: a log that is frozen is not submitted to the witnesses by the witness job either (tested there); and the freeze is not part of what a
// checkpoint extension says.
func TestTheFreezeMarkerDoesNotChangeTheExtensionLinesOfALogThatBeganAnEpoch(t *testing.T) {
	row := ledgerpub.LogRow{Kind: ledgerpub.KindAggregate, Epoch: 2, State: ledgerpub.StateActive}
	row.Detail = epochMark + "origin.example/x 5 " + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	want := aggregateExtensions(row)
	if len(want) != 2 {
		t.Fatalf("%v", want)
	}
	row.Detail = withFreeze(row.Detail, "7:"+strings.Repeat("ab", 32), []string{"w1.example", "w 2,x"})
	if !Frozen(row) {
		t.Fatal("not frozen")
	}
	if s := frozenSent(row.Detail); len(s) != 2 || s[0] != "w1.example" || s[1] != "w 2,x" {
		t.Fatalf("the record of the witnesses the statement went to: %v", s)
	}
	got := aggregateExtensions(row)
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("%v, was %v", got, want)
	}
	if withoutFreeze(row.Detail) != epochMark+"origin.example/x 5 AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" {
		t.Fatalf("%q", withoutFreeze(row.Detail))
	}
}

// N11: after the first checkpoint of the new log a witness that was behind is caught up: the statement is sent again (a repeat of the start
// would begin another epoch), and the witness then follows the chain of checkpoints with the proof from size 0.
func TestAWitnessThatWasBehindIsCaughtUpAfterTheFirstCheckpointOfTheNewLog(t *testing.T) {
	a := newChain(1, 3)
	e := newEnv(t, a)
	e.round()
	m := e.witnessed(3)
	m.threshold = 2
	old := e.openAggregate()
	m.cosignAll(old)
	plan := e.plan()
	m.ws[0].declared = []string{plan.NextOrigin}
	m.ws[1].declared = []string{plan.NextOrigin}
	if res, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); err != nil || len(res.Accepted) != 2 || len(res.Behind) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	// the new log gets its first checkpoint and the two witnesses cosign it
	a.add(2)
	e.round()
	cur := e.openAggregate()
	if cur.Origin != plan.NextOrigin || cur.Size < 1 {
		t.Fatalf("%+v", cur)
	}
	m.cosign(m.ws[0], cur)
	m.cosign(m.ws[1], cur)
	a.add(2)
	e.round()
	cur = e.openAggregate()
	m.cosign(m.ws[0], cur)
	m.cosign(m.ws[1], cur)
	// w3 cannot follow: it never recorded the statement
	if err := m.cosign(m.ws[2], cur); err == nil {
		t.Fatal("w3 cosigned a log it has no closing statement for")
	}
	// a repeat of the start now would begin epoch 3; the resend does not
	m.ws[2].declared = []string{plan.NextOrigin}
	res, err := e.coll.ResendAggregateEpochClosing(bg, "shop")
	if err != nil || len(res.Resent) != 3 || len(res.Behind) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if e.openAggregate().Origin != plan.NextOrigin || e.openAggregate().Epoch != 2 {
		t.Fatal("the resend changed the logs")
	}
	// and the chain of checkpoints, from the first one, now goes through for w3
	if err := m.cosign(m.ws[2], cur); err != nil {
		t.Fatalf("w3 does not follow the new log after the resend: %v", err)
	}
	if _, err := e.coll.ResendAggregateEpochClosing(bg, "nope"); !errors.Is(err, ErrNoAggregate) {
		t.Fatalf("%v", err)
	}
}

// partialStart makes a start that freezes the log and reaches only w1 (w2 and w3 do not get the statement).
func partialStart(t *testing.T) (*env, *memWitnesses, ledgerpub.LogRow, AggregateEpochPlan) {
	t.Helper()
	e := newEnv(t, newChain(1, 3))
	e.round()
	m := e.witnessed(3)
	m.threshold = 3
	old := e.openAggregate()
	m.cosignAll(old)
	plan := e.plan()
	declare(m, plan.NextOrigin)
	m.failClose = map[string]bool{"w2.example": true, "w3.example": true}
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); !errors.Is(err, ErrTooFewAccepted) {
		t.Fatalf("%v", err)
	}
	if !Frozen(e.openAggregate()) {
		t.Fatal("not frozen")
	}
	return e, m, old, plan
}

// N14: a frozen log whose heads went stale (older than the maximum age) is completed with the frozen head; an unfrozen start with stale heads
// still refuses them.
func TestAFrozenStartIsCompletedWithTheFrozenHeadWhateverItsAge(t *testing.T) {
	e, m, old, plan := partialStart(t)
	m.failClose = nil
	m.stale = true
	res, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if err != nil || len(res.Accepted) != 3 || res.ClosingSize != old.Size {
		t.Fatalf("%+v %v", res, err)
	}
	if o := e.openAggregate(); o.Origin != plan.NextOrigin || Frozen(o) {
		t.Fatalf("%+v", o)
	}
	// without a freeze the same stale heads are no heads
	e2 := newEnv(t, newChain(1, 3))
	e2.round()
	m2 := e2.witnessed(3)
	m2.cosignAll(e2.openAggregate())
	declare(m2, e2.plan().NextOrigin)
	m2.stale = true
	if _, err := e2.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); !errors.Is(err, ErrNoHead) {
		t.Fatalf("%v", err)
	}
	if Frozen(e2.openAggregate()) {
		t.Fatal("frozen")
	}
}

// N15: the abandonment is blocked while a witness that was sent the statement is disabled (not asked), or now answers that it does not accept
// the successor; a witness that was never sent it and refuses does not block.
func TestAbandonIsBlockedWhenAWitnessThatWasSentTheStatementCannotBeAsked(t *testing.T) {
	e, m, _, plan := partialStart(t)
	m.failClose = nil
	// w1 recorded the statement; its configuration changed afterwards: it no longer declares the successor
	m.ws[0].declared = nil
	err := e.coll.AbandonAggregateEpochStart(bg, "shop", "admin")
	// w1 answers "already recorded" is no longer possible (CloseLog repeat is checked before the declaration), so make it refuse
	if err == nil {
		// the repeat of an accepted statement is answered before the declaration is looked at: it says recorded
		t.Fatal("abandoned although w1 recorded the statement")
	}
	if !errors.Is(err, ErrAbandonRefused) {
		t.Fatalf("%v", err)
	}
	// w1 disabled: not asked, so blocked, whatever the others say
	m.disabled = map[string]bool{"w1.example": true}
	err = e.coll.AbandonAggregateEpochStart(bg, "shop", "admin")
	if !errors.Is(err, ErrAbandonRefused) || !strings.Contains(err.Error(), "disabled or removed") || !Frozen(e.openAggregate()) {
		t.Fatalf("%v", err)
	}
	_ = plan
}

func TestAbandonTreatsARefusalOfAWitnessThatWasSentTheStatementAsUnknown(t *testing.T) {
	// the start froze the log, sent to w1 only, and nothing was recorded (w1's close failed): w1 now does not declare the successor
	e := newEnv(t, newChain(1, 3))
	e.round()
	m := e.witnessed(3)
	m.threshold = 3
	m.cosignAll(e.openAggregate())
	plan := e.plan()
	declare(m, plan.NextOrigin)
	m.failClose = map[string]bool{"w1.example": true, "w2.example": true, "w3.example": true}
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); !errors.Is(err, ErrTooFewAccepted) {
		t.Fatalf("%v", err)
	}
	if got := frozenSent(e.openAggregate().Detail); len(got) != 3 {
		t.Fatalf("the record of the witnesses: %v", got)
	}
	m.failClose = nil
	m.ws[1].declared = nil // w2 was sent the statement and now refuses the dry run with 403: not known whether it recorded it before
	err := e.coll.AbandonAggregateEpochStart(bg, "shop", "admin")
	if !errors.Is(err, ErrAbandonRefused) || !strings.Contains(err.Error(), "w2.example") || !Frozen(e.openAggregate()) {
		t.Fatalf("%v", err)
	}
	m.ws[1].declared = []string{plan.NextOrigin}
	if err := e.coll.AbandonAggregateEpochStart(bg, "shop", "admin"); err != nil {
		t.Fatal(err)
	}
	if Frozen(e.openAggregate()) {
		t.Fatal("still frozen")
	}
}

// N13: the epoch view shows the freeze and its head, and the REST wrappers of abandon and resend validate and answer.
func TestTheEpochViewShowsTheFreezeAndTheRequestsOfAbandonAndResendAreChecked(t *testing.T) {
	e, m, old, _ := partialStart(t)
	_ = m
	v, err := e.coll.AggregateEpoch(bg, "shop")
	if err != nil || !v.Frozen || v.FrozenHead == nil || !strings.HasPrefix(*v.FrozenHead, itoa(old.Size)+":") {
		t.Fatalf("%+v %v", v, err)
	}
	if _, err := e.coll.AbandonAggregateEpochRequest(bg, "shop", "admin", api.LedgerAggregateEpochAbandonRequest{Reason: "r", Confirm: "other"}); err == nil || !strings.Contains(err.Error(), "not valid") {
		t.Fatalf("%v", err)
	}
	// w1 recorded the statement: the abandonment is a 409 problem and the log stays frozen
	if _, err := e.coll.AbandonAggregateEpochRequest(bg, "shop", "admin", api.LedgerAggregateEpochAbandonRequest{Reason: "r", Confirm: "shop"}); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("%v", err)
	}
	if !Frozen(e.openAggregate()) {
		t.Fatal("unfrozen")
	}
	// a database with no start under way: not frozen
	e2 := newEnv(t, newChain(1, 3))
	e2.round()
	e2.witnessed(2)
	v2, err := e2.coll.AggregateEpoch(bg, "shop")
	if err != nil || v2.Frozen || v2.FrozenHead != nil {
		t.Fatalf("%+v %v", v2, err)
	}
	if _, err := e2.coll.AbandonAggregateEpochRequest(bg, "shop", "admin", api.LedgerAggregateEpochAbandonRequest{Reason: "r", Confirm: "shop"}); err == nil {
		t.Fatal("abandoned a start that is not under way")
	}
}
