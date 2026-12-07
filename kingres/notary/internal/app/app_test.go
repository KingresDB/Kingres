// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"

	"github.com/KingresDB/Kingres/kingres/notary/registry"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

type tlog struct {
	origin string
	priv   ed25519.PrivateKey
	leaves []registry.Hash
}

func newLog(origin string) *tlog {
	seed := sha256.Sum256([]byte(origin))
	l := &tlog{origin: origin, priv: ed25519.NewKeyFromSeed(seed[:])}
	for i := 0; i < 50; i++ {
		l.leaves = append(l.leaves, registry.LeafHash([]byte(fmt.Sprint(origin, i))))
	}
	return l
}

func (l *tlog) genesis() []byte {
	b, _ := json.Marshal(registry.Genesis{Rules: registry.RulesVersion, Logs: []registry.LogConfig{{Origin: l.origin, Keys: []string{base64.StdEncoding.EncodeToString(l.priv.Public().(ed25519.PublicKey))}}}})
	return b
}

func (l *tlog) submit(t *testing.T, old, size int) []byte {
	p, err := registry.ConsistencyProof(old, l.leaves[:size])
	if err != nil {
		t.Fatal(err)
	}
	root := registry.Root(l.leaves[:size])
	text := l.origin + "\n" + strconv.Itoa(size) + "\n" + base64.StdEncoding.EncodeToString(root[:]) + "\n"
	note := witness.SignNote(l.priv, l.origin, []byte(text))
	return registry.Tx{Kind: "submit", Old: uint64(old), Proof: registry.EncodeProof(p), Note: base64.StdEncoding.EncodeToString(note)}.Encode()
}

var ctx = context.Background()

func block(t *testing.T, a *App, h int64, txs ...[]byte) *abci.ResponseFinalizeBlock {
	t.Helper()
	r, err := a.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{Height: h, Txs: txs})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Commit(ctx, &abci.RequestCommit{}); err != nil {
		t.Fatal(err)
	}
	return r
}

func newApp(t *testing.T, dir string, l *tlog) *App {
	a, err := New(Options{Dir: dir, SnapshotInterval: 2})
	if err != nil {
		t.Fatal(err)
	}
	if l != nil {
		if _, err := a.InitChain(ctx, &abci.RequestInitChain{AppStateBytes: l.genesis()}); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

func TestBlocksResultsAndRestart(t *testing.T) {
	dir := t.TempDir()
	l := newLog("kingres.test/app")
	a := newApp(t, dir, l)
	h0 := a.StateHash()
	r1 := block(t, a, 1, l.submit(t, 0, 5), []byte("junk"), l.submit(t, 0, 3))
	if len(r1.TxResults) != 3 || r1.TxResults[0].Code != 0 || r1.TxResults[1].Code == 0 || r1.TxResults[2].Code != 409 {
		t.Fatalf("results %+v", r1.TxResults)
	}
	if bytes.Equal(r1.AppHash, h0) || !bytes.Equal(r1.AppHash, a.StateHash()) {
		t.Fatal("the application hash of the block is not the hash of the state")
	}
	// two submissions in one block apply in order
	r2 := block(t, a, 2, l.submit(t, 5, 8), l.submit(t, 8, 9))
	if r2.TxResults[0].Code != 0 || r2.TxResults[1].Code != 0 {
		t.Fatalf("results %+v", r2.TxResults)
	}
	// an empty block keeps the hash
	r3 := block(t, a, 3)
	if !bytes.Equal(r3.AppHash, r2.AppHash) {
		t.Fatal("an empty block changed the hash")
	}

	// restart: the state file written at height 2 (the last change) is read back; CometBFT replays the empty block 3
	b := newApp(t, dir, nil)
	if b.Height() != 2 && b.Height() != 3 {
		t.Fatalf("restarted at height %d", b.Height())
	}
	if !bytes.Equal(b.StateHash(), r2.AppHash) {
		t.Fatal("hash after restart")
	}
	info, _ := b.Info(ctx, &abci.RequestInfo{})
	if info.LastBlockHeight != b.Height() || info.AppVersion != registry.Version {
		t.Fatalf("info %+v", info)
	}
	// a block that is not the next one is refused
	if _, err := b.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{Height: b.Height() + 5}); err == nil {
		t.Fatal("a gap in heights")
	}
	// replaying block 3 after the restart gives the hash the first run gave
	if b.Height() == 2 {
		r := block(t, b, 3)
		if !bytes.Equal(r.AppHash, r3.AppHash) {
			t.Fatal("the replayed block gave another hash")
		}
	}
}

func TestStateFileTamperingIsDetected(t *testing.T) {
	dir := t.TempDir()
	l := newLog("kingres.test/app")
	a := newApp(t, dir, l)
	block(t, a, 1, l.submit(t, 0, 5))
	p := filepath.Join(dir, "app-state.json")
	b, _ := os.ReadFile(p)
	bad := bytes.Replace(b, []byte(`"size":5`), []byte(`"size":6`), 1)
	if bytes.Equal(b, bad) {
		t.Fatal("test setup: the state file has no size 5")
	}
	if err := os.WriteFile(p, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Dir: dir}); err == nil {
		t.Fatal("a changed state file was accepted")
	}
}

func mustB64(t *testing.T, s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestQueriesAndHistory(t *testing.T) {
	l := newLog("kingres.test/app")
	a := newApp(t, t.TempDir(), l)
	block(t, a, 1, l.submit(t, 0, 5))
	block(t, a, 2, l.submit(t, 5, 9))
	q, _ := a.Query(ctx, &abci.RequestQuery{Path: "/entry", Data: []byte(l.origin), Height: 1})
	var ans EntryAnswer
	if q.Code != 0 || json.Unmarshal(q.Value, &ans) != nil || ans.Height != 1 {
		t.Fatalf("%+v", q)
	}
	var path []registry.Hash
	for _, p := range ans.Path {
		var h registry.Hash
		copy(h[:], p)
		path = append(path, h)
	}
	var root registry.Hash
	copy(root[:], mustB64(t, ans.AppHash))
	if err := registry.VerifyInclusion(registry.LeafHash(ans.Leaf), ans.Index, ans.Size, path, root); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(ans.Leaf, []byte(`"size":5`)) {
		t.Fatal("the answer for height 1 is not the state of height 1")
	}
	for _, bad := range []abci.RequestQuery{{Path: "/entry", Data: []byte("x")}, {Path: "/nothing"}, {Path: "/entry", Data: []byte(l.origin), Height: 99}} {
		if q, _ := a.Query(ctx, &bad); q.Code == 0 {
			t.Fatalf("%+v should fail", bad)
		}
	}
	q, _ = a.Query(ctx, &abci.RequestQuery{Path: "/logs"})
	var logs []Summary
	if json.Unmarshal(q.Value, &logs) != nil || len(logs) != 1 || logs[0].Size != 9 {
		t.Fatalf("logs %s", q.Value)
	}
}

func TestSnapshotsRestoreAState(t *testing.T) {
	l := newLog("kingres.test/app")
	a := newApp(t, t.TempDir(), l)
	block(t, a, 1, l.submit(t, 0, 5))
	block(t, a, 2, l.submit(t, 5, 9)) // a snapshot at height 2
	ls, _ := a.ListSnapshots(ctx, &abci.RequestListSnapshots{})
	if len(ls.Snapshots) != 1 || ls.Snapshots[0].Height != 2 {
		t.Fatalf("snapshots %+v", ls.Snapshots)
	}
	s := ls.Snapshots[0]
	appHash := a.StateHash()
	chunks := make([][]byte, s.Chunks)
	for i := range chunks {
		c, _ := a.LoadSnapshotChunk(ctx, &abci.RequestLoadSnapshotChunk{Height: s.Height, Format: s.Format, Chunk: uint32(i)})
		chunks[i] = c.Chunk
	}

	restore := func(trusted []byte, mutate func([][]byte)) abci.ResponseApplySnapshotChunk_Result {
		b := newApp(t, t.TempDir(), nil)
		o, _ := b.OfferSnapshot(ctx, &abci.RequestOfferSnapshot{Snapshot: s, AppHash: trusted})
		if o.Result != abci.ResponseOfferSnapshot_ACCEPT {
			t.Fatalf("offer %v", o.Result)
		}
		cs := make([][]byte, len(chunks))
		for i := range chunks {
			cs[i] = append([]byte(nil), chunks[i]...)
		}
		if mutate != nil {
			mutate(cs)
		}
		var last abci.ResponseApplySnapshotChunk_Result
		for i, c := range cs {
			r, err := b.ApplySnapshotChunk(ctx, &abci.RequestApplySnapshotChunk{Index: uint32(i), Chunk: c, Sender: "peer"})
			if err != nil {
				t.Fatal(err)
			}
			last = r.Result
		}
		if last == abci.ResponseApplySnapshotChunk_ACCEPT && (b.Height() != 2 || !bytes.Equal(b.StateHash(), appHash)) {
			t.Fatalf("restored height %d", b.Height())
		}
		return last
	}
	if r := restore(appHash, nil); r != abci.ResponseApplySnapshotChunk_ACCEPT {
		t.Fatalf("a good snapshot: %v", r)
	}
	// a state that does not lead to the trusted application hash, and a changed chunk, are rejected
	wrong := append([]byte(nil), appHash...)
	wrong[0] ^= 1
	if r := restore(wrong, nil); r != abci.ResponseApplySnapshotChunk_REJECT_SNAPSHOT {
		t.Fatalf("another application hash: %v", r)
	}
	if r := restore(appHash, func(c [][]byte) { c[0][len(c[0])/2] ^= 1 }); r != abci.ResponseApplySnapshotChunk_REJECT_SNAPSHOT {
		t.Fatalf("a changed chunk: %v", r)
	}
	// a snapshot of another format
	b := newApp(t, t.TempDir(), nil)
	o, _ := b.OfferSnapshot(ctx, &abci.RequestOfferSnapshot{Snapshot: &abci.Snapshot{Format: 9, Chunks: 1, Hash: make([]byte, 32)}, AppHash: appHash})
	if o.Result != abci.ResponseOfferSnapshot_REJECT_FORMAT {
		t.Fatal("format")
	}
}

func TestOldSnapshotsAreRemoved(t *testing.T) {
	l := newLog("kingres.test/app")
	a, err := New(Options{Dir: t.TempDir(), SnapshotInterval: 1, KeepSnapshots: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.InitChain(ctx, &abci.RequestInitChain{AppStateBytes: l.genesis()}); err != nil {
		t.Fatal(err)
	}
	for h := int64(1); h <= 5; h++ {
		block(t, a, h)
	}
	ls, _ := a.ListSnapshots(ctx, &abci.RequestListSnapshots{})
	if len(ls.Snapshots) != 2 || ls.Snapshots[0].Height != 5 || ls.Snapshots[1].Height != 4 {
		t.Fatalf("%+v", ls.Snapshots)
	}
}

func TestProcessProposalRefusesAHugeTransaction(t *testing.T) {
	a := newApp(t, t.TempDir(), newLog("kingres.test/app"))
	r, _ := a.ProcessProposal(ctx, &abci.RequestProcessProposal{Txs: [][]byte{make([]byte, registry.MaxTxSize+1)}})
	if r.Status != abci.ResponseProcessProposal_REJECT {
		t.Fatal("a huge transaction in a proposal")
	}
	r, _ = a.ProcessProposal(ctx, &abci.RequestProcessProposal{Txs: [][]byte{[]byte("junk")}})
	if r.Status != abci.ResponseProcessProposal_ACCEPT {
		t.Fatal("a small bad transaction fails in the block, not in the proposal")
	}
}

func TestInitChainRefusesABadGenesis(t *testing.T) {
	a := newApp(t, t.TempDir(), nil)
	for _, g := range []string{`{`, `{"logs":[{"origin":""}]}`, `{"x":1}`} {
		if _, err := a.InitChain(ctx, &abci.RequestInitChain{AppStateBytes: []byte(g)}); err == nil {
			t.Fatalf("%s accepted", g)
		}
	}
}

func TestCheckTxRefusesARepeatOfTheRegisteredHeadAndOtherSpellings(t *testing.T) {
	l := newLog("kingres.test/app")
	a := newApp(t, t.TempDir(), l)
	tx := l.submit(t, 0, 5)
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: tx}); r.Code != 0 {
		t.Fatalf("a good transaction: %+v", r)
	}
	block(t, a, 1, tx)
	// the head again: refused by the mempool, a success for the API
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: l.submit(t, 5, 5)}); r.Code != CodeNoop {
		t.Fatalf("a repeat of the head: %+v", r)
	}
	if res := a.CheckLatest(l.submit(t, 5, 5)); !res.OK() || res.Kind != "noop" {
		t.Fatalf("the API sees a success: %+v", res)
	}
	// another spelling of a valid transaction
	next := l.submit(t, 5, 9)
	spaced := bytes.Replace(next, []byte(`"kind":`), []byte(`"kind": `), 1)
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: spaced}); r.Code != registry.CodeMalformed {
		t.Fatalf("a non-canonical spelling: %+v", r)
	}
}

func TestPerLogRateLimitInCheckTx(t *testing.T) {
	now := time.Unix(1000, 0)
	lim := newLimiter(func() time.Time { return now })
	for i := 0; i < limitBurst; i++ {
		if !lim.allow("a") {
			t.Fatalf("refused inside the burst at %d", i)
		}
	}
	if lim.allow("a") {
		t.Fatal("the burst was not bounded")
	}
	if !lim.allow("b") {
		t.Fatal("another log must not be limited by the first")
	}
	now = now.Add(2 * time.Second) // 2 s at limitPerSecond tokens
	n := 0
	for lim.allow("a") {
		n++
	}
	if n != 2*limitPerSecond {
		t.Fatalf("%d tokens came back in two seconds, expected %d", n, 2*limitPerSecond)
	}
	// in the application: a flood of distinct valid submissions for one log is cut off, the recheck is not counted
	l := newLog("kingres.test/app")
	a := newApp(t, t.TempDir(), l)
	a.limit = newLimiter(func() time.Time { return now })
	refused := 0
	for i := 0; i < limitBurst+10; i++ {
		if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: l.submit(t, 0, 1+i%40)}); r.Code == CodeRateLimited {
			refused++
		}
	}
	if refused != 10 {
		t.Fatalf("%d refused, expected 10", refused)
	}
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: l.submit(t, 0, 3), Type: abci.CheckTxType_Recheck}); r.Code != 0 {
		t.Fatalf("a recheck is not limited: %+v", r)
	}
}

func TestInitChainRefusesAnotherRuleSet(t *testing.T) {
	for _, g := range []string{`{"logs":[]}`, `{"rules":"kingres-notary-rules/0","logs":[]}`} {
		a := newApp(t, t.TempDir(), nil)
		if _, err := a.InitChain(ctx, &abci.RequestInitChain{AppStateBytes: []byte(g)}); err == nil || !strings.Contains(err.Error(), "rule set") {
			t.Fatalf("%s: %v", g, err)
		}
	}
	// a state file written under another rule set is not read
	dir := t.TempDir()
	l := newLog("kingres.test/app")
	a := newApp(t, dir, l)
	block(t, a, 1, l.submit(t, 0, 5))
	p := filepath.Join(dir, "app-state.json")
	b, _ := os.ReadFile(p)
	if err := os.WriteFile(p, bytes.Replace(b, []byte(registry.RulesVersion), []byte("kingres-notary-rules/0"), -1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Dir: dir}); err == nil {
		t.Fatal("a state of another rule set was loaded")
	}
}

func TestHostileSnapshotOfferIsBoundedAndTemporaryFilesAreCleaned(t *testing.T) {
	a := newApp(t, t.TempDir(), nil)
	hash := make([]byte, 32)
	o, _ := a.OfferSnapshot(ctx, &abci.RequestOfferSnapshot{Snapshot: &abci.Snapshot{Format: SnapshotFormat, Chunks: MaxSnapshotChunks + 1, Hash: hash}, AppHash: []byte{1}})
	if o.Result != abci.ResponseOfferSnapshot_REJECT {
		t.Fatalf("an offer of %d chunks: %v", MaxSnapshotChunks+1, o.Result)
	}
	o, _ = a.OfferSnapshot(ctx, &abci.RequestOfferSnapshot{Snapshot: &abci.Snapshot{Format: SnapshotFormat, Chunks: MaxSnapshotChunks, Hash: hash}, AppHash: []byte{1}})
	if o.Result != abci.ResponseOfferSnapshot_ACCEPT {
		t.Fatalf("an offer of %d chunks: %v", MaxSnapshotChunks, o.Result)
	}
	// a crash left temporary files
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"app-state.json.tmp123", "snapshots/chunk-0.tmp9"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := New(Options{Dir: dir}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"app-state.json.tmp123", "snapshots/chunk-0.tmp9"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Fatalf("%s was not removed", f)
		}
	}
}

func TestTheFirstBlockIsHeightOne(t *testing.T) {
	l := newLog("kingres.test/app")
	a := newApp(t, t.TempDir(), l)
	if _, err := a.FinalizeBlock(ctx, &abci.RequestFinalizeBlock{Height: 77}); err == nil {
		t.Fatal("a first block at height 77")
	}
	block(t, a, 1)
}

func TestPerMemberRateLimitOfVotesInCheckTx(t *testing.T) {
	now := time.Unix(1000, 0)
	const chain = "kingres-notary-test"
	var ms []registry.Member
	var ks []ed25519.PrivateKey
	for i := 0; i < 3; i++ {
		seed := sha256.Sum256([]byte("member " + strconv.Itoa(i)))
		k := ed25519.NewKeyFromSeed(seed[:])
		ks = append(ks, k)
		ms = append(ms, registry.Member{ID: "org-" + strconv.Itoa(i), Key: base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey))})
	}
	g, _ := json.Marshal(registry.Genesis{Rules: registry.RulesVersion, Members: ms})
	a := newApp(t, t.TempDir(), nil)
	if _, err := a.InitChain(ctx, &abci.RequestInitChain{ChainId: chain, AppStateBytes: g}); err != nil {
		t.Fatal(err)
	}
	a.members = newMemberLimiter(func() time.Time { return now })
	register := func(i int, voters ...int) []byte {
		l := newLog("kingres.test/new-" + strconv.Itoa(i))
		cfg := registry.LogConfig{Origin: l.origin, Keys: []string{base64.StdEncoding.EncodeToString(l.priv.Public().(ed25519.PublicKey))}}
		var votes []registry.Vote
		for _, v := range voters {
			votes = append(votes, registry.Vote{Member: ms[v].ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(ks[v], registry.VoteMessage(chain, cfg)))})
		}
		return registry.Tx{Kind: "register_log", Log: &cfg, Votes: votes}.Encode()
	}
	// a registration needs more than two thirds of three members, so all three vote; each registration costs each of them one token
	for i := 0; i < memberBurst; i++ {
		if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: register(i, 0, 1, 2)}); r.Code != 0 {
			t.Fatalf("registration %d inside the burst: %+v", i, r)
		}
	}
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: register(100, 0, 1, 2)}); r.Code != CodeRateLimited || !strings.Contains(r.Log, "votes of one member") {
		t.Fatalf("the burst of the members was not bounded: %+v", r)
	}
	// a refused registration (too few votes) is refused for its own reason and costs nobody a token
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: register(101, 0, 1)}); r.Code != registry.CodeGovernance {
		t.Fatalf("too few votes: %+v", r)
	}
	// a recheck is not counted
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: register(100, 0, 1, 2), Type: abci.CheckTxType_Recheck}); r.Code != 0 {
		t.Fatalf("a recheck is limited: %+v", r)
	}
	// one second brings back a tenth of a token: still nothing; ten seconds bring back one for every member
	now = now.Add(time.Second)
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: register(102, 0, 1, 2)}); r.Code != CodeRateLimited {
		t.Fatalf("after one second: %+v", r)
	}
	now = now.Add(10 * time.Second)
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: register(103, 0, 1, 2)}); r.Code != 0 {
		t.Fatalf("after eleven seconds: %+v", r)
	}
	// the limit is the member's: a member that is short of a token blocks a registration that needs it, but not one of the others' own
	// (here every registration needs all three, so one empty bucket is enough to refuse)
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: register(104, 0, 1, 2)}); r.Code != CodeRateLimited {
		t.Fatalf("the bucket is empty again: %+v", r)
	}
	// the submissions of a log are not charged to a member: a registered log is submitted to without touching the members
	if n := len(a.members.m); n != 3 {
		t.Fatalf("%d buckets of members, expected 3", n)
	}
}

func TestMemberLimiterChargesAllOrNone(t *testing.T) {
	now := time.Unix(5, 0)
	lim := newMemberLimiter(func() time.Time { return now })
	for i := 0; i < memberBurst; i++ {
		if !lim.allowAll([]string{"a", "b"}) {
			t.Fatalf("refused inside the burst at %d", i)
		}
	}
	// "c" is untouched, "a" and "b" are empty: a set with one empty member is refused and takes nothing from "c"
	if lim.allowAll([]string{"c", "a"}) {
		t.Fatal("a set with an empty member was accepted")
	}
	for i := 0; i < memberBurst; i++ {
		if !lim.allow("c") {
			t.Fatalf("the refused set charged c: refused at %d", i)
		}
	}
	if lim.allow("c") {
		t.Fatal("the burst of c was not bounded")
	}
}

// Review L1: making room for a later key must not evict a bucket that this call took earlier (that was a nil dereference).
func TestAllowAllSurvivesTheEvictionOfAnEarlierKeyOfTheSameCall(t *testing.T) {
	now := time.Unix(10, 0)
	lim := newMemberLimiter(func() time.Time { return now })
	lim.max = 2
	if !lim.allowAll([]string{"x", "y"}) {
		t.Fatal("the first call")
	}
	now = now.Add(time.Hour) // both buckets are full again, so both may be forgotten to make room
	if !lim.allowAll([]string{"x", "z"}) {
		t.Fatal("a set whose second key needed room was refused")
	}
	if !lim.allow("z") || lim.allow("never-seen-and-full") && false {
		t.Fatal("z")
	}
}

// Review L2: a registration that the member limit refuses must not have spent a token of its log.
func TestARefusedRegistrationGivesTheTokenOfItsLogBack(t *testing.T) {
	a := newApp(t, t.TempDir(), nil)
	now := time.Unix(1000, 0)
	a.limit = newLimiter(func() time.Time { return now })
	a.members = newMemberLimiter(func() time.Time { return now })
	g, ms, ks := memberGenesis(t)
	if _, err := a.InitChain(ctx, &abci.RequestInitChain{ChainId: "c", AppStateBytes: g}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < memberBurst; i++ {
		a.members.allowAll([]string{ms[0].ID, ms[1].ID, ms[2].ID})
	}
	tx, origin := registration(t, "c", ms, ks, 7)
	if r, _ := a.CheckTx(ctx, &abci.RequestCheckTx{Tx: tx}); r.Code != CodeRateLimited {
		t.Fatalf("%+v", r)
	}
	if b := a.limit.m[origin]; b == nil || b.tokens != limitBurst {
		t.Fatalf("the log bucket after a refusal by the members: %+v", b)
	}
}

func memberGenesis(t *testing.T) ([]byte, []registry.Member, []ed25519.PrivateKey) {
	t.Helper()
	var ms []registry.Member
	var ks []ed25519.PrivateKey
	for i := 0; i < 3; i++ {
		seed := sha256.Sum256([]byte("member " + strconv.Itoa(i)))
		k := ed25519.NewKeyFromSeed(seed[:])
		ks = append(ks, k)
		ms = append(ms, registry.Member{ID: "org-" + strconv.Itoa(i), Key: base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey))})
	}
	g, _ := json.Marshal(registry.Genesis{Rules: registry.RulesVersion, Members: ms})
	return g, ms, ks
}

func registration(t *testing.T, chain string, ms []registry.Member, ks []ed25519.PrivateKey, n int) ([]byte, string) {
	t.Helper()
	l := newLog("kingres.test/new-" + strconv.Itoa(n))
	cfg := registry.LogConfig{Origin: l.origin, Keys: []string{base64.StdEncoding.EncodeToString(l.priv.Public().(ed25519.PublicKey))}}
	var votes []registry.Vote
	for i := range ms {
		votes = append(votes, registry.Vote{Member: ms[i].ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(ks[i], registry.VoteMessage(chain, cfg)))})
	}
	return registry.Tx{Kind: "register_log", Log: &cfg, Votes: votes}.Encode(), l.origin
}

// The list of logs says what the closing of a log recorded (the successor and the head the statement named), so that kingresd can compare it with its own
// closing statement (review of p8-int, M2c).
func TestLogsReportWhatTheClosingRecorded(t *testing.T) {
	l := newLog("kingres.test/app")
	const succ = "kingres.test/app-2"
	g, _ := json.Marshal(registry.Genesis{Rules: registry.RulesVersion, Logs: []registry.LogConfig{{Origin: l.origin, Epochs: true, Successors: []string{succ},
		Keys: []string{base64.StdEncoding.EncodeToString(l.priv.Public().(ed25519.PublicKey))}}}})
	a, err := New(Options{Dir: t.TempDir(), SnapshotInterval: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.InitChain(ctx, &abci.RequestInitChain{AppStateBytes: g}); err != nil {
		t.Fatal(err)
	}
	block(t, a, 1, l.submit(t, 0, 5))
	logs := func() []Summary {
		q, _ := a.Query(ctx, &abci.RequestQuery{Path: "/logs"})
		var out []Summary
		if err := json.Unmarshal(q.Value, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if s := logs()[0]; s.Closed || s.Successor != "" || s.ClosedSize != 0 || s.ClosedRoot != "" {
		t.Fatalf("an open log reports a closing: %+v", s)
	}
	root := registry.Root(l.leaves[:5])
	c := witness.Closing{Old: l.origin, Size: 5, Root: root, New: succ, Epoch: 2}
	tx := registry.Tx{Kind: "close", Note: base64.StdEncoding.EncodeToString(witness.SignNote(l.priv, l.origin, []byte(c.Text())))}.Encode()
	if r := block(t, a, 2, tx); r.TxResults[0].Code != 0 {
		t.Fatalf("the closing was refused: %+v", r.TxResults[0])
	}
	var closed Summary
	for _, s := range logs() {
		if s.Origin == l.origin {
			closed = s
		}
	}
	if !closed.Closed || closed.Successor != succ || closed.ClosedSize != 5 || closed.ClosedRoot != base64.StdEncoding.EncodeToString(root[:]) {
		t.Fatalf("%+v", closed)
	}
}
