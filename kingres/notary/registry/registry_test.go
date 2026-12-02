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
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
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
		return Vote{Member: ms[i].ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(ks[i], VoteMessage(r.ChainID, cfg)))}
	}
	reg := func(votes ...Vote) []byte { return Tx{Kind: "register_log", Log: &cfg, Votes: votes}.Encode() }
	expectCode(t, r, reg(vote(0), vote(1)), CodeGovernance)
	// the same member twice counts once
	expectCode(t, r, reg(vote(0), vote(0), vote(1)), CodeGovernance)
	// a vote for another configuration
	other := cfg
	other.Epochs = true
	bad := Vote{Member: ms[2].ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(ks[2], VoteMessage(r.ChainID, other)))}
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
		return Vote{Member: ms[i].ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(ks[i], VoteMessage(r.ChainID, cfg)))}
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

func TestSmallOrderAndDuplicateKeysAreRefused(t *testing.T) {
	identity := make([]byte, 32)
	identity[0] = 1 // the point (0, 1): the identity, of order 1
	ident := base64.StdEncoding.EncodeToString(identity)
	l := newLog(t, "kingres.test/log1", "a")
	// a log key of small order
	bad := l.config()
	bad.Keys = []string{ident}
	if _, err := New(Genesis{Logs: []LogConfig{bad}}); err == nil || !strings.Contains(err.Error(), "small order") {
		t.Fatalf("a small-order log key: %v", err)
	}
	// a non-canonical encoding of a point (y = p)
	nc := make([]byte, 32)
	for i := range nc {
		nc[i] = 0xff
	}
	nc[0], nc[31] = 0xed, 0x7f
	bad.Keys = []string{base64.StdEncoding.EncodeToString(nc)}
	if _, err := New(Genesis{Logs: []LogConfig{bad}}); err == nil {
		t.Fatal("a non-canonical key")
	}
	// a member key of small order, and two members with one key
	ms, _ := members(2)
	if _, err := New(Genesis{Members: []Member{{ID: "x", Key: ident}}}); err == nil {
		t.Fatal("a small-order member key")
	}
	dup := []Member{ms[0], {ID: "other", Key: ms[0].Key}}
	if _, err := New(Genesis{Members: dup}); err == nil || !strings.Contains(err.Error(), "another member") {
		t.Fatalf("two members with one key: %v", err)
	}
	if _, err := New(Genesis{Members: ms, Logs: []LogConfig{l.config()}}); err != nil {
		t.Fatal(err)
	}
}

func TestVotesAreBoundToTheChain(t *testing.T) {
	ms, ks := members(3)
	l := newLog(t, "kingres.test/new", "n")
	cfg := l.config()
	a := mustNew(t, Genesis{ChainID: "net-a", Members: ms})
	b := mustNew(t, Genesis{ChainID: "net-b", Members: ms})
	votesFor := func(chain string) []Vote {
		var vs []Vote
		for i := range ks {
			vs = append(vs, Vote{Member: ms[i].ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(ks[i], VoteMessage(chain, cfg)))})
		}
		return vs
	}
	tx := func(chain string) []byte { return Tx{Kind: "register_log", Log: &cfg, Votes: votesFor(chain)}.Encode() }
	// the votes of net-a do not register the log in net-b, and the chain id is in the state hash
	expectCode(t, b, tx("net-a"), CodeGovernance)
	expectOK(t, a, 1, tx("net-a"), "register_log")
	expectOK(t, b, 1, tx("net-b"), "register_log")
	if mustNew(t, Genesis{ChainID: "net-a", Members: ms}).StateHash() == mustNew(t, Genesis{ChainID: "net-b", Members: ms}).StateHash() {
		t.Fatal("the chain id is not in the state hash")
	}
}

func TestTheLargestEntryFitsTheLeafLimitOfTheVerifier(t *testing.T) {
	big := strings.Repeat("A", MaxNoteSize*4/3)
	refNote := strings.Repeat("A", MaxRefusalNote*4/3)
	proof := EncodeProof(make([]Hash, MaxProofHashes))
	e := Entry{Origin: strings.Repeat("o", 255), Note: big, Height: 1 << 40,
		Config:       LogConfig{Origin: strings.Repeat("o", 255), Keys: make([]string, MaxKeysPerLog), Successors: make([]string, MaxSuccessors)},
		Equivocation: &Equivocation{Size: 1 << 60, Note1: big, Note2: big, Height: 1 << 40}}
	for i := range e.Config.Keys {
		e.Config.Keys[i] = base64.StdEncoding.EncodeToString(make([]byte, 32))
	}
	for i := range e.Config.Successors {
		e.Config.Successors[i] = strings.Repeat("s", 255)
	}
	for i := 0; i < MaxRefusalsPerLog; i++ {
		e.Refusals = append(e.Refusals, Refusal{Kind: "inconsistent", Height: 1 << 40, Old: 1 << 60, Size: 1 << 60, Note: refNote, Proof: proof})
	}
	if n := len(EntryLeaf(&e)); n >= notaryproof.MaxLeafSize {
		t.Fatalf("the largest entry is %d bytes, the verifier reads at most %d: its proof would fail exactly when it matters", n, notaryproof.MaxLeafSize)
	}
	// the cap on a refusal note is enforced
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(30)
	r := mustNew(t, Genesis{Logs: []LogConfig{l.config()}})
	expectOK(t, r, 1, l.submit(t, 0, 5), "submit")
	if n := len(l.note(20)); n > MaxRefusalNote {
		t.Fatalf("test setup: a plain note has %d bytes", n)
	}
	text := l.origin + "\n20\n" + strings.Repeat("A", 43) + "=\n" + strings.Repeat("e \n", MaxRefusalNote/3)
	hugeNote := witness.SignNote(l.priv, l.origin, []byte(text))
	if len(hugeNote) <= MaxRefusalNote || len(hugeNote) > MaxNoteSize {
		t.Skipf("test setup: the note has %d bytes", len(hugeNote))
	}
	tx := Tx{Kind: "report", Report: &Report{Type: "refusal", Old: 5, Proof: EncodeProof([]Hash{{1}}), Note: b64(hugeNote)}}.Encode()
	if res := r.Check(tx); res.Code != CodeEvidence && res.Code != CodeMalformed && res.Code != 400 {
		t.Fatalf("a huge refusal note: %+v", res)
	}
}

func TestAPanicWhileApplyingTheChangeLeavesTheStateAsItWas(t *testing.T) {
	l := newLog(t, "kingres.test/log1", "a")
	l.grow(20)
	cfg := l.config()
	cfg.Epochs = true
	cfg.Successors = []string{"kingres.test/log1.2"}
	r := mustNew(t, Genesis{Logs: []LogConfig{cfg}})
	expectOK(t, r, 1, l.submit(t, 0, 5), "submit")
	before, bytesBefore := r.StateHash(), r.Marshal()
	panicHook = func(kind string) {
		if kind == "apply" {
			panic("boom while applying")
		}
	}
	defer func() { panicHook = nil }()
	for _, tx := range [][]byte{l.submit(t, 5, 9), l.closing(5, 2, "kingres.test/log1.2", l.priv)} {
		if res := r.Apply(2, tx); res.Code != CodeInternal {
			t.Fatalf("%+v", res)
		}
		if r.StateHash() != before || !bytes.Equal(r.Marshal(), bytesBefore) {
			t.Fatal("a panic while applying changed the state")
		}
		if c := r.Check(tx); !c.OK() { // the decision itself is fine; only the application failed
			t.Fatalf("check %+v", c)
		}
	}
	panicHook = nil
	expectOK(t, r, 3, l.closing(5, 2, "kingres.test/log1.2", l.priv), "close") // and the chain goes on
	if _, ok := r.Lookup("kingres.test/log1.2"); !ok {
		t.Fatal("the successor was not created")
	}
}

func TestVotersAreTheDistinctMembersSorted(t *testing.T) {
	cfg := LogConfig{Origin: "kingres.test/x", Keys: []string{"k"}}
	tx := Tx{Kind: "register_log", Log: &cfg, Votes: []Vote{{Member: "b"}, {Member: "a"}, {Member: "b"}}}.Encode()
	if got := Voters(tx); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("%v", got)
	}
	if Voters([]byte("junk")) != nil || Voters(Tx{Kind: "submit"}.Encode()) != nil {
		t.Fatal("a transaction that is not a registration has voters")
	}
}

// The submitter in kingresd (control-plane/internal/ledgernotary, which imports nothing of this module) builds the transaction itself: the bytes
// must be the ones of Encode. The same two expectations are in its tests (TestSubmitTxBytes); change both together.
func TestTheSpellingTheSubmitterInKingresdWrites(t *testing.T) {
	var h1, h2 Hash
	h1[0], h2[31] = 1, 2
	got := string(Tx{Kind: "submit", Old: 5, Proof: EncodeProof([]Hash{h1, h2}), Note: base64.StdEncoding.EncodeToString([]byte("note"))}.Encode())
	want := `{"v":1,"kind":"submit","old":5,"proof":["` + base64.StdEncoding.EncodeToString(h1[:]) + `","` + base64.StdEncoding.EncodeToString(h2[:]) + `"],"note":"bm90ZQ=="}`
	if got != want {
		t.Fatalf("%s\n%s", got, want)
	}
	if got := string(Tx{Kind: "submit", Note: "bm90ZQ=="}.Encode()); got != `{"v":1,"kind":"submit","note":"bm90ZQ=="}` {
		t.Fatal(got)
	}
	if _, err := DecodeTx([]byte(want)); err != nil {
		t.Fatalf("the notary does not read what the submitter writes: %v", err)
	}
}
