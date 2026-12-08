// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package nettest runs real networks of kingres-notary validators as separate processes on one machine: four validators, a crashed one, a
// validator that computes a wrong application hash, a member that sends conflicting registrations. No cluster test framework is used: the
// test builds the binaries (or takes them from KINGRES_NOTARY_TESTNODE), generates the homes with the package that the product uses, starts the
// processes, talks to their local APIs and kills them.
package nettest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	cmted "github.com/cometbft/cometbft/crypto/ed25519"
	rpchttp "github.com/cometbft/cometbft/rpc/client/http"
	cmttypes "github.com/cometbft/cometbft/types"

	"github.com/KingresDB/Kingres/kingres/notary/internal/node"
	"github.com/KingresDB/Kingres/kingres/notary/registry"
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

var testnodeBin string

func TestMain(m *testing.M) {
	code := func() int {
		testnodeBin = os.Getenv("KINGRES_NOTARY_TESTNODE")
		if testnodeBin == "" {
			dir, err := os.MkdirTemp("", "notary-bin")
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			defer os.RemoveAll(dir)
			exe := "testnode"
			if runtime.GOOS == "windows" {
				exe += ".exe"
			}
			testnodeBin = filepath.Join(dir, exe)
			cmd := exec.Command("go", "build", "-o", testnodeBin, "github.com/KingresDB/Kingres/kingres/notary/internal/testnode")
			cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
			if err := cmd.Run(); err != nil {
				fmt.Fprintln(os.Stderr, "building the test node:", err)
				return 1
			}
		}
		return m.Run()
	}()
	os.Exit(code)
}

// --- a test log ---

type tlog struct {
	origin string
	priv   ed25519.PrivateKey
	leaves []registry.Hash
	tag    string
}

func newLog(origin string) *tlog {
	seed := sha256.Sum256([]byte("log key " + origin))
	return &tlog{origin: origin, priv: ed25519.NewKeyFromSeed(seed[:]), tag: "a"}
}

func (l *tlog) grow(n int) {
	for i := 0; i < n; i++ {
		l.leaves = append(l.leaves, registry.LeafHash([]byte(fmt.Sprintf("%s/%s/%d", l.origin, l.tag, len(l.leaves)))))
	}
}

func (l *tlog) config() registry.LogConfig {
	return registry.LogConfig{Origin: l.origin, Keys: []string{base64.StdEncoding.EncodeToString(l.priv.Public().(ed25519.PublicKey))}}
}

func (l *tlog) note(size int) []byte {
	root := registry.Root(l.leaves[:size])
	text := l.origin + "\n" + strconv.Itoa(size) + "\n" + base64.StdEncoding.EncodeToString(root[:]) + "\n"
	return witness.SignNote(l.priv, l.origin, []byte(text))
}

func (l *tlog) submit(t testing.TB, old, size int) []byte {
	var p []registry.Hash
	if old <= size {
		var err error
		if p, err = registry.ConsistencyProof(old, l.leaves[:size]); err != nil {
			t.Fatal(err)
		}
	}
	return registry.Tx{Kind: "submit", Old: uint64(old), Proof: registry.EncodeProof(p), Note: base64.StdEncoding.EncodeToString(l.note(size))}.Encode()
}

func (l *tlog) report(notes ...[]byte) []byte {
	var ns []string
	for _, n := range notes {
		ns = append(ns, base64.StdEncoding.EncodeToString(n))
	}
	return registry.Tx{Kind: "report", Report: &registry.Report{Type: "equivocation", Notes: ns}}.Encode()
}

// --- the network ---

type cluster struct {
	t     *testing.T
	nodes []*node.TestnetNode
	proc  []*exec.Cmd
	dir   string
	fault map[int]string
}

func startCluster(t *testing.T, n int, reg registry.Genesis, fault map[int]string) *cluster {
	t.Helper()
	dir := t.TempDir()
	nodes, err := node.Testnet(node.TestnetOptions{Dir: dir, Validators: n, Registry: reg, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	c := &cluster{t: t, nodes: nodes, proc: make([]*exec.Cmd, n), dir: dir, fault: fault}
	t.Cleanup(func() {
		for i := range c.proc {
			c.kill(i)
		}
	})
	for i := range nodes {
		c.start(i)
	}
	for i := range nodes {
		c.waitAPI(i)
	}
	return c
}

func (c *cluster) start(i int) {
	c.t.Helper()
	args := []string{"-home", c.nodes[i].Home, "-api", c.nodes[i].APIAddr}
	if f := c.fault[i]; f != "" {
		args = append(args, "-fault", f)
	}
	cmd := exec.Command(testnodeBin, args...)
	log, err := os.OpenFile(filepath.Join(c.dir, fmt.Sprintf("node%d.log", i)), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		c.t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = log, log
	err = cmd.Start()
	log.Close() // the child has its own handle
	if err != nil {
		c.t.Fatal(err)
	}
	c.proc[i] = cmd
}

// kill is a crash: the process is killed, nothing is flushed.
func (c *cluster) kill(i int) {
	if c.proc[i] != nil {
		_ = c.proc[i].Process.Kill()
		_, _ = c.proc[i].Process.Wait()
		c.proc[i] = nil
	}
}

func (c *cluster) api(i int) string { return "http://" + c.nodes[i].APIAddr }

func (c *cluster) getJSON(i int, path string, v any) int {
	resp, err := http.Get(c.api(i) + path)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	_ = json.NewDecoder(resp.Body).Decode(v)
	return resp.StatusCode
}

func (c *cluster) waitAPI(i int) {
	c.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		var m map[string]any
		if c.getJSON(i, "/v1/status", &m) == 200 {
			return
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("node %d has no API: see %s", i, filepath.Join(c.dir, fmt.Sprintf("node%d.log", i)))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

type status struct {
	Height    int64  `json:"height"`
	AppHeight int64  `json:"app_height"`
	AppHash   string `json:"app_hash"`
}

func (c *cluster) status(i int) status {
	var s status
	c.getJSON(i, "/v1/status", &s)
	return s
}

func (c *cluster) waitAppHeight(i int, h int64) {
	c.t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for c.status(i).AppHeight < h {
		if time.Now().After(deadline) {
			c.t.Fatalf("node %d stayed at height %d, wanted %d", i, c.status(i).AppHeight, h)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func (c *cluster) post(i int, tx []byte) (int, map[string]any) {
	c.t.Helper()
	resp, err := http.Post(c.api(i)+"/v1/tx", "application/json", bytes.NewReader(tx))
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

func (c *cluster) mustCommit(i int, tx []byte) {
	c.t.Helper()
	st, m := c.post(i, tx)
	if st != 200 || m["code"].(float64) != 0 {
		c.t.Fatalf("the transaction was not committed: %d %v", st, m)
	}
}

type logSummary struct {
	Origin       string `json:"origin"`
	Size         uint64 `json:"size"`
	Equivocating bool   `json:"equivocating"`
}

func (c *cluster) logs(i int) []logSummary {
	var out []logSummary
	c.getJSON(i, "/v1/logs", &out)
	return out
}

// waitSize waits until the nodes (except those in skip) have applied a block that registered at least size for the first log.
func (c *cluster) waitSize(size uint64, skip ...int) {
	c.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for i := range c.proc {
		if c.proc[i] == nil || contains(skip, i) {
			continue
		}
		for {
			if l := c.logs(i); len(l) > 0 && l[0].Size >= size {
				break
			}
			if time.Now().After(deadline) {
				c.t.Fatalf("node %d never reached size %d", i, size)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func contains(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func (c *cluster) proof(i int, origin string, minSize int) (*notaryproof.Proof, []byte) {
	c.t.Helper()
	resp, err := http.Get(fmt.Sprintf("%s/v1/proof?origin=%s&min_size=%d&wait=30s", c.api(i), origin, minSize))
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		c.t.Fatalf("proof: %d %s", resp.StatusCode, b)
	}
	p, err := notaryproof.Parse(b)
	if err != nil {
		c.t.Fatal(err)
	}
	return p, b
}

func (c *cluster) pin() notaryproof.Pin {
	var vs []notaryproof.Validator
	for _, nd := range c.nodes {
		vs = append(vs, notaryproof.Validator{PubKey: nd.Identity.PubKey.PubKey.Bytes(), Power: nd.Identity.PubKey.Power})
	}
	return notaryproof.Pin{ChainID: "kingres-notary-test", Validators: vs, PinnedAt: time.Now(), TrustPeriod: 24 * time.Hour}
}

// sameState requires that the given running nodes give the same state hash at the lowest of their heights.
func (c *cluster) sameState(nodes ...int) {
	c.t.Helper()
	low := int64(1 << 60)
	for _, i := range nodes {
		if h := c.status(i).AppHeight; h < low {
			low = h
		}
	}
	var ref string
	for _, i := range nodes {
		var m struct {
			AppHash string `json:"app_hash"`
		}
		if st := c.getJSON(i, fmt.Sprintf("/v1/state?height=%d", low), &m); st != 200 {
			c.t.Fatalf("node %d has no state for height %d (%d)", i, low, st)
		}
		if ref == "" {
			ref = m.AppHash
		} else if ref != m.AppHash {
			c.t.Fatalf("node %d disagrees about the state at height %d", i, low)
		}
	}
}

func baseGenesis(logs ...*tlog) registry.Genesis {
	g := registry.Genesis{}
	for _, l := range logs {
		g.Logs = append(g.Logs, l.config())
	}
	return g
}

// writeFixture stores a proof and its pin for the verifier's tests (KINGRES_NOTARY_FIXTURE_DIR).
func writeFixture(t *testing.T, name string, raw []byte, pin notaryproof.Pin) {
	dir := os.Getenv("KINGRES_NOTARY_FIXTURE_DIR")
	if dir == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, name+".proof.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	type pv struct {
		PubKey string `json:"pub_key"`
		Power  int64  `json:"power"`
	}
	var vs []pv
	for _, v := range pin.Validators {
		vs = append(vs, pv{base64.StdEncoding.EncodeToString(v.PubKey), v.Power})
	}
	pb, _ := json.MarshalIndent(map[string]any{"chain_id": pin.ChainID, "validators": vs}, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, name+".pin.json"), pb, 0o644); err != nil {
		t.Fatal(err)
	}
}

// --- the tests ---

func TestFourValidatorsRegisterAndProve(t *testing.T) {
	l := newLog("kingres.test/a/abababababababababababababababababababababababababababababababab")
	l.grow(40)
	c := startCluster(t, 4, baseGenesis(l), nil)
	c.waitAppHeight(0, 3)

	c.mustCommit(0, l.submit(t, 0, 5))
	c.waitSize(5)
	c.mustCommit(1, l.submit(t, 5, 12))
	c.waitSize(12)
	// the same head again is an idempotent success, a rollback is refused before it reaches a block
	c.mustCommit(2, l.submit(t, 12, 12))
	if st, _ := c.post(3, l.submit(t, 12, 5)); st != http.StatusUnprocessableEntity {
		t.Fatalf("a rollback gave status %d", st)
	}
	p, raw := c.proof(2, l.origin, 12)
	pin := c.pin()
	got, err := notaryproof.Verify(p, pin, notaryproof.Options{Now: time.Now(), MaxAge: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if got.Size != 12 || got.Origin != l.origin || got.SignedPower*3 <= got.TotalPower*2 || got.Equivocating {
		t.Fatalf("registered %+v", got)
	}
	root := registry.Root(l.leaves[:12])
	if got.Root != base64.StdEncoding.EncodeToString(root[:]) || !bytes.Equal(got.Note, l.note(12)) {
		t.Fatal("the registered checkpoint is not the submitted one")
	}
	writeFixture(t, "four-validators", raw, pin)
	c.sameState(0, 1, 2, 3)

	// the verifier's own encodings agree with CometBFT's, header by header and vote by vote
	cli, err := rpchttp.New("http://"+rpcAddr(c.nodes[2]), "/websocket")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := p.Header.Height
	blk, err := cli.Block(ctx, &h)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(notaryproof.HeaderHash(&p.Header), blk.Block.Header.Hash()) {
		t.Fatal("the verifier computes another header hash than CometBFT")
	}
	cm, err := cli.Commit(ctx, &h)
	if err != nil {
		t.Fatal(err)
	}
	counted := 0
	for idx, s := range cm.Commit.Signatures {
		if s.BlockIDFlag != cmttypes.BlockIDFlagCommit {
			continue
		}
		want := cm.Commit.VoteSignBytes(p.ChainID, int32(idx))
		have := notaryproof.VoteSignBytes(p.ChainID, h, cm.Commit.Round, notaryproof.BlockID{Hash: cm.Commit.BlockID.Hash, PartsTotal: cm.Commit.BlockID.PartSetHeader.Total, PartsHash: cm.Commit.BlockID.PartSetHeader.Hash},
			notaryproof.Time{Seconds: s.Timestamp.Unix(), Nanos: int32(s.Timestamp.Nanosecond())})
		if !bytes.Equal(want, have) {
			t.Fatalf("the verifier computes other vote bytes than CometBFT for signature %d", idx)
		}
		counted++
	}
	if counted < 3 {
		t.Fatalf("only %d precommits for the block", counted)
	}
	var set []*cmttypes.Validator
	for _, v := range pin.Validators {
		set = append(set, cmttypes.NewValidator(cmted.PubKey(v.PubKey), v.Power))
	}
	if !bytes.Equal(notaryproof.SetHash(pin.Validators), cmttypes.NewValidatorSet(set).Hash()) {
		t.Fatal("the verifier computes another validator set hash than CometBFT")
	}

	// what the verifier refuses
	other := pin
	other.Validators = append(append([]notaryproof.Validator(nil), pin.Validators...), notaryproof.Validator{PubKey: realKey(7), Power: 10})
	if _, err := notaryproof.Verify(p, other, notaryproof.Options{Now: time.Now()}); err != notaryproof.ErrValidatorSetChanged {
		t.Fatalf("a changed set: %v", err)
	}
	old := pin
	old.PinnedAt = time.Now().Add(-48 * time.Hour)
	if _, err := notaryproof.Verify(p, old, notaryproof.Options{Now: time.Now()}); err != notaryproof.ErrPinExpired {
		t.Fatalf("an expired pin: %v", err)
	}
	if _, err := notaryproof.Verify(p, pin, notaryproof.Options{Now: time.Now().Add(time.Hour), MaxAge: time.Minute}); err == nil {
		t.Fatal("a stale proof was accepted")
	}
}

func rpcAddr(n *node.TestnetNode) string {
	a := n.Config.RPC.ListenAddress
	return a[len("tcp://"):]
}

func TestOneCrashedValidatorAndItsReturn(t *testing.T) {
	l := newLog("kingres.test/a/abababababababababababababababababababababababababababababababab")
	l.grow(40)
	c := startCluster(t, 4, baseGenesis(l), nil)
	c.waitAppHeight(0, 3)
	c.mustCommit(0, l.submit(t, 0, 4))
	c.waitSize(4)

	c.kill(3) // one validator of four crashes: three of four is more than two thirds
	c.mustCommit(0, l.submit(t, 4, 9))
	c.waitSize(9)
	c.mustCommit(1, l.submit(t, 9, 15))
	c.waitSize(15)
	p, raw := c.proof(2, l.origin, 15)
	got, err := notaryproof.Verify(p, c.pin(), notaryproof.Options{Now: time.Now(), MaxAge: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if got.Size != 15 || got.SignedPower != 30 {
		t.Fatalf("registered %+v: three validators of four should have signed", got)
	}
	writeFixture(t, "one-crashed", raw, c.pin())

	// it comes back from its own state files and catches up
	c.start(3)
	c.waitAPI(3)
	target := c.status(0).AppHeight + 3
	c.waitAppHeight(3, target)
	c.waitAppHeight(0, target)
	c.sameState(0, 1, 2, 3)
	if l := c.logs(3); l[0].Size != 15 {
		t.Fatalf("the returned validator holds size %d", l[0].Size)
	}
}

func TestAByzantineMemberSendsConflictingRegistrations(t *testing.T) {
	l := newLog("kingres.test/a/abababababababababababababababababababababababababababababababab")
	l.grow(40)
	c := startCluster(t, 4, baseGenesis(l), nil)
	c.waitAppHeight(0, 3)
	c.mustCommit(0, l.submit(t, 0, 10))
	c.waitSize(10)

	// the member shows the notary a second history at the same size: refused, and the refusal is not a record
	f := newLog(l.origin)
	f.priv = l.priv
	f.tag = "evil"
	f.leaves = append(f.leaves, l.leaves[:3]...)
	f.grow(30)
	if st, m := c.post(1, f.submit(t, 10, 10)); st != http.StatusUnprocessableEntity {
		t.Fatalf("the fork was not refused: %d %v", st, m)
	}
	if c.logs(0)[0].Equivocating {
		t.Fatal("a refused submission left a record")
	}
	// the evidence is a successful transaction that any participant sends
	c.mustCommit(2, l.report(f.note(10)))
	for i := 0; i < 4; i++ {
		deadline := time.Now().Add(30 * time.Second)
		for !c.logs(i)[0].Equivocating {
			if time.Now().After(deadline) {
				t.Fatalf("node %d never recorded the equivocation", i)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// nothing more is accepted for the log, and a proof shows the record
	if st, _ := c.post(3, l.submit(t, 10, 12)); st != http.StatusUnprocessableEntity {
		t.Fatalf("a frozen log took a submission: %d", st)
	}
	// a proof covers the state after the block before its header: one block later it shows the record
	var raw []byte
	var got *notaryproof.Registered
	for try := 0; try < 40; try++ {
		var p *notaryproof.Proof
		p, raw = c.proof(0, l.origin, 10)
		var err error
		if got, err = notaryproof.Verify(p, c.pin(), notaryproof.Options{Now: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if got.Equivocating {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !got.Equivocating {
		t.Fatalf("the proof never showed the equivocation: %+v", got)
	}
	writeFixture(t, "equivocation", raw, c.pin())
	c.sameState(0, 1, 2, 3)
}

func TestAByzantineValidatorDoesNotStopTheOthersAndTwoFaultsHaltSafely(t *testing.T) {
	l := newLog("kingres.test/a/abababababababababababababababababababababababababababababababab")
	l.grow(40)
	c := startCluster(t, 4, baseGenesis(l), map[int]string{2: "wrong-app-hash"})
	c.waitAppHeight(0, 2)
	c.mustCommit(0, l.submit(t, 0, 6))
	c.waitSize(6, 2)
	c.mustCommit(1, l.submit(t, 6, 11))
	c.waitSize(11, 2)
	p, _ := c.proof(0, l.origin, 11)
	got, err := notaryproof.Verify(p, c.pin(), notaryproof.Options{Now: time.Now(), MaxAge: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if got.Size != 11 {
		t.Fatalf("size %d", got.Size)
	}
	// the correct validators agree with each other
	c.sameState(0, 1, 3)

	// a second fault: with two of four validators faulty (more than a third) the network halts, and nothing wrong is committed
	c.kill(3)
	time.Sleep(3 * time.Second)
	h0, h1 := c.status(0).AppHeight, c.status(1).AppHeight
	if st, _ := c.post(0, l.submit(t, 11, 14)); st == 200 {
		t.Fatal("a transaction was committed without a quorum")
	}
	time.Sleep(3 * time.Second)
	if c.status(0).AppHeight > h0+1 || c.status(1).AppHeight > h1+1 {
		t.Fatalf("the halted network committed blocks: %d->%d %d->%d", h0, c.status(0).AppHeight, h1, c.status(1).AppHeight)
	}
	for _, i := range []int{0, 1} {
		if l := c.logs(i); l[0].Size != 11 {
			t.Fatalf("node %d holds size %d: a transaction without a quorum was applied", i, l[0].Size)
		}
	}
}

func realKey(b byte) []byte {
	seed := sha256.Sum256([]byte{b, 99})
	return ed25519.NewKeyFromSeed(seed[:]).Public().(ed25519.PublicKey)
}
