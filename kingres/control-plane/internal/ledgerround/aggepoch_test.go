// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerround

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// ---- witnesses in memory, built on the library: the decisions are the ones a real witness takes ----

type memWitness struct {
	name     string
	priv     ed25519.PrivateKey
	declared []string // successors declared in its configuration, for every log it follows
	states   map[string]*witness.State
	logs     map[string]*witness.Log
	pub      []ed25519.PublicKey
}

type memWitnesses struct {
	mu        sync.Mutex
	e         *env
	ws        []*memWitness
	threshold int
	refuse    bool
	// failClose makes EpochClose fail for these witnesses while the dry run still says yes (a witness that goes away between the two)
	failClose map[string]bool
	// failCheck makes the dry run not get an answer from these witnesses
	failCheck map[string]bool
	// stale makes every head Stale (cosigned longer ago than the maximum age); disabled leaves witnesses out of EpochHeads (and of EpochCheck)
	stale    bool
	disabled map[string]bool
	// checks counts the dry runs, closes the closing statements that reached a witness
	checks, closes int
}

func (m *memWitnesses) add(name string, seed byte, origin string) *memWitness {
	s := make([]byte, 32)
	for i := range s {
		s[i] = seed
	}
	w := &memWitness{name: name, priv: ed25519.NewKeyFromSeed(s), states: map[string]*witness.State{}, logs: map[string]*witness.Log{}}
	for _, k := range m.e.keys.signers {
		w.pub = append(w.pub, k.Public())
	}
	w.logs[origin] = &witness.Log{Origin: origin, Keys: w.pub, Epochs: true}
	m.ws = append(m.ws, w)
	return w
}

func (w *memWitness) logFor(origin string) *witness.Log {
	if l := w.logs[origin]; l != nil {
		cp := *l
		cp.Successors = w.declared
		return &cp
	}
	if st := w.states[origin]; st != nil {
		if l, err := witness.LogOf(st); err == nil {
			return l
		}
	}
	return nil
}

func (w *memWitness) cosigner() witness.Cosigner {
	c, _ := witness.NewCosigner(w.name, w.priv.Public().(ed25519.PublicKey))
	return c
}

// cosign makes this witness cosign the newest checkpoint of the log, as the service of the publisher would: old size, proof, request.
func (m *memWitnesses) cosign(w *memWitness, l ledgerpub.LogRow) error {
	cp, err := m.e.store.LatestCheckpoint(bg, l.ID)
	if err != nil {
		return err
	}
	var old uint64
	if st := w.states[l.Origin]; st != nil {
		old = st.Size
	}
	rd, err := ledgerlog.NewReader(bg, m.e.store.Tiles(l.ID, 0), uint64(cp.Size))
	if err != nil {
		return err
	}
	var proof [][32]byte
	if old > 0 && old < uint64(cp.Size) {
		p, err := rd.ConsistencyProof(old)
		if err != nil {
			return err
		}
		for _, h := range p {
			proof = append(proof, [32]byte(h))
		}
	}
	body, err := witness.EncodeAddRequest(old, proof, cp.Note)
	if err != nil {
		return err
	}
	req, err := witness.ParseAddRequest(body)
	if err != nil {
		return err
	}
	d := witness.AddCheckpoint(w.logFor(l.Origin), w.states[l.Origin], req, m.e.now)
	if !d.Cosign {
		return errors.New("refused: " + d.Reason)
	}
	c, _ := witness.Sign(w.priv, w.name, d.Text, d.Next.CosignedAt)
	full, _ := witness.Attach(req.Raw, []witness.Cosignature{c})
	d.Next.Note = string(full)
	w.states[l.Origin] = d.Next
	return nil
}

func (m *memWitnesses) cosignAll(l ledgerpub.LogRow) {
	m.e.t.Helper()
	for _, w := range m.ws {
		if err := m.cosign(w, l); err != nil {
			m.e.t.Fatalf("%s: %v", w.name, err)
		}
	}
}

func (m *memWitnesses) EpochHeads(_ context.Context, origin string, _ []ed25519.PublicKey) ([]EpochHead, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []EpochHead
	for _, w := range m.ws {
		if m.disabled[w.name] {
			continue
		}
		h := EpochHead{Witness: w.name, Stale: m.stale}
		if st := w.states[origin]; st == nil {
			h.None = true
		} else {
			r := st.RootHash()
			h.Size, h.Root = int64(st.Size), r[:]
		}
		out = append(out, h)
	}
	return out, m.threshold, nil
}

func (m *memWitnesses) EpochClose(_ context.Context, name string, statement []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failClose[name] {
		return fmt.Errorf("%w: the witness %s did not answer", ErrWitnessUnknown, name)
	}
	m.closes++
	for _, w := range m.ws {
		if w.name != name {
			continue
		}
		n, err := witness.NoteText(statement)
		if err != nil {
			return err
		}
		c, err := witness.ParseClosing(n)
		if err != nil {
			return err
		}
		d := witness.CloseLog(w.logFor(c.Old), w.states[c.Old], w.states[c.New], statement, m.e.now)
		if d.Status != 200 {
			return errors.New("the witness " + name + " refused: " + d.Reason)
		}
		if d.Next != nil {
			w.states[d.Next.Origin] = d.Next
		}
		if d.Also != nil {
			w.states[d.Also.Origin] = d.Also
		}
		return nil
	}
	return errors.New("no such witness")
}

func (e *env) witnessed(n int) *memWitnesses {
	m := &memWitnesses{e: e, threshold: n}
	agg := e.aggregateLog()
	for i := 0; i < n; i++ {
		m.add("w"+string(rune('1'+i))+".example", byte(30+i), agg.Origin)
	}
	e.coll.cfg.EpochWitnesses = m
	return m
}

func (e *env) openAggregate() ledgerpub.LogRow {
	e.t.Helper()
	l := openAggregate(e.logs(), "shop")
	if l == nil {
		e.t.Fatal("no open aggregate log")
	}
	return *l
}

func (e *env) plan() AggregateEpochPlan {
	e.t.Helper()
	p, err := e.coll.PlanAggregateEpoch(bg, "shop")
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func declare(m *memWitnesses, origin string) {
	for _, w := range m.ws {
		w.declared = append(w.declared, origin)
	}
}

// ---- tests ----

func TestANewEpochOfTheAggregateLogIsAcceptedByTheWitnessesAndCarriesTheClosingLines(t *testing.T) {
	a := newChain(1, 3)
	e := newEnv(t, a)
	e.round()
	a.add(4)
	e.round()
	m := e.witnessed(3)
	old := e.openAggregate()
	m.cosignAll(old)
	plan := e.plan()
	if plan.Epoch != 1 || plan.NextEpoch != 2 || plan.Origin != old.Origin || plan.NextOrigin == old.Origin {
		t.Fatalf("%+v", plan)
	}
	var cid [32]byte
	cid[0] = 7
	want, _ := ledgerlog.AggregateOrigin(testPrefix, ledgerlog.AggregateIDEpoch(cid, "shop", 2))
	if plan.NextOrigin != want {
		t.Fatalf("planned %s, expected %s", plan.NextOrigin, want)
	}
	declare(m, plan.NextOrigin)
	res, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "the database was restored", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Accepted) != 3 || len(res.Behind) != 0 || res.NextOrigin != plan.NextOrigin || res.ClosingSize != old.Size {
		t.Fatalf("%+v", res)
	}
	// the old log is closed (and stays served), the new one is open, empty, epoch 2
	rows := e.logs()
	var oldRow, newRow *ledgerpub.LogRow
	for i := range rows {
		switch rows[i].Origin {
		case old.Origin:
			oldRow = &rows[i]
		case plan.NextOrigin:
			newRow = &rows[i]
		}
	}
	if oldRow == nil || oldRow.State != ledgerpub.StateClosed || newRow == nil || newRow.State != ledgerpub.StateActive || newRow.Epoch != 2 || newRow.Size != 0 {
		t.Fatalf("%+v %+v", oldRow, newRow)
	}
	// the next round builds the new log from its first leaf; its checkpoint carries the lines of the closing statement
	a.add(2)
	e.round()
	cur := e.openAggregate()
	if cur.Origin != plan.NextOrigin || cur.Size < 1 {
		t.Fatalf("%+v", cur)
	}
	cp := e.verifyLog(cur, e.keys.signers...)
	if len(cp.Extensions) != 2 || cp.Extensions[0] != "epoch 2" || !strings.HasPrefix(cp.Extensions[1], "closes "+old.Origin+" ") {
		t.Fatalf("%v", cp.Extensions)
	}
	// the witnesses cosign it from size 0, with those lines; and again when it grows (the lines stay)
	m.cosignAll(cur)
	a.add(1)
	e.round()
	cur = e.openAggregate()
	m.cosignAll(cur)
	cps, _ := e.store.LatestCheckpoint(bg, cur.ID)
	note := string(cps.Note)
	for _, w := range m.ws {
		full, err := witness.Attach(cps.Note, cosigsOf(t, w.states[cur.Origin].Note))
		if err != nil {
			t.Fatal(err)
		}
		note = string(full)
	}
	pol := witness.Policy{Threshold: 3, MaxAge: time.Hour}
	for _, w := range m.ws {
		pol.Witnesses = append(pol.Witnesses, w.cosigner())
	}
	var all []witness.Cosignature
	for _, w := range m.ws {
		all = append(all, cosigsOf(t, w.states[cur.Origin].Note)...)
	}
	full, err := witness.Attach(cps.Note, all)
	if err != nil {
		t.Fatal(err)
	}
	o, err := pol.EvaluateNote(full, e.now, true)
	if err != nil || !o.Met || o.Counted != 3 {
		t.Fatalf("%+v %v %s", o, err, note)
	}
}

func cosigsOf(t *testing.T, note string) []witness.Cosignature {
	t.Helper()
	// the lines of the witness are the 72 byte ones: parse the note through the library
	valid := []witness.Cosignature{}
	for _, l := range strings.Split(note, "\n") {
		if !strings.HasPrefix(l, "— ") {
			continue
		}
		cs, err := witness.ParseLines([]byte(l + "\n"))
		if err == nil {
			valid = append(valid, cs...)
		}
	}
	return valid
}

func TestAnEpochThatNoWitnessAcceptsChangesNothing(t *testing.T) {
	a := newChain(1, 3)
	e := newEnv(t, a)
	e.round()
	m := e.witnessed(3)
	old := e.openAggregate()
	m.cosignAll(old)
	// the successor is not declared at any witness
	before := len(e.logs())
	_, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if !errors.Is(err, ErrEpochRefused) || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("%v", err)
	}
	if len(e.logs()) != before || e.openAggregate().ID != old.ID || e.openAggregate().State != ledgerpub.StateActive {
		t.Fatal("a refused start changed the logs")
	}
	// and the witnesses did not close anything
	for _, w := range m.ws {
		if w.states[old.Origin].Closed != nil {
			t.Fatal("a witness closed the log")
		}
	}
}

func TestWithoutWitnessesThereIsNoEpoch(t *testing.T) {
	e := newEnv(t, newChain(1, 3))
	e.round()
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); !errors.Is(err, ErrNoWitnesses) {
		t.Fatalf("%v", err)
	}
	if _, err := e.coll.StartAggregateEpoch(bg, "nope", "restore", "r", "admin"); !errors.Is(err, ErrNoAggregate) {
		t.Fatalf("%v", err)
	}
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "bogus", "r", "admin"); err == nil {
		t.Fatal("a kind that is not one")
	}
	m := e.witnessed(2)
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); !errors.Is(err, ErrNoHead) {
		t.Fatalf("no witness holds a checkpoint: %v", err)
	}
	_ = m
}

func TestAWitnessThatHoldsAnotherHeadStaysBehind(t *testing.T) {
	a := newChain(1, 3)
	e := newEnv(t, a)
	e.round()
	m := e.witnessed(3)
	m.threshold = 2
	first := e.openAggregate()
	// w3 cosigned the first checkpoint only; the others the next as well
	if err := m.cosign(m.ws[2], first); err != nil {
		t.Fatal(err)
	}
	a.add(5)
	e.round()
	cur := e.openAggregate()
	for _, w := range m.ws[:2] {
		if err := m.cosign(w, cur); err != nil {
			t.Fatal(err)
		}
	}
	declare(m, e.plan().NextOrigin)
	res, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Accepted) != 2 || len(res.Behind) != 1 || res.Behind[0] != "w3.example" {
		t.Fatalf("%+v", res)
	}
	// k = 3 with the best head held by two: refused, nothing changed
	e2 := newEnv(t, newChain(1, 3))
	e2.round()
	m2 := e2.witnessed(3)
	f := e2.openAggregate()
	if err := m2.cosign(m2.ws[2], f); err != nil {
		t.Fatal(err)
	}
	e2.coll.cfg.EpochWitnesses.(*memWitnesses).ws[2].states = map[string]*witness.State{}
	if _, err := e2.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); !errors.Is(err, ErrNoHead) {
		t.Fatalf("%v", err)
	}
	e3 := newEnv(t, newChain(1, 3))
	e3.round()
	m3 := e3.witnessed(3)
	g := e3.openAggregate()
	if err := m3.cosign(m3.ws[0], g); err != nil {
		t.Fatal(err)
	}
	if _, err := e3.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); !errors.Is(err, ErrHeadNotHeld) {
		t.Fatalf("one witness of three holds a head, the policy needs three: %v", err)
	}
}

// A start that is repeated, or that is interrupted at any step, ends in the same state: one successor, the old log closed.
func TestAStartIsIdempotentAndResumesAfterACrashAtEveryStep(t *testing.T) {
	for _, point := range []string{"", "after-witnesses", "after-close"} {
		a := newChain(1, 3)
		e := newEnv(t, a)
		e.round()
		m := e.witnessed(3)
		old := e.openAggregate()
		m.cosignAll(old)
		plan := e.plan()
		declare(m, plan.NextOrigin)
		crashed := false
		e.coll.cfg.Hook = func(p string) error {
			if p == point && !crashed {
				crashed = true
				return errors.New("crash at " + p)
			}
			return nil
		}
		_, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
		if point != "" && err == nil {
			t.Fatalf("%s: no crash", point)
		}
		if point == "after-close" {
			// the old log is closed and there is no successor yet: the plan says the start waits
			if p := e.plan(); !p.Waiting || !p.ClosingKnown || p.NextOrigin != plan.NextOrigin {
				t.Fatalf("%+v", p)
			}
		}
		res, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
		if err != nil {
			t.Fatalf("%s: %v", point, err)
		}
		if point != "" && res.NextOrigin != plan.NextOrigin {
			t.Fatalf("%s: %+v", point, res)
		}
		// repeated once more: the epoch that was begun has no checkpoint yet, so nothing happens and no epoch is skipped
		if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); err != nil {
			t.Fatal(err)
		}
		n, open := 0, 0
		for _, l := range e.logs() {
			if l.Kind == ledgerpub.KindAggregate {
				n++
				if l.State != ledgerpub.StateClosed {
					open++
					if l.Origin != plan.NextOrigin || l.Epoch != 2 || !strings.HasPrefix(l.Detail, epochMark+old.Origin+" ") {
						t.Fatalf("%s: %+v", point, l)
					}
				}
			}
		}
		if n != 2 || open != 1 {
			t.Fatalf("%s: %d aggregate logs, %d open", point, n, open)
		}
	}
}

// The old log is closed here only after a witness accepted: a version that closes it first leaves the database without an open log when
// every witness refuses (the mutant that this test is written against).
func TestTheOldLogStaysOpenWhenEveryWitnessRefuses(t *testing.T) {
	e := newEnv(t, newChain(1, 3))
	e.round()
	m := e.witnessed(2)
	m.cosignAll(e.openAggregate())
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); err == nil {
		t.Fatal("the witnesses did not declare the successor")
	}
	open := openAggregate(e.logs(), "shop")
	if open == nil || open.Epoch != 1 {
		t.Fatalf("the old log was closed before a witness accepted: %+v", open)
	}
	// and rounds go on as before
	e.round()
}

// N2: a repeat of the start while the new log has no checkpoint resends the statement to the witnesses that did not record it.
func TestARepeatResendsTheStatementToTheWitnessesThatAreBehind(t *testing.T) {
	e := newEnv(t, newChain(1, 3))
	e.round()
	m := e.witnessed(3)
	m.threshold = 2
	old := e.openAggregate()
	m.cosignAll(old)
	plan := e.plan()
	m.ws[0].declared = []string{plan.NextOrigin}
	m.ws[1].declared = []string{plan.NextOrigin}
	res, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if err != nil || len(res.Accepted) != 2 || len(res.Behind) != 1 || len(res.Resent) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if m.ws[2].states[old.Origin].Closed != nil {
		t.Fatal("w3 recorded a statement it did not accept")
	}
	// repeated while w3 still has not declared the successor: sent again, still behind, nothing created twice
	n := len(e.logs())
	res, err = e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if err != nil || len(res.Resent) != 2 || len(res.Behind) != 1 || res.Behind[0] != "w3.example" || len(e.logs()) != n {
		t.Fatalf("%+v %v", res, err)
	}
	m.ws[2].declared = []string{plan.NextOrigin}
	res, err = e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin")
	if err != nil || len(res.Resent) != 3 || len(res.Behind) != 0 || len(e.logs()) != n {
		t.Fatalf("%+v %v", res, err)
	}
	if st := m.ws[2].states[old.Origin]; st == nil || st.Closed == nil || st.Closed.Successor != plan.NextOrigin {
		t.Fatalf("the resend did not reach w3: %+v", st)
	}
}

// N4: with no threshold the witnesses must agree on the head, the request must name it, and every witness must accept.
func TestWithNoThresholdTheHeadMustBeAgreedAndConfirmed(t *testing.T) {
	e := newEnv(t, newChain(1, 3))
	e.round()
	m := e.witnessed(2)
	m.threshold = 0
	old := e.openAggregate()
	m.cosignAll(old)
	plan := e.plan()
	declare(m, plan.NextOrigin)
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); !errors.Is(err, ErrHeadNotConfirmed) {
		t.Fatalf("not confirmed: %v", err)
	}
	if _, err := e.coll.StartAggregateEpochConfirmed(bg, "shop", "restore", "r", "admin", "1:"+strings.Repeat("0", 64)); !errors.Is(err, ErrHeadNotConfirmed) {
		t.Fatalf("another head: %v", err)
	}
	if e.openAggregate().ID != old.ID {
		t.Fatal("a refusal changed the logs")
	}
	head := fmt.Sprintf("%d:%x", old.Size, old.Root)
	res, err := e.coll.StartAggregateEpochConfirmed(bg, "shop", "restore", "r", "admin", head)
	if err != nil || len(res.Accepted) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	// heads that differ: refused whatever is confirmed
	a := newChain(1, 3)
	e2 := newEnv(t, a)
	e2.round()
	m2 := e2.witnessed(2)
	m2.threshold = 0
	first := e2.openAggregate()
	if err := m2.cosign(m2.ws[0], first); err != nil {
		t.Fatal(err)
	}
	a.add(5)
	e2.round()
	if err := m2.cosign(m2.ws[1], e2.openAggregate()); err != nil {
		t.Fatal(err)
	}
	declare(m2, e2.plan().NextOrigin)
	cur := e2.openAggregate()
	if _, err := e2.coll.StartAggregateEpochConfirmed(bg, "shop", "restore", "r", "admin", fmt.Sprintf("%d:%x", cur.Size, cur.Root)); !errors.Is(err, ErrHeadNotAgreed) {
		t.Fatalf("heads that differ: %v", err)
	}
	// with a threshold, a confirmation that names another head is refused too
	e3 := newEnv(t, newChain(1, 3))
	e3.round()
	m3 := e3.witnessed(2)
	m3.cosignAll(e3.openAggregate())
	declare(m3, e3.plan().NextOrigin)
	if _, err := e3.coll.StartAggregateEpochConfirmed(bg, "shop", "restore", "r", "admin", "1:"+strings.Repeat("a", 64)); !errors.Is(err, ErrHeadNotConfirmed) {
		t.Fatalf("%v", err)
	}
}

// N5: the signed closing statement is kept with the closed log, names the head and the new origin, and is signed by a key of the cluster.
func TestTheClosingStatementIsKeptSignedWithTheClosedLog(t *testing.T) {
	e := newEnv(t, newChain(1, 3))
	e.round()
	m := e.witnessed(2)
	old := e.openAggregate()
	m.cosignAll(old)
	plan := e.plan()
	declare(m, plan.NextOrigin)
	if _, err := e.coll.StartAggregateEpoch(bg, "shop", "restore", "r", "admin"); err != nil {
		t.Fatal(err)
	}
	var closed ledgerpub.LogRow
	for _, l := range e.logs() {
		if l.Origin == old.Origin {
			closed = l
		}
	}
	note, ok := ledgerpub.ClosingNote(closed.Detail)
	if !ok {
		t.Fatalf("no statement in %q", closed.Detail)
	}
	if err := witness.VerifyLogNote(&witness.Log{Origin: old.Origin, Keys: []ed25519.PublicKey{e.keys.signers[0].Public()}}, note); err != nil {
		t.Fatalf("the kept statement is not signed by a key of the cluster: %v", err)
	}
	text, err := witness.NoteText(note)
	if err != nil {
		t.Fatal(err)
	}
	cl, err := witness.ParseClosing(text)
	if err != nil || cl.Old != old.Origin || cl.New != plan.NextOrigin || int64(cl.Size) != old.Size || cl.Epoch != 2 || string(cl.Root[:]) != string(old.Root) {
		t.Fatalf("%+v %v", cl, err)
	}
	// and the one that the witnesses recorded is this one
	if st := m.ws[0].states[old.Origin]; st == nil || st.Closed == nil || st.Closed.Successor != plan.NextOrigin {
		t.Fatalf("%+v", st)
	}
}

func TestAConfirmHeadThatIsNotSizeColonRootIsRefused(t *testing.T) {
	e := newEnv(t, newChain(1, 3))
	e.round()
	for _, bad := range []string{"5", "5:abc", "x:" + strings.Repeat("a", 64), "5:" + strings.Repeat("A", 64)} {
		_, err := e.coll.StartAggregateEpochRequest(bg, "shop", "admin", api.LedgerAggregateEpochRequest{Kind: "restore", Reason: "r", Confirm: "shop", ConfirmHead: bad})
		if err == nil || !strings.Contains(err.Error(), "not valid") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// EpochCheck is the dry run: the decision of the library on a copy of nothing (CloseLog writes nowhere).
func (m *memWitnesses) EpochCheck(_ context.Context, name string, statement []byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checks++
	for _, w := range m.ws {
		if w.name != name {
			continue
		}
		if m.failCheck[name] {
			return false, fmt.Errorf("%w: %s", ErrWitnessUnknown, name)
		}
		n, err := witness.NoteText(statement)
		if err != nil {
			return false, err
		}
		c, err := witness.ParseClosing(n)
		if err != nil {
			return false, err
		}
		d := witness.CloseLog(w.logFor(c.Old), w.states[c.Old], w.states[c.New], statement, m.e.now)
		if d.Status == 403 {
			return false, fmt.Errorf("%w: %s", ErrWitnessNotDeclared, d.Reason)
		}
		if d.Status != 200 {
			return false, errors.New("the witness " + name + " would refuse: " + d.Reason)
		}
		return d.Next == nil, nil
	}
	return false, errors.New("no such witness")
}
