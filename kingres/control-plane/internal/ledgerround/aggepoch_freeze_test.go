// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerround

import (
	"errors"
	"strings"
	"testing"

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
	row.Detail = withFreeze(row.Detail, "7:"+strings.Repeat("ab", 32))
	if !Frozen(row) {
		t.Fatal("not frozen")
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
