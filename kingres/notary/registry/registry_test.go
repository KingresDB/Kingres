// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package registry

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestMerkleProofs(t *testing.T) {
	for n := 1; n <= 40; n++ {
		var ls []Hash
		for i := 0; i < n; i++ {
			ls = append(ls, LeafHash([]byte{byte(i)}))
		}
		root := Root(ls)
		for i := 0; i < n; i++ {
			p, err := InclusionPath(i, ls)
			if err != nil {
				t.Fatal(err)
			}
			if err := VerifyInclusion(ls[i], uint64(i), uint64(n), p, root); err != nil {
				t.Fatalf("n=%d i=%d: %v", n, i, err)
			}
			if i > 0 && VerifyInclusion(ls[i-1], uint64(i), uint64(n), p, root) == nil {
				t.Fatalf("n=%d i=%d: a wrong leaf verified", n, i)
			}
			if len(p) > 0 && VerifyInclusion(ls[i], uint64(i), uint64(n), p[:len(p)-1], root) == nil {
				t.Fatalf("n=%d i=%d: a short path verified", n, i)
			}
		}
	}
	// RFC 6962 known value: the root of one leaf is its leaf hash; of the empty tree sha256("")
	if Root(nil) != sha256.Sum256(nil) {
		t.Fatal("empty root")
	}
}

func TestSubmitExtendsAndRefuses(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(20)
	r := mustNew(t, Genesis{Logs: []LogConfig{l.config()}})
	empty := r.StateHash()

	expectOK(t, r, 1, l.submit(t, 0, 3), "submit")
	e, _ := r.Lookup(l.origin)
	if e.State.Size != 3 || e.Height != 1 || r.StateHash() == empty {
		t.Fatalf("head not registered: %+v", e.State)
	}
	expectOK(t, r, 2, l.submit(t, 3, 11), "submit")
	expectOK(t, r, 3, l.submit(t, 11, 11), "noop") // idempotent repeat
	expectOK(t, r, 4, l.submit(t, 11, 12), "submit")

	// a stale old size: the answer carries the registered size
	res := expectCode(t, r, l.submit(t, 3, 15), http.StatusConflict)
	if res.Data != "12" {
		t.Fatalf("stored size not reported: %+v", res)
	}
	// rollback: an older checkpoint
	expectCode(t, r, l.submit(t, 12, 5), http.StatusBadRequest)
	// not an extension: a log with the same prefix of 5 leaves, then other ones
	f := l.fork(5, "b")
	f.grow(10)
	expectCode(t, r, f.submit(t, 12, 15), http.StatusUnprocessableEntity)
	// a proof that does not fit
	expectCode(t, r, l.badProofSubmit(12, 14), http.StatusUnprocessableEntity)
	// a signature of another key
	o := newLog(t, "kingres.test/other", "x")
	o.priv = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	o.origin = l.origin
	o.leaves = l.leaves
	expectCode(t, r, o.submit(t, 12, 14), http.StatusForbidden)
	// an origin nobody registered
	u := newLog(t, "kingres.test/unknown", "u")
	u.grow(3)
	expectCode(t, r, u.submit(t, 0, 3), http.StatusNotFound)
	// garbage
	expectCode(t, r, []byte("{"), CodeMalformed)
	expectCode(t, r, []byte(`{"v":1,"kind":"submit","x":1}`), CodeMalformed)
	expectCode(t, r, []byte(`{"v":2,"kind":"submit"}`), CodeMalformed)
	expectCode(t, r, append(l.submit(t, 12, 13), []byte(` {}`)...), CodeMalformed)
	expectCode(t, r, bytes.Repeat([]byte{'a'}, MaxTxSize+1), CodeTooLarge)
}

func TestEquivocationIsASuccessfulRecordAndFreezesTheLog(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(30)
	r := mustNew(t, Genesis{Logs: []LogConfig{l.config()}})
	expectOK(t, r, 1, l.submit(t, 0, 10), "submit")

	f := l.fork(4, "evil")
	f.grow(20)
	// the second history at the registered size: the submission is refused and leaves no record by itself
	expectCode(t, r, f.submit(t, 10, 10), http.StatusUnprocessableEntity)
	if e, _ := r.Lookup(l.origin); e.Equivocation != nil {
		t.Fatal("a refused submission left a record")
	}
	// a report with one note is compared with the registered head
	expectCode(t, r, l.report(l.note(10)), CodeEvidence) // the same note is not a conflict
	expectCode(t, r, l.report(f.note(11)), CodeEvidence) // another size is not a conflict
	expectOK(t, r, 5, l.report(f.note(10)), "equivocation")
	e, _ := r.Lookup(l.origin)
	if e.Equivocation == nil || e.Equivocation.Size != 10 || e.Equivocation.Height != 5 {
		t.Fatalf("equivocation not recorded: %+v", e.Equivocation)
	}
	n1, _ := base64.StdEncoding.DecodeString(e.Equivocation.Note1)
	n2, _ := base64.StdEncoding.DecodeString(e.Equivocation.Note2)
	if !bytes.Equal(n1, f.note(10)) || !bytes.Equal(n2, l.note(10)) {
		t.Fatal("both signed notes must be kept")
	}
	expectOK(t, r, 6, l.report(f.note(10)), "noop")
	// frozen: nothing is accepted any more
	expectCode(t, r, l.submit(t, 10, 12), CodeFrozen)
	// two notes carry the evidence alone, for another log
	m := newLog(t, "kingres.test/log2", "m")
	m.grow(9)
	r2 := mustNew(t, Genesis{Logs: []LogConfig{m.config()}})
	g := m.fork(2, "g")
	g.grow(9)
	expectOK(t, r2, 1, m.report(m.note(7), g.note(7)), "equivocation")
	expectCode(t, r2, m.report(m.note(7), m.note(7)), CodeEvidence)
}

func TestRefusalRecordsAreBoundedAndNeverFreeze(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(60)
	r := mustNew(t, Genesis{Logs: []LogConfig{l.config()}})
	expectOK(t, r, 1, l.submit(t, 0, 10), "submit")
	// a failed proof at a larger size is recorded as a claim
	for i := 0; i < MaxRefusalsPerLog; i++ {
		expectOK(t, r, int64(2+i), l.refusalReport(10, 20+i), "refusal")
	}
	expectCode(t, r, l.refusalReport(10, 40), CodeEvidence) // the cap
	e, _ := r.Lookup(l.origin)
	if len(e.Refusals) != MaxRefusalsPerLog || e.Equivocation != nil {
		t.Fatalf("refusals %d equivocation %v", len(e.Refusals), e.Equivocation)
	}
	// the log still takes an honest extension
	expectOK(t, r, 30, l.submit(t, 10, 50), "submit")
	// a replay of an older public note is no evidence (old size above the size is not a fork)
	expectCode(t, r, l.refusalReport(50, 10), CodeEvidence)
	// an honest submission is not a refusal
	expectOK(t, r, 31, l.submit(t, 50, 55), "submit")
}

func TestEpochClosingFollowsTheWitnessRules(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(30)
	cfg := l.config()
	cfg.Epochs = true
	cfg.Successors = []string{"kingres.test/log1.2"}
	r := mustNew(t, Genesis{Logs: []LogConfig{cfg}})
	expectOK(t, r, 1, l.submit(t, 0, 9), "submit")

	// nothing but the head the registry holds can be closed
	expectCode(t, r, l.closing(8, 2, "kingres.test/log1.2", l.priv), http.StatusUnprocessableEntity)
	// an undeclared successor, a wrong epoch number, a statement signed by another key
	expectCode(t, r, l.closing(9, 2, "kingres.test/elsewhere", l.priv), http.StatusForbidden)
	expectCode(t, r, l.closing(9, 3, "kingres.test/log1.2", l.priv), http.StatusUnprocessableEntity)
	expectCode(t, r, l.closing(9, 2, "kingres.test/log1.2", ed25519.NewKeyFromSeed(bytes.Repeat([]byte{3}, 32))), http.StatusForbidden)
	expectOK(t, r, 2, l.closing(9, 2, "kingres.test/log1.2", l.priv), "close")
	expectOK(t, r, 3, l.closing(9, 2, "kingres.test/log1.2", l.priv), "noop")
	// the closed log does not grow
	expectCode(t, r, l.submit(t, 9, 12), http.StatusUnprocessableEntity)

	// one successor per closed log: no other name is accepted now
	expectCode(t, r, l.closing(9, 2, "kingres.test/other.2", l.priv), http.StatusUnprocessableEntity)

	// the successor exists with the inherited key; its first checkpoint must name the statement
	s := l.fork(0, "second")
	s.origin = "kingres.test/log1.2"
	s.grow(10)
	closes := fmt.Sprintf("closes %s 9 %s", l.origin, b64Root(Root(l.leaves[:9])))
	expectCode(t, r, s.submit(t, 0, 4), http.StatusUnprocessableEntity)
	expectCode(t, r, s.submit(t, 0, 4, "epoch 2"), http.StatusUnprocessableEntity)
	expectOK(t, r, 4, s.submit(t, 0, 4, "epoch 2", closes), "submit")
	expectOK(t, r, 5, s.submit(t, 4, 8, "epoch 2", closes), "submit")
	// the lines may not change later
	expectCode(t, r, s.submit(t, 8, 9, "epoch 3"), http.StatusUnprocessableEntity)
	expectOK(t, r, 6, s.submit(t, 8, 9, "epoch 2"), "submit") // as at a witness, the closes line may be dropped later
	e, _ := r.Lookup(s.origin)
	if e.State.Epoch != 2 || e.State.Predecessor == nil || !e.State.Predecessor.Satisfied {
		t.Fatalf("successor state %+v", e.State)
	}
	// a log that was never closed may not claim an epoch
	l2 := newLog(t, "kingres.test/log9", "z")
	l2.grow(5)
	r3 := mustNew(t, Genesis{Logs: []LogConfig{l2.config()}})
	expectCode(t, r3, l2.submit(t, 0, 3, "epoch 2", closes), http.StatusUnprocessableEntity)
}

func b64Root(h Hash) string { return base64.StdEncoding.EncodeToString(h[:]) }

func TestGenesisAndSuccessorRules(t *testing.T) {
	l := newLog(t, "kingres.test/a", "a")
	a := l.config()
	a.Epochs = true
	a.Successors = []string{"kingres.test/b"}
	b := newLog(t, "kingres.test/b", "b").config()
	if _, err := New(Genesis{Logs: []LogConfig{a, b}}); err == nil {
		t.Fatal("a successor that is a configured log must be refused")
	}
	if _, err := New(Genesis{Logs: []LogConfig{b, a}}); err == nil {
		t.Fatal("a successor that is a configured log must be refused in any order")
	}
	c := newLog(t, "kingres.test/c", "c").config()
	c.Epochs = true
	c.Successors = []string{"kingres.test/b"}
	if _, err := New(Genesis{Logs: []LogConfig{a, c}}); err == nil {
		t.Fatal("one successor belongs to one log")
	}
	if _, err := New(Genesis{Logs: []LogConfig{a, a}}); err == nil {
		t.Fatal("a repeated origin")
	}
	bad := a
	bad.Keys = []string{"AAAA"}
	if _, err := New(Genesis{Logs: []LogConfig{bad}}); err == nil {
		t.Fatal("a bad key")
	}
	noEpochs := a
	noEpochs.Epochs = false
	if _, err := New(Genesis{Logs: []LogConfig{noEpochs}}); err == nil {
		t.Fatal("successors need epochs")
	}
}

func members(n int) ([]Member, []ed25519.PrivateKey) {
	var ms []Member
	var ks []ed25519.PrivateKey
	for i := 0; i < n; i++ {
		seed := sha256.Sum256([]byte(fmt.Sprintf("member %d", i)))
		k := ed25519.NewKeyFromSeed(seed[:])
		ks = append(ks, k)
		ms = append(ms, Member{ID: fmt.Sprintf("m%d", i), Key: base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey))})
	}
	return ms, ks
}

func TestRegisterLogNeedsMoreThanTwoThirds(t *testing.T) {
	ms, ks := members(4)
	r := mustNew(t, Genesis{Members: ms})
	l := newLog(t, "kingres.test/new", "n")
	l.grow(5)
	cfg := l.config()
	vote := func(i int) Vote {
		return Vote{Member: ms[i].ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(ks[i], VoteMessage(cfg)))}
	}
	reg := func(votes ...Vote) []byte { return Tx{Kind: "register_log", Log: &cfg, Votes: votes}.Encode() }
	expectCode(t, r, reg(vote(0), vote(1)), CodeGovernance)
	// the same member twice counts once
	expectCode(t, r, reg(vote(0), vote(0), vote(1)), CodeGovernance)
	// a vote for another configuration
	other := cfg
	other.Epochs = true
	bad := Vote{Member: ms[2].ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(ks[2], VoteMessage(other)))}
	expectCode(t, r, reg(vote(0), vote(1), bad), CodeGovernance)
	// a stranger
	stranger := Vote{Member: "zz", Sig: vote(0).Sig}
	expectCode(t, r, reg(vote(0), vote(1), vote(2), stranger), CodeGovernance)
	expectOK(t, r, 7, reg(vote(0), vote(1), vote(2)), "register_log")
	expectCode(t, r, reg(vote(0), vote(1), vote(2)), CodeGovernance) // already registered
	expectOK(t, r, 8, l.submit(t, 0, 5), "submit")
}

func TestProofsOfEveryEntryReachTheStateHash(t *testing.T) {
	var logs []*tlog
	var cfgs []LogConfig
	for i := 0; i < 7; i++ {
		l := newLog(t, fmt.Sprintf("kingres.test/log%d", i), "p")
		l.grow(10)
		logs = append(logs, l)
		cfgs = append(cfgs, l.config())
	}
	r := mustNew(t, Genesis{Logs: cfgs})
	for i, l := range logs {
		expectOK(t, r, int64(i+1), l.submit(t, 0, 2+i), "submit")
	}
	root := r.StateHash()
	for _, l := range logs {
		p, err := r.Prove(l.origin)
		if err != nil {
			t.Fatal(err)
		}
		if p.Root != root {
			t.Fatal("proof root")
		}
		if err := VerifyInclusion(LeafHash(p.Leaf), p.Index, p.Size, p.Path, root); err != nil {
			t.Fatal(err)
		}
		bad := append([]byte(nil), p.Leaf...)
		bad[len(bad)-3] ^= 1
		if VerifyInclusion(LeafHash(bad), p.Index, p.Size, p.Path, root) == nil {
			t.Fatal("a changed entry verified")
		}
	}
	if _, err := r.Prove("kingres.test/none"); err == nil {
		t.Fatal("proof of an unknown origin")
	}
}

func TestMarshalRoundTripAndCloneKeepTheHash(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(20)
	cfg := l.config()
	cfg.Epochs = true
	cfg.Successors = []string{"kingres.test/log1.2"}
	r := mustNew(t, Genesis{Logs: []LogConfig{cfg}})
	expectOK(t, r, 1, l.submit(t, 0, 7), "submit")
	expectOK(t, r, 2, l.closing(7, 2, "kingres.test/log1.2", l.priv), "close")
	h := r.StateHash()
	u, err := Unmarshal(r.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if u.StateHash() != h || r.Clone().StateHash() != h {
		t.Fatal("hash changed by a round trip or a clone")
	}
	if !bytes.Equal(u.Marshal(), r.Marshal()) {
		t.Fatal("marshal is not canonical")
	}
	if _, err := Unmarshal([]byte(`{"version":1,"entries":[null]}`)); err == nil {
		t.Fatal("a null entry")
	}
	if _, err := Unmarshal([]byte(`{"version":9}`)); err == nil {
		t.Fatal("a wrong version")
	}
	// a clone does not share state
	c := r.Clone()
	s := l.fork(0, "second")
	s.origin = "kingres.test/log1.2"
	s.grow(3)
	closes := fmt.Sprintf("closes %s 7 %s", l.origin, b64Root(Root(l.leaves[:7])))
	expectOK(t, c, 3, s.submit(t, 0, 2, "epoch 2", closes), "submit")
	if r.StateHash() != h {
		t.Fatal("the clone changed the original")
	}
}

// TestCheckEqualsApply: for every transaction Check says what Apply does, and a refusal changes nothing.
func TestCheckEqualsApply(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(30)
	r := mustNew(t, Genesis{Logs: []LogConfig{l.config()}})
	txs := [][]byte{l.submit(t, 0, 4), l.submit(t, 4, 9), l.submit(t, 4, 12), l.badProofSubmit(9, 12), l.submit(t, 9, 5), []byte("x")}
	for i, tx := range txs {
		c := r.Check(tx)
		before := r.StateHash()
		a := r.Apply(int64(i+1), tx)
		if c != a {
			t.Fatalf("tx %d: check %+v apply %+v", i, c, a)
		}
		if !a.OK() && r.StateHash() != before {
			t.Fatalf("tx %d: a refused transaction changed the state", i)
		}
	}
}

func TestTwoThirdsBoundaryOfThreeMembers(t *testing.T) {
	ms, ks := members(3)
	r := mustNew(t, Genesis{Members: ms})
	l := newLog(t, "kingres.test/three", "n")
	cfg := l.config()
	vote := func(i int) Vote {
		return Vote{Member: ms[i].ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(ks[i], VoteMessage(cfg)))}
	}
	// exactly two thirds is not more than two thirds
	expectCode(t, r, Tx{Kind: "register_log", Log: &cfg, Votes: []Vote{vote(0), vote(1)}}.Encode(), CodeGovernance)
	expectOK(t, r, 1, Tx{Kind: "register_log", Log: &cfg, Votes: []Vote{vote(0), vote(1), vote(2)}}.Encode(), "register_log")
}

func TestASameSizeForkIsReportedAsEquivocationNotAsARefusal(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(20)
	r := mustNew(t, Genesis{Logs: []LogConfig{l.config()}})
	expectOK(t, r, 1, l.submit(t, 0, 10), "submit")
	f := l.fork(3, "b")
	f.grow(20)
	tx := Tx{Kind: "report", Report: &Report{Type: "refusal", Old: 10, Note: b64(f.note(10))}}.Encode()
	expectCode(t, r, tx, CodeEvidence)
}

func TestOnlyTheCanonicalEncodingIsAccepted(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(20)
	r := mustNew(t, Genesis{Logs: []LogConfig{l.config()}})
	good := l.submit(t, 0, 5)
	// the same transaction with other bytes: space, a changed field order, an escaped character, a trailing newline
	var m map[string]json.RawMessage
	if err := json.Unmarshal(good, &m); err != nil {
		t.Fatal(err)
	}
	spaced := bytes.Replace(good, []byte(`"kind":`), []byte(`"kind": `), 1)
	reordered := []byte(`{"kind":"submit",` + string(good[1:]))
	reordered = bytes.Replace(reordered, []byte(`"v":1,"kind":"submit",`), []byte(``), 1)
	escaped := bytes.Replace(good, []byte(`"submit"`), []byte(`"\u0073ubmit"`), 1)
	newline := append(append([]byte(nil), good...), '\n')
	for name, tx := range map[string][]byte{"spaced": spaced, "reordered": reordered, "escaped": escaped, "newline": newline} {
		if bytes.Equal(tx, good) {
			t.Fatalf("%s: test setup", name)
		}
		res := expectCode(t, r, tx, CodeMalformed)
		if !strings.Contains(res.Log, "canonical") && name != "reordered" {
			t.Fatalf("%s: %q", name, res.Log)
		}
	}
	expectOK(t, r, 1, good, "submit")
}

func TestAPanicInTheDecisionIsAFixedRefusalAndChangesNothing(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(20)
	r := mustNew(t, Genesis{Logs: []LogConfig{l.config()}})
	expectOK(t, r, 1, l.submit(t, 0, 5), "submit")
	panicHook = func(string) { panic("boom") }
	defer func() { panicHook = nil }()
	before := r.StateHash()
	for _, tx := range [][]byte{l.submit(t, 5, 9), l.report(l.note(5)), l.closing(5, 2, "x", l.priv)} {
		a := r.Apply(2, tx)
		c := r.Check(tx)
		if a.Code != CodeInternal || c != a {
			t.Fatalf("apply %+v check %+v", a, c)
		}
	}
	if r.StateHash() != before {
		t.Fatal("a panic changed the state")
	}
	panicHook = nil
	expectOK(t, r, 3, l.submit(t, 5, 9), "submit") // the chain goes on
}
