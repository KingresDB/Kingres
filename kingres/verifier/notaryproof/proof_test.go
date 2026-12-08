// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package notaryproof

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The fixtures are real output of kingres-notary: four validators (four-validators), three of four after a crash (one-crashed) and a log whose
// equivocation the notary recorded (equivocation). They are written by the network tests of the notary module (KINGRES_NOTARY_FIXTURE_DIR).

func loadFixture(t testing.TB, name string) (*Proof, Pin) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "notary", name+".proof.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	pb, err := os.ReadFile(filepath.Join("..", "testdata", "notary", name+".pin.json"))
	if err != nil {
		t.Fatal(err)
	}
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
	pin := Pin{ChainID: pj.ChainID, PinnedAt: p.Header.Time.Go(), TrustPeriod: 24 * time.Hour}
	for _, v := range pj.Validators {
		k, _ := base64.StdEncoding.DecodeString(v.PubKey)
		pin.Validators = append(pin.Validators, Validator{PubKey: k, Power: v.Power})
	}
	return p, pin
}

// clone copies a proof through its JSON, so a mutant never touches the original.
func clone(t testing.TB, p *Proof) *Proof {
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func opts(p *Proof) Options {
	return Options{Now: p.Header.Time.Go().Add(time.Minute), MaxAge: time.Hour}
}

func TestRealProofsVerify(t *testing.T) {
	for _, tc := range []struct {
		name  string
		size  uint64
		power int64
		equiv bool
	}{{"four-validators", 12, 30, false}, {"one-crashed", 15, 30, false}, {"equivocation", 10, 30, true}} {
		p, pin := loadFixture(t, tc.name)
		got, err := Verify(p, pin, opts(p))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Size != tc.size || got.Origin != "kingres.test/a/abababababababababababababababababababababababababababababababab" || got.TotalPower != 40 || got.Equivocating != tc.equiv {
			t.Fatalf("%s: %+v", tc.name, got)
		}
		if got.SignedPower*3 <= got.TotalPower*2 {
			t.Fatalf("%s: signed %d", tc.name, got.SignedPower)
		}
		if len(got.Note) == 0 || !bytes.HasPrefix(got.Note, []byte(p.Origin+"\n")) {
			t.Fatalf("%s: the registered note", tc.name)
		}
		if got.StateHeight != p.Header.Height-1 || got.RegisteredHeight < 1 || got.RegisteredHeight > got.StateHeight {
			t.Fatalf("%s: heights %+v", tc.name, got)
		}
	}
}

func TestTheSetOrderOfThePinDoesNotMatter(t *testing.T) {
	p, pin := loadFixture(t, "four-validators")
	rev := pin
	rev.Validators = nil
	for i := len(pin.Validators) - 1; i >= 0; i-- {
		rev.Validators = append(rev.Validators, pin.Validators[i])
	}
	if _, err := Verify(p, rev, opts(p)); err != nil {
		t.Fatal(err)
	}
}

func TestValidatorSetChangeIsRefusedWithTheWayToRefresh(t *testing.T) {
	p, pin := loadFixture(t, "four-validators")
	// a fifth validator, one missing, a changed power and a swapped key: each is a set the trust file does not pin
	cases := map[string]func(Pin) Pin{
		"added": func(x Pin) Pin {
			x.Validators = append(append([]Validator(nil), x.Validators...), Validator{PubKey: realKey(9), Power: 10})
			return x
		},
		"removed": func(x Pin) Pin { x.Validators = x.Validators[:3]; return x },
		"power": func(x Pin) Pin {
			x.Validators = append([]Validator(nil), x.Validators...)
			x.Validators[0].Power++
			return x
		},
		"key": func(x Pin) Pin {
			x.Validators = append([]Validator(nil), x.Validators...)
			x.Validators[1].PubKey = realKey(4)
			return x
		},
	}
	for name, f := range cases {
		_, err := Verify(p, f(pin), opts(p))
		if !errors.Is(err, ErrValidatorSetChanged) {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(err.Error(), "refresh the pinned validator set") {
			t.Fatalf("%s: the message does not say how to go on: %v", name, err)
		}
	}
}

func TestTheProofCannotCarryItsOwnSet(t *testing.T) {
	// an attacker with five fresh keys signs a header of their own and ships their set in the proof: the pin does not have it
	p, pin := loadFixture(t, "four-validators")
	m := clone(t, p)
	m.Validators = append(m.Validators, Validator{PubKey: realKey(5), Power: 1000})
	if _, err := Verify(m, pin, opts(p)); !errors.Is(err, ErrValidatorSetChanged) {
		t.Fatal(err)
	}
}

func TestPinTrustPeriodAndFreshness(t *testing.T) {
	p, pin := loadFixture(t, "four-validators")
	pin.PinnedAt = p.Header.Time.Go().Add(-48 * time.Hour)
	if _, err := Verify(p, pin, opts(p)); !errors.Is(err, ErrPinExpired) {
		t.Fatalf("an old pin: %v", err)
	}
	pin.TrustPeriod = 0 // no limit
	if _, err := Verify(p, pin, opts(p)); err != nil {
		t.Fatalf("no trust period: %v", err)
	}
	_, pin = loadFixture(t, "four-validators")
	o := opts(p)
	o.Now = p.Header.Time.Go().Add(2 * time.Hour)
	if _, err := Verify(p, pin, o); !errors.Is(err, ErrStale) {
		t.Fatalf("a stale block: %v", err)
	}
	o.MaxAge = 0 // an archive: freshness is not judged, the caller says so
	if _, err := Verify(p, pin, o); err != nil {
		t.Fatalf("freshness not judged: %v", err)
	}
	o.Now = p.Header.Time.Go().Add(2 * time.Hour)
	o.MaxAge = 3 * time.Hour
	if _, err := Verify(p, pin, o); err != nil {
		t.Fatalf("inside the age: %v", err)
	}
}

func TestChainIDMustBeThePinned(t *testing.T) {
	p, pin := loadFixture(t, "four-validators")
	pin.ChainID = "another-chain"
	if _, err := Verify(p, pin, opts(p)); err == nil || !strings.Contains(err.Error(), "chain") {
		t.Fatalf("%v", err)
	}
}

// Mutants: each change of a real proof must make it fail. The mutants are the checks of the package: the quorum count, the signature check, the set pin,
// the header hash, the entry path.
func TestEveryMutantOfARealProofFails(t *testing.T) {
	p, pin := loadFixture(t, "four-validators")
	flip := func(b []byte, i int) []byte { c := append([]byte(nil), b...); c[i%len(c)] ^= 1; return c }
	muts := map[string]func(*Proof){
		"leaf":              func(m *Proof) { m.Registry.Leaf = flip(m.Registry.Leaf, len(m.Registry.Leaf)-5) },
		"leaf size":         func(m *Proof) { m.Registry.Leaf = append(m.Registry.Leaf, ' ') },
		"origin":            func(m *Proof) { m.Origin = m.Origin + "x" },
		"path hash":         func(m *Proof) { m.Registry.Path[0] = flip(m.Registry.Path[0], 3) },
		"path short":        func(m *Proof) { m.Registry.Path = m.Registry.Path[:len(m.Registry.Path)-1] },
		"path long":         func(m *Proof) { m.Registry.Path = append(m.Registry.Path, make([]byte, 32)) },
		"index":             func(m *Proof) { m.Registry.Index++ },
		"size":              func(m *Proof) { m.Registry.Size++ },
		"app hash":          func(m *Proof) { m.Header.AppHash = flip(m.Header.AppHash, 0) },
		"header height":     func(m *Proof) { m.Header.Height++ },
		"header time":       func(m *Proof) { m.Header.Time.Seconds++ },
		"header chain":      func(m *Proof) { m.Header.ChainID = "x" },
		"header data hash":  func(m *Proof) { m.Header.DataHash = flip(m.Header.DataHash, 0) },
		"header proposer":   func(m *Proof) { m.Header.ProposerAddress = flip(m.Header.ProposerAddress, 0) },
		"header last block": func(m *Proof) { m.Header.LastBlockID.Hash = flip(m.Header.LastBlockID.Hash, 0) },
		"validators hash":   func(m *Proof) { m.Header.ValidatorsHash = flip(m.Header.ValidatorsHash, 0) },
		"commit block hash": func(m *Proof) { m.Commit.BlockID.Hash = flip(m.Commit.BlockID.Hash, 0) },
		"commit parts":      func(m *Proof) { m.Commit.BlockID.PartsTotal++ },
		"commit round":      func(m *Proof) { m.Commit.Round++ },
		"commit height":     func(m *Proof) { m.Commit.Height++ },
		"signature": func(m *Proof) {
			m.Commit.Signatures[firstCommit(m)].Signature = flip(m.Commit.Signatures[firstCommit(m)].Signature, 5)
		},
		"signature time": func(m *Proof) { m.Commit.Signatures[firstCommit(m)].Time.Nanos++ },
		"signer address": func(m *Proof) {
			m.Commit.Signatures[firstCommit(m)].Address = flip(m.Commit.Signatures[firstCommit(m)].Address, 0)
		},
		"flag": func(m *Proof) { m.Commit.Signatures[firstCommit(m)].Flag = 9 },
		"two thirds": func(m *Proof) {
			// keep only two of the three signatures: 20 of 40 is not more than two thirds
			n := 0
			for i := range m.Commit.Signatures {
				if m.Commit.Signatures[i].Flag == FlagCommit {
					if n++; n > 2 {
						m.Commit.Signatures[i].Flag = FlagAbsent
					}
				}
			}
		},
		"nil votes only": func(m *Proof) {
			for i := range m.Commit.Signatures {
				if m.Commit.Signatures[i].Flag == FlagCommit {
					m.Commit.Signatures[i].Flag = FlagNil
				}
			}
		},
		"repeated signer": func(m *Proof) {
			i := firstCommit(m)
			m.Commit.Signatures = append(m.Commit.Signatures, m.Commit.Signatures[i])
		},
		"no entry": func(m *Proof) { m.Registry.Leaf = nil },
		"format":   func(m *Proof) { m.Format = "x" },
	}
	for name, f := range muts {
		m := clone(t, p)
		f(m)
		if got, err := Verify(m, pin, opts(p)); err == nil {
			t.Errorf("mutant %q verified: %+v", name, got)
		}
	}
}

func firstCommit(m *Proof) int {
	for i, s := range m.Commit.Signatures {
		if s.Flag == FlagCommit {
			return i
		}
	}
	return 0
}

func TestAnAbsentOrNilSignatureDoesNotCountButTheOthersDo(t *testing.T) {
	p, pin := loadFixture(t, "four-validators")
	// the real commit has three for-block signatures (30 of 40); marking the absent ones differently changes nothing
	m := clone(t, p)
	for i := range m.Commit.Signatures {
		if m.Commit.Signatures[i].Flag == FlagAbsent {
			m.Commit.Signatures[i].Flag = FlagNil
		}
	}
	got, err := Verify(m, pin, opts(p))
	if err != nil || got.SignedPower != 30 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestParseRefusals(t *testing.T) {
	raw, _ := os.ReadFile(filepath.Join("..", "testdata", "notary", "four-validators.proof.json"))
	for name, in := range map[string][]byte{
		"empty":        nil,
		"not json":     []byte("{"),
		"trailing":     append(append([]byte(nil), raw...), []byte(` {}`)...),
		"unknown":      bytes.Replace(raw, []byte(`"format"`), []byte(`"extra": 1, "format"`), 1),
		"other format": bytes.Replace(raw, []byte(Format), []byte("kingres-notary-proof/v9"), 1),
		"too large":    bytes.Repeat([]byte(" "), MaxProofSize+1),
	} {
		if _, err := Parse(in); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	if _, err := Parse(raw); err != nil {
		t.Fatal(err)
	}
}

func TestMerkleAndInclusion(t *testing.T) {
	// the empty tree and one leaf
	if got := merkleRoot(nil); got != [32]byte{0xe3, 0xb0, 0xc4, 0x42, 0x98, 0xfc, 0x1c, 0x14, 0x9a, 0xfb, 0xf4, 0xc8, 0x99, 0x6f, 0xb9, 0x24, 0x27, 0xae, 0x41, 0xe4, 0x64, 0x9b, 0x93, 0x4c, 0xa4, 0x95, 0x99, 0x1b, 0x78, 0x52, 0xb8, 0x55} {
		t.Fatalf("the empty root is %x", got)
	}
	for n := 1; n <= 33; n++ {
		items := make([][]byte, n)
		for i := range items {
			items[i] = []byte{byte(i), byte(n)}
		}
		root := merkleRoot(items)
		for i := 0; i < n; i++ {
			// build the path with the reference definition (RFC 9162 2.1.3.1) and check it
			path := auditPath(i, items)
			if err := verifyInclusion(leafHash(items[i]), uint64(i), uint64(n), path, root); err != nil {
				t.Fatalf("n=%d i=%d: %v", n, i, err)
			}
			if i > 0 && verifyInclusion(leafHash(items[i-1]), uint64(i), uint64(n), path, root) == nil {
				t.Fatalf("n=%d i=%d: a wrong leaf verified", n, i)
			}
		}
	}
}

func auditPath(m int, items [][]byte) [][32]byte {
	if len(items) <= 1 {
		return nil
	}
	k := 1
	for k*2 < len(items) {
		k *= 2
	}
	if m < k {
		return append(auditPath(m, items[:k]), merkleRoot(items[k:]))
	}
	return append(auditPath(m-k, items[k:]), merkleRoot(items[:k]))
}

func FuzzVerify(f *testing.F) {
	raw, _ := os.ReadFile(filepath.Join("..", "testdata", "notary", "four-validators.proof.json"))
	f.Add(raw)
	f.Add([]byte(`{"format":"kingres-notary-proof/v1"}`))
	p, pin := loadFixture(f, "four-validators")
	f.Fuzz(func(t *testing.T, data []byte) {
		q, err := Parse(data)
		if err != nil {
			return
		}
		// whatever the bytes are, Verify must not panic, and a proof that is not the fixture must not verify as another log
		if reg, err := Verify(q, pin, opts(p)); err == nil && reg.Origin != q.Origin {
			t.Fatal("verified for another origin")
		}
	})
}

// synth builds a small chain of our own: validators with the given powers, a registry of one entry and a block that the validators in signers
// signed. It tests the counting rules at their boundaries, which a real network gives only once.
func synth(t testing.TB, powers []int64, signers []int, mutate func(*Header)) (*Proof, Pin) {
	t.Helper()
	var keys []ed25519.PrivateKey
	var vs []Validator
	for i, pw := range powers {
		seed := sha256.Sum256([]byte{byte(i), 7})
		k := ed25519.NewKeyFromSeed(seed[:])
		keys = append(keys, k)
		vs = append(vs, Validator{PubKey: k.Public().(ed25519.PublicKey), Power: pw})
	}
	const origin = "kingres.test/synth"
	entry := []byte(`{"origin":"` + origin + `","config":{"origin":"` + origin + `","keys":[],"epochs":false},"state":{"origin":"` + origin + `","size":7,"root":"AAAA","epoch":1},"height":3}`)
	leaf := append([]byte("L\x00"+origin+"\x00"), entry...)
	params := []byte("P\x00params\x00{}")
	root := merkleRoot([][]byte{params, leaf})
	h := Header{VersionBlock: 11, ChainID: "synth", Height: 9, Time: Time{Seconds: 1_800_000_000}, AppHash: root[:], ValidatorsHash: SetHash(vs),
		NextValidatorsHash: SetHash(vs), ProposerAddress: address(vs[0].PubKey), DataHash: bytes.Repeat([]byte{1}, 32)}
	if mutate != nil {
		mutate(&h)
	}
	id := BlockID{Hash: HeaderHash(&h), PartsTotal: 1, PartsHash: bytes.Repeat([]byte{2}, 32)}
	c := Commit{Height: 9, Round: 0, BlockID: id}
	for i, v := range vs {
		cs := CommitSig{Flag: FlagAbsent}
		for _, s := range signers {
			if s == i {
				ts := Time{Seconds: 1_800_000_001}
				cs = CommitSig{Flag: FlagCommit, Address: address(v.PubKey), Time: ts, Signature: ed25519.Sign(keys[i], VoteSignBytes("synth", 9, 0, id, ts))}
			}
		}
		c.Signatures = append(c.Signatures, cs)
	}
	lp := leafHash(params)
	p := &Proof{Format: Format, ChainID: "synth", Origin: origin, Registry: Registry{Leaf: leaf, Index: 1, Size: 2, Path: [][]byte{lp[:]}}, Header: h, Commit: c, Validators: vs}
	return p, Pin{ChainID: "synth", Validators: vs}
}

func TestQuorumIsMoreThanTwoThirdsExactly(t *testing.T) {
	now := Options{Now: time.Unix(1_800_000_100, 0)}
	// three validators of 10: two make 20 of 30, which is exactly two thirds and not more
	p, pin := synth(t, []int64{10, 10, 10}, []int{0, 1}, nil)
	if _, err := Verify(p, pin, now); err == nil || !strings.Contains(err.Error(), "more than two thirds") {
		t.Fatalf("exactly two thirds: %v", err)
	}
	p, pin = synth(t, []int64{10, 10, 10}, []int{0, 1, 2}, nil)
	if got, err := Verify(p, pin, now); err != nil || got.Size != 7 || got.SignedPower != 30 {
		t.Fatalf("all: %+v %v", got, err)
	}
	// weights count, not heads: one validator of 50 against two of 10 and 10 is 50 of 70, more than two thirds
	p, pin = synth(t, []int64{50, 10, 10}, []int{0, 1}, nil)
	if _, err := Verify(p, pin, now); err != nil {
		t.Fatalf("50+10 of 70 (60 > 46.7): %v", err)
	}
	p, pin = synth(t, []int64{50, 10, 10}, []int{1, 2}, nil)
	if _, err := Verify(p, pin, now); err == nil {
		t.Fatal("20 of 70 verified")
	}
	// four validators: three of four is 30 of 40 (more than two thirds), two of four is not
	p, pin = synth(t, []int64{10, 10, 10, 10}, []int{1, 2, 3}, nil)
	if _, err := Verify(p, pin, now); err != nil {
		t.Fatal(err)
	}
}

func TestHeaderOfAnotherSetIsRefusedEvenWhenSigned(t *testing.T) {
	// a block that the pinned validators signed, whose header names another validator set: it is not a block of the pinned chain state
	p, pin := synth(t, []int64{10, 10, 10}, []int{0, 1, 2}, func(h *Header) { h.ValidatorsHash = bytes.Repeat([]byte{8}, 32) })
	if _, err := Verify(p, pin, Options{Now: time.Unix(1_800_000_100, 0)}); err == nil || !strings.Contains(err.Error(), "validators hash") {
		t.Fatalf("%v", err)
	}
}

func TestSmallOrderValidatorKeysAndFutureTimesAreRefused(t *testing.T) {
	now := Options{Now: time.Unix(1_800_000_100, 0)}
	p, pin := synth(t, []int64{10, 10, 10}, []int{0, 1, 2}, nil)
	// a pinned key of small order (the identity point): a "signature" under it proves nothing
	ident := make([]byte, 32)
	ident[0] = 1
	bad := pin
	bad.Validators = append([]Validator(nil), pin.Validators...)
	bad.Validators[0].PubKey = ident
	if _, err := Verify(p, bad, now); err == nil || !strings.Contains(err.Error(), "small order") {
		t.Fatalf("a small-order pinned key: %v", err)
	}
	if err := CheckValidatorKey(ident); err == nil {
		t.Fatal("CheckValidatorKey")
	}
	if err := CheckValidatorKey(pin.Validators[0].PubKey); err != nil {
		t.Fatalf("a good key: %v", err)
	}
	// a block from the future (the block time is 1_800_000_000)
	early := Options{Now: time.Unix(1_800_000_000, 0).Add(-MaxClockSkew - time.Minute)}
	if _, err := Verify(p, pin, early); !errors.Is(err, ErrFuture) {
		t.Fatalf("a future block: %v", err)
	}
	if _, err := Verify(p, pin, Options{Now: time.Unix(1_800_000_000, 0).Add(-MaxClockSkew + time.Minute)}); err != nil {
		t.Fatalf("a block inside the skew: %v", err)
	}
	// a pin made in the future extends no trust period
	fut := pin
	fut.PinnedAt = time.Unix(1_800_000_100, 0).Add(MaxClockSkew + time.Minute)
	fut.TrustPeriod = 24 * time.Hour
	if _, err := Verify(p, fut, now); !errors.Is(err, ErrFuture) {
		t.Fatalf("a future pin: %v", err)
	}
}

func realKey(b byte) []byte {
	seed := sha256.Sum256([]byte{b, 99})
	return ed25519.NewKeyFromSeed(seed[:]).Public().(ed25519.PublicKey)
}
