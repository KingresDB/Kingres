// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/trust"
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
)

type notaryFix struct {
	keys []ed25519.PrivateKey
	vs   []notaryproof.Validator
}

func newNotaryFix(n int) *notaryFix {
	f := &notaryFix{}
	for i := 0; i < n; i++ {
		seed := sha256.Sum256([]byte{byte(i), 42})
		k := ed25519.NewKeyFromSeed(seed[:])
		f.keys = append(f.keys, k)
		f.vs = append(f.vs, notaryproof.Validator{PubKey: k.Public().(ed25519.PublicKey), Power: 10})
	}
	return f
}

// merkleLeaf and friends: the registry tree of one entry beside its parameters leaf, as the notary builds it.
func leafH(data []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte{0})
	h.Write(data)
	var o [32]byte
	h.Sum(o[:0])
	return o
}

func nodeH(l, r [32]byte) [32]byte {
	h := sha256.New()
	h.Write([]byte{1})
	h.Write(l[:])
	h.Write(r[:])
	var o [32]byte
	h.Sum(o[:0])
	return o
}

// proofFor builds a notary proof of a registration (origin, size, root as base64) in a block at time ts, signed by the validators in signers.
func (f *notaryFix) proofFor(origin string, size uint64, root string, ts time.Time, equivocating bool, signers []int) []byte {
	eq := "null"
	if equivocating {
		eq = `{"size":1,"note1":"","note2":"","height":1}`
	}
	entry := `{"origin":"` + origin + `","config":{"origin":"` + origin + `","keys":[],"epochs":false},"state":{"origin":"` + origin + `","size":` + u64text(size) +
		`,"root":"` + root + `","epoch":1},"height":3,"equivocation":` + eq + `}`
	return f.proofOfEntry(origin, entry, ts, signers)
}

// proofOfClosed is the proof of a log that the notary closed in an epoch change: the entry says closed and names the successor.
func (f *notaryFix) proofOfClosed(origin, successor string, size uint64, root string, epoch int, ts time.Time) []byte {
	entry := `{"origin":"` + origin + `","config":{"origin":"` + origin + `","keys":[],"epochs":true},"state":{"origin":"` + origin + `","size":` + u64text(size) +
		`,"root":"` + root + `","epoch":` + u64text(uint64(epoch)) + `,"closed":{"successor":"` + successor + `"}},"height":3,"equivocation":null}`
	return f.proofOfEntry(origin, entry, ts, []int{0, 1, 2, 3})
}

// proofOfOpen is the proof of a log of an epoch (the successor of a closed one) that is open.
func (f *notaryFix) proofOfOpen(origin, root string, epoch int, ts time.Time, signers []int) []byte {
	entry := `{"origin":"` + origin + `","config":{"origin":"` + origin + `","keys":[],"epochs":true},"state":{"origin":"` + origin + `","size":3,"root":"` + root +
		`","epoch":` + u64text(uint64(epoch)) + `},"height":4,"equivocation":null}`
	return f.proofOfEntry(origin, entry, ts, signers)
}

func (f *notaryFix) proofOfEntry(origin, entry string, ts time.Time, signers []int) []byte {
	leaf := append([]byte("L\x00"+origin+"\x00"), []byte(entry)...)
	params := []byte("P\x00params\x00{}")
	lp, le := leafH(params), leafH(leaf)
	app := nodeH(lp, le)
	h := notaryproof.Header{VersionBlock: 11, ChainID: "notary-test", Height: 9, Time: notaryproof.Time{Seconds: ts.Unix()}, AppHash: app[:],
		ValidatorsHash: notaryproof.SetHash(f.vs), NextValidatorsHash: notaryproof.SetHash(f.vs), DataHash: make([]byte, 32)}
	h.ProposerAddress = addr(f.vs[0].PubKey)
	id := notaryproof.BlockID{Hash: notaryproof.HeaderHash(&h), PartsTotal: 1, PartsHash: make([]byte, 32)}
	c := notaryproof.Commit{Height: 9, BlockID: id}
	for i, v := range f.vs {
		cs := notaryproof.CommitSig{Flag: notaryproof.FlagAbsent}
		for _, s := range signers {
			if s == i {
				t2 := notaryproof.Time{Seconds: ts.Unix() + 1}
				cs = notaryproof.CommitSig{Flag: notaryproof.FlagCommit, Address: addr(v.PubKey), Time: t2,
					Signature: ed25519.Sign(f.keys[i], notaryproof.VoteSignBytes("notary-test", 9, 0, id, t2))}
			}
		}
		c.Signatures = append(c.Signatures, cs)
	}
	p := notaryproof.Proof{Format: notaryproof.Format, ChainID: "notary-test", Origin: origin,
		Registry: notaryproof.Registry{Leaf: leaf, Index: 1, Size: 2, Path: [][]byte{lp[:]}}, Header: h, Commit: c, Validators: f.vs}
	b, err := json.Marshal(p)
	if err != nil {
		panic(err)
	}
	return b
}

func addr(pub []byte) []byte {
	s := sha256.Sum256(pub)
	return s[:20]
}

func u64text(n uint64) string { b, _ := json.Marshal(n); return string(b) }

func (f *notaryFix) policy(pinnedAt time.Time, period, maxAge time.Duration, independent bool) *trust.NotaryPolicy {
	return &trust.NotaryPolicy{ChainID: "notary-test", Validators: f.vs, Names: make([]string, len(f.vs)), PinnedAt: pinnedAt, TrustPeriod: period, MaxAge: maxAge,
		Operator: "the test project", Independent: independent}
}

func setNotary(t *testing.T, trustPath string, pol *trust.NotaryPolicy) {
	t.Helper()
	data, err := os.ReadFile(trustPath)
	if err != nil {
		t.Fatal(err)
	}
	f, err := trust.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	f.Notary = pol
	out, err := f.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trustPath, out, 0o644); err != nil {
		t.Fatal(err)
	}
	back, err := trust.Parse(out)
	if err != nil || back.Notary == nil || len(back.Notary.Validators) != len(pol.Validators) || back.Notary.MaxAge != pol.MaxAge || !back.Notary.PinnedAt.Equal(pol.PinnedAt) {
		t.Fatalf("the notary policy did not survive a write: %v", err)
	}
}

// aggregatePub is a publication of the aggregate log; it returns the size and the root of its checkpoint as the notary registers them.
func aggregatePub(t *testing.T) (*publication, uint64, string) {
	p := newPublicationKind(t, true, 300, 700)
	cp := strings.Split(readCheckpoint(t, p), "\n")
	return p, 700, cp[2]
}

func TestWithoutANotaryPolicyItIsOnlyANote(t *testing.T) {
	p, _, _ := aggregatePub(t)
	code, out, errs := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 0 || !strings.Contains(out, "notary: not checked") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	code, out, _ = run(t, cpArgs(p, "--now", at(t0), "--require-notary")...)
	if code != 1 || !strings.Contains(out, "FAILED at step notary") || !strings.Contains(out, "no notary_policy") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestACheckpointUnderANotaryPolicy(t *testing.T) {
	p, size, root := aggregatePub(t)
	f := newNotaryFix(4)
	blockTime := t0.Add(-time.Hour)
	setNotary(t, p.trust, f.policy(t0.Add(-24*time.Hour), 720*time.Hour, 24*time.Hour, false))
	proofPath := filepath.Join(p.logDir, notaryProofFile)
	good := f.proofFor(p.origin, size, root, blockTime, false, []int{0, 1, 2})
	if err := os.WriteFile(proofPath, good, 0o644); err != nil {
		t.Fatal(err)
	}

	code, out, errs := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 0 || !strings.Contains(out, "is the head the notary registered") || !strings.Contains(out, "30 of 40 voting power") || !strings.Contains(out, "freshness checked") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	if !strings.Contains(out, "no independent validator") || !strings.Contains(out, "the validators are run by: the test project") {
		t.Fatalf("the output does not say what project-run validators do not prove: %s", out)
	}
	// the independent statement of the auditor changes the output, not the verdict
	setNotary(t, p.trust, f.policy(t0.Add(-24*time.Hour), 720*time.Hour, 24*time.Hour, true))
	if code, out, _ := run(t, cpArgs(p, "--now", at(t0))...); code != 0 || strings.Contains(out, "no independent validator") {
		t.Fatalf("%d %s", code, out)
	}

	fail := func(name, want string, args ...string) {
		t.Helper()
		code, out, _ := run(t, cpArgs(p, args...)...)
		if code != 1 || !strings.Contains(out, "FAILED at step notary") || !strings.Contains(out, want) {
			t.Fatalf("%s: %d %s", name, code, out)
		}
	}
	// a stale block
	fail("stale", "older than the allowed age", "--now", at(blockTime.Add(48*time.Hour)))
	// an archive: judged as of a time, or not judged at all
	if code, out, _ := run(t, cpArgs(p, "--now", at(blockTime.Add(48*time.Hour)), "--as-of", at(blockTime.Add(time.Hour)))...); code != 0 || !strings.Contains(out, "verified as of") {
		t.Fatalf("as of: %d %s", code, out)
	}
	if code, out, _ := run(t, cpArgs(p, "--now", at(blockTime.Add(48*time.Hour)), "--as-of", "cosigned")...); code != 0 || !strings.Contains(out, "not checked for freshness") {
		t.Fatalf("cosigned: %d %s", code, out)
	}
	// a pin older than its trust period
	setNotary(t, p.trust, f.policy(t0.Add(-1000*time.Hour), 720*time.Hour, 24*time.Hour, true))
	fail("pin", "older than the trust period", "--now", at(t0))
	setNotary(t, p.trust, f.policy(t0.Add(-24*time.Hour), 720*time.Hour, 24*time.Hour, true))
	// the notary network changed its validators: the trust file does not have the set
	g := newNotaryFix(5)
	setNotary(t, p.trust, g.policy(t0.Add(-24*time.Hour), 720*time.Hour, 24*time.Hour, true))
	fail("set changed", "refresh the pinned validator set", "--now", at(t0))
	setNotary(t, p.trust, f.policy(t0.Add(-24*time.Hour), 720*time.Hour, 24*time.Hour, true))

	write := func(b []byte) {
		if err := os.WriteFile(proofPath, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// not this checkpoint: older, newer, another root, another log, equivocation, too few signers
	write(f.proofFor(p.origin, size+5, root, blockTime, false, []int{0, 1, 2}))
	fail("registered later", "registered a later checkpoint", "--now", at(t0))
	write(f.proofFor(p.origin, size-5, root, blockTime, false, []int{0, 1, 2}))
	fail("not yet registered", "not (yet) recorded", "--now", at(t0))
	write(f.proofFor(p.origin, size, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", blockTime, false, []int{0, 1, 2}))
	fail("another root", "two histories", "--now", at(t0))
	write(f.proofFor(p.origin+"x", size, root, blockTime, false, []int{0, 1, 2}))
	fail("another log", "not for", "--now", at(t0))
	write(f.proofFor(p.origin, size, root, blockTime, true, []int{0, 1, 2}))
	fail("equivocation", "recorded equivocation", "--now", at(t0))
	write(f.proofFor(p.origin, size, root, blockTime, false, []int{0, 1}))
	fail("two of four", "more than two thirds", "--now", at(t0))
	write([]byte("{"))
	fail("not a proof", "not a notary proof", "--now", at(t0))
	// no proof at all: stripped, like a checkpoint stripped of cosignatures
	if err := os.Remove(proofPath); err != nil {
		t.Fatal(err)
	}
	fail("missing", "no notary proof", "--now", at(t0))
	// --notary-proof names the proof of a single check
	other := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(other, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := run(t, cpArgs(p, "--now", at(t0), "--notary-proof", other)...); code != 0 {
		t.Fatalf("--notary-proof: %d %s", code, out)
	}
}

func TestAChainLogJudgedOnItsOwnFailsUnderANotaryPolicy(t *testing.T) {
	p := newPublicationKind(t, false, 300, 700)
	setNotary(t, p.trust, newNotaryFix(4).policy(t0.Add(-time.Hour), 720*time.Hour, 24*time.Hour, false))
	code, out, _ := run(t, cpArgs(p, "--now", at(t0))...)
	if code != 1 || !strings.Contains(out, "not notarised") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestNotaryCheckCommand(t *testing.T) {
	p, size, root := aggregatePub(t)
	f := newNotaryFix(4)
	blockTime := t0.Add(-time.Hour)
	setNotary(t, p.trust, f.policy(t0.Add(-24*time.Hour), 720*time.Hour, 24*time.Hour, false))
	proof := filepath.Join(t.TempDir(), "proof.json")
	if err := os.WriteFile(proof, f.proofFor(p.origin, size, root, blockTime, false, []int{0, 1, 2, 3}), 0o644); err != nil {
		t.Fatal(err)
	}
	// alone: the registration is printed
	code, out, errs := run(t, "notary", "check", proof, "--trust", p.trust, "--now", at(t0))
	if code != 0 || !strings.Contains(out, "the notary registered "+p.origin+" at size 700") || !strings.Contains(out, "not proved") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	code, out, _ = run(t, "notary", "check", proof, "--trust", p.trust, "--now", at(t0), "--json")
	var js map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &js) != nil || js["verified"] != true {
		t.Fatalf("json: %d %s", code, out)
	}
	if code, out, _ := run(t, "notary", "check", proof, "--trust", p.trust, "--now", at(t0), "--origin", "other"); code != 1 || !strings.Contains(out, "step origin") {
		t.Fatalf("origin: %d %s", code, out)
	}
	// with the checkpoint note: judged like the checkpoint command
	code, out, errs = run(t, "notary", "check", proof, "--trust", p.trust, "--log", p.log(), "--note", filepath.Join(p.logDir, "checkpoint"), "--now", at(t0))
	if code != 0 || !strings.Contains(out, "is the head the notary registered") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	// a trust file without a policy fails here
	q, _, _ := aggregatePub(t)
	if code, out, _ := run(t, "notary", "check", proof, "--trust", q.trust, "--now", at(t0)); code != 1 || !strings.Contains(out, "no notary_policy") {
		t.Fatalf("no policy: %d %s", code, out)
	}
	// usage
	for _, args := range [][]string{{"notary"}, {"notary", "frob"}, {"notary", "check"}, {"notary", "check", proof}, {"notary", "check", proof, "--trust", "/nonexistent"}, {"notary", "check", proof, "extra", "--trust", p.trust}} {
		if code, _, _ := run(t, args...); code != 2 {
			t.Fatalf("%v: %d", args, code)
		}
	}
}

// TestNotaryCheckOfARealProof uses what kingres-notary produced: four real validators and a real block.
func TestNotaryCheckOfARealProof(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "notary", "four-validators.proof.json"))
	if err != nil {
		t.Fatal(err)
	}
	pr, err := notaryproof.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	pb, _ := os.ReadFile(filepath.Join("..", "..", "testdata", "notary", "four-validators.pin.json"))
	var pj struct {
		ChainID    string `json:"chain_id"`
		Validators []struct {
			PubKey string `json:"pub_key"`
			Power  int64  `json:"power"`
		} `json:"validators"`
	}
	if err := json.Unmarshal(pb, &pj); err != nil {
		t.Fatal(err)
	}
	pol := &trust.NotaryPolicy{ChainID: pj.ChainID, PinnedAt: pr.Header.Time.Go().Add(-time.Hour).Truncate(time.Second), TrustPeriod: 24 * time.Hour, MaxAge: time.Hour}
	for _, v := range pj.Validators {
		k, _ := base64.StdEncoding.DecodeString(v.PubKey)
		pol.Validators = append(pol.Validators, notaryproof.Validator{PubKey: k, Power: v.Power})
		pol.Names = append(pol.Names, "")
	}
	p, _, _ := aggregatePub(t)
	setNotary(t, p.trust, pol)
	now := at(pr.Header.Time.Go().Add(time.Minute))
	code, out, errs := run(t, "notary", "check", filepath.Join("..", "..", "testdata", "notary", "four-validators.proof.json"), "--trust", p.trust, "--now", now)
	if code != 0 || !strings.Contains(out, "at size 12") || !strings.Contains(out, "no independent validator") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	// the same proof two hours later is stale for a current-state check
	later := at(pr.Header.Time.Go().Add(2 * time.Hour))
	if code, out, _ := run(t, "notary", "check", filepath.Join("..", "..", "testdata", "notary", "four-validators.proof.json"), "--trust", p.trust, "--now", later); code != 1 || !strings.Contains(out, "older than the allowed age") {
		t.Fatalf("stale: %d %s", code, out)
	}
	// the equivocation fixture fails
	if code, out, _ := run(t, "notary", "check", filepath.Join("..", "..", "testdata", "notary", "equivocation.proof.json"), "--trust", p.trust, "--now", now); code != 1 {
		t.Fatalf("equivocation fixture: %d %s", code, out)
	}
}

func TestNotaryPolicyOfTheTrustFileIsValidated(t *testing.T) {
	goodKey := base64.StdEncoding.EncodeToString(newNotaryFix(1).vs[0].PubKey)
	ident := make([]byte, 32)
	ident[0] = 1
	p, _, _ := aggregatePub(t)
	base, _ := os.ReadFile(p.trust)
	good := `"notary_policy": {"chain_id":"c","validators":[{"pub_key":"` + goodKey + `","power":10}],"pinned_at":"2026-11-28T12:00:00Z","trust_period":"720h","max_notary_age":"24h"}`
	with := func(member string) []byte {
		s := strings.TrimRight(string(base), "\n ")
		s = strings.TrimSuffix(s, "}")
		return []byte(strings.TrimRight(s, "\n ") + ",\n" + member + "\n}\n")
	}
	if _, err := trust.Parse(with(good)); err != nil {
		t.Fatal(err)
	}
	bad := map[string]string{
		"no validators":   strings.Replace(good, `"validators":[{"pub_key":"`+goodKey+`","power":10}]`, `"validators":[]`, 1),
		"short key":       strings.Replace(good, goodKey, "AAAA", 1),
		"zero power":      strings.Replace(good, `"power":10`, `"power":0`, 1),
		"no pinned_at":    strings.Replace(good, `"pinned_at":"2026-11-28T12:00:00Z",`, "", 1),
		"bad time":        strings.Replace(good, "2026-11-28T12:00:00Z", "yesterday", 1),
		"no trust_period": strings.Replace(good, `"trust_period":"720h",`, "", 1),
		"no max age":      strings.Replace(good, `,"max_notary_age":"24h"`, "", 1),
		"huge period":     strings.Replace(good, "720h", "999999h", 1),
		"unknown member":  strings.Replace(good, `"chain_id":"c",`, `"chain_id":"c","extra":1,`, 1),
		"empty chain":     strings.Replace(good, `"chain_id":"c"`, `"chain_id":""`, 1),
		"small order key": strings.Replace(good, goodKey, base64.StdEncoding.EncodeToString(ident), 1),
	}
	for name, m := range bad {
		if _, err := trust.Parse(with(m)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	dup := strings.Replace(good, `"power":10}]`, `"power":10},{"pub_key":"`+goodKey+`","power":10}]`, 1)
	if _, err := trust.Parse(with(dup)); err == nil {
		t.Error("a repeated validator key")
	}
}

// A log that the notary closed passes a check of the current state only with the verified proof of its successor (review of p8-int, M1).
func TestNotaryCheckOfAClosedLogNeedsTheSuccessor(t *testing.T) {
	p, size, root := aggregatePub(t)
	f := newNotaryFix(4)
	blockTime := t0.Add(-time.Hour)
	setNotary(t, p.trust, f.policy(t0.Add(-24*time.Hour), 720*time.Hour, 24*time.Hour, false))
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const succ = "ledger.example/kingres/successor"
	closed := write("closed.json", f.proofOfClosed(p.origin, succ, size, root, 1, blockTime))

	// the current state of a closed log: refused, and the successor is named
	code, out, _ := run(t, "notary", "check", closed, "--trust", p.trust, "--now", at(t0))
	if code != 1 || !strings.Contains(out, "step notary") || !strings.Contains(out, succ) || !strings.Contains(out, "--successor-proof") {
		t.Fatalf("a closed log without its successor: %d %s", code, out)
	}
	// an archive judged as of a past time passes, with the successor named and the note that it was not checked
	code, out, errs := run(t, "notary", "check", closed, "--trust", p.trust, "--now", at(t0), "--as-of", at(t0.Add(-30*time.Minute)))
	if code != 0 || !strings.Contains(out, succ) || !strings.Contains(out, "successor was not checked") {
		t.Fatalf("as of: %d %s %s", code, out, errs)
	}
	// the successor, verified against the same pin
	good := write("successor.json", f.proofOfOpen(succ, root, 2, blockTime, []int{0, 1, 2, 3}))
	code, out, errs = run(t, "notary", "check", closed, "--trust", p.trust, "--now", at(t0), "--successor-proof", good)
	if code != 0 || !strings.Contains(out, "the successor "+succ+" (epoch 2, size 3) was verified") {
		t.Fatalf("with the successor: %d %s %s", code, out, errs)
	}
	// a proof of another log, an old epoch, too few signatures, and a successor that is closed too
	bad := map[string]string{
		"another log":        write("other.json", f.proofOfOpen("ledger.example/kingres/other", root, 2, blockTime, []int{0, 1, 2, 3})),
		"an old epoch":       write("oldepoch.json", f.proofOfOpen(succ, root, 1, blockTime, []int{0, 1, 2, 3})),
		"too few signatures": write("unsigned.json", f.proofOfOpen(succ, root, 2, blockTime, []int{0})),
		"closed as well":     write("closedtoo.json", f.proofOfClosed(succ, "ledger.example/kingres/third", 3, root, 2, blockTime)),
	}
	for name, path := range bad {
		code, out, _ = run(t, "notary", "check", closed, "--trust", p.trust, "--now", at(t0), "--successor-proof", path)
		if code != 1 || !strings.Contains(out, "step notary") {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
}
