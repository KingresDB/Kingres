// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package notaryproof verifies a registration proof of kingres-notary, the BFT notary of ledger checkpoints, with the standard library only.
//
// A proof says: "in the state of the notary after block H-1, the log with this origin was registered at this size and root", and it
// carries what a light client needs to check that without the notary and without CometBFT code:
//
//   - the registry entry (the leaf) and its audit path to the registry root, which is the application hash;
//   - the header of block H (it holds the application hash of the state after block H-1) and the commit of block H, the precommit
//     signatures of the validators over that header;
//   - the validator set of block H.
//
// The verifier checks that the validator set is exactly the one it pins (a different set is refused, with the instruction to refresh the
// pinned set from another channel: the long-range rule), that the set matches the header's validators hash, that the commit is for the
// header and carries signatures of more than two thirds of the voting power, that the audit path leads to the application hash of the
// header, and, for freshness, that the header time is not older than the policy allows. It reads the encodings of CometBFT v0.38 (the
// header hash, the canonical vote and the validator set hash), written here by hand and tested against that library's own output in
// the notary module (which this package does not import).
package notaryproof

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"sort"
	"time"
)

// Format is the value of the format field of a proof.
const Format = "kingres-notary-proof/v1"

// MaxClockSkew is how far ahead of the time of the check a block time or a pin time may be (clocks differ; a block of far in the future would pass every
// freshness check for ever).
const MaxClockSkew = 10 * time.Minute

// Limits of a proof (a proof is untrusted input).
const (
	MaxProofSize  = 4 << 20
	MaxValidators = 500
	MaxPathLength = 64
	MaxLeafSize   = 512 << 10
)

// Time is a protobuf timestamp.
type Time struct {
	Seconds int64 `json:"seconds"`
	Nanos   int32 `json:"nanos"`
}

// Go is the time as a time.Time.
func (t Time) Go() time.Time { return time.Unix(t.Seconds, int64(t.Nanos)).UTC() }

// BlockID identifies a block: the header hash and the part set header.
type BlockID struct {
	Hash       []byte `json:"hash"`
	PartsTotal uint32 `json:"parts_total"`
	PartsHash  []byte `json:"parts_hash"`
}

func (b BlockID) isZero() bool { return len(b.Hash) == 0 && b.PartsTotal == 0 && len(b.PartsHash) == 0 }

// Header is the block header of CometBFT v0.38.
type Header struct {
	VersionBlock       uint64  `json:"version_block"`
	VersionApp         uint64  `json:"version_app"`
	ChainID            string  `json:"chain_id"`
	Height             int64   `json:"height"`
	Time               Time    `json:"time"`
	LastBlockID        BlockID `json:"last_block_id"`
	LastCommitHash     []byte  `json:"last_commit_hash"`
	DataHash           []byte  `json:"data_hash"`
	ValidatorsHash     []byte  `json:"validators_hash"`
	NextValidatorsHash []byte  `json:"next_validators_hash"`
	ConsensusHash      []byte  `json:"consensus_hash"`
	AppHash            []byte  `json:"app_hash"`
	LastResultsHash    []byte  `json:"last_results_hash"`
	EvidenceHash       []byte  `json:"evidence_hash"`
	ProposerAddress    []byte  `json:"proposer_address"`
}

// Block id flags of a commit signature.
const (
	FlagAbsent = 1
	FlagCommit = 2
	FlagNil    = 3
)

// CommitSig is one validator's entry of a commit.
type CommitSig struct {
	Flag      int    `json:"flag"`
	Address   []byte `json:"address,omitempty"`
	Time      Time   `json:"time"`
	Signature []byte `json:"signature,omitempty"`
}

// Commit is the precommits of a block.
type Commit struct {
	Height     int64       `json:"height"`
	Round      int32       `json:"round"`
	BlockID    BlockID     `json:"block_id"`
	Signatures []CommitSig `json:"signatures"`
}

// Validator is a validator of the set: an Ed25519 key and a voting power.
type Validator struct {
	PubKey []byte `json:"pub_key"`
	Power  int64  `json:"power"`
}

// Registry is the entry of the registry and its audit path to the application hash.
type Registry struct {
	Leaf  []byte   `json:"leaf"`
	Index uint64   `json:"index"`
	Size  uint64   `json:"size"`
	Path  [][]byte `json:"path"`
}

// Proof is a registration proof.
type Proof struct {
	Format     string      `json:"format"`
	ChainID    string      `json:"chain_id"`
	Origin     string      `json:"origin"`
	Registry   Registry    `json:"registry"`
	Header     Header      `json:"header"`
	Commit     Commit      `json:"commit"`
	Validators []Validator `json:"validators"`
}

// Parse reads a proof strictly (unknown fields refused).
func Parse(data []byte) (*Proof, error) {
	if len(data) > MaxProofSize {
		return nil, fmt.Errorf("the proof has %d bytes, expected at most %d", len(data), MaxProofSize)
	}
	var p Proof
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("not a notary proof: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err == nil {
		return nil, errors.New("data after the notary proof")
	}
	if p.Format != Format {
		return nil, fmt.Errorf("the proof has format %q, expected %q", p.Format, Format)
	}
	return &p, nil
}

// Pin is what the trust file pins: the chain, the validator set and when it was pinned.
type Pin struct {
	ChainID    string
	Validators []Validator
	// PinnedAt and TrustPeriod: a set pinned longer ago than the trust period is not trusted until the auditor refreshes it (zero: no limit).
	PinnedAt    time.Time
	TrustPeriod time.Duration
}

// Errors the callers tell apart. ErrValidatorSetChanged and ErrPinExpired say how to go on: refresh the pinned set from another channel.
var (
	ErrValidatorSetChanged = errors.New("the proof is signed by a validator set that the trust file does not pin: a proof of another set is not accepted; refresh the pinned validator set from a channel you trust (the project's notary operators), and do not accept it from the proof itself")
	ErrPinExpired          = errors.New("the pinned validator set is older than the trust period: refresh it from a channel you trust before relying on a notary proof")
	ErrStale               = errors.New("the notary proof is older than the allowed age")
	ErrFuture              = errors.New("the notary proof is from the future: its block time (or the time the pin was made) is later than the time of the check by more than the allowed clock skew")
)

// Registered is what a verified proof establishes.
type Registered struct {
	Origin string
	// Size and Root are the registered checkpoint (the root as the base64 text of the registry).
	Size uint64
	Root string
	// Note is the registered signed checkpoint note, as signed.
	Note             []byte
	Epoch            int
	RegisteredHeight int64 // the block that registered it
	StateHeight      int64 // the block whose result the proof covers
	HeaderTime       time.Time
	Equivocating     bool
	Closed           bool
	// Successor is the origin the notary recorded as the successor of a closed log (empty for a log that is not closed).
	Successor   string
	SignedPower int64
	TotalPower  int64
}

// Options of Verify.
type Options struct {
	// Now is the time the check is made at (or the as-of time of an archive).
	Now time.Time
	// MaxAge is the oldest header time accepted (zero: not checked, and the caller says so).
	MaxAge time.Duration
}

// view is the part of the entry the verifier reads.
type view struct {
	Origin string `json:"origin"`
	State  struct {
		Origin string `json:"origin"`
		Size   uint64 `json:"size"`
		Root   string `json:"root"`
		Epoch  int    `json:"epoch"`
		Closed *struct {
			Successor string `json:"successor"`
		} `json:"closed"`
	} `json:"state"`
	Note         string          `json:"note"`
	Height       int64           `json:"height"`
	Equivocation json.RawMessage `json:"equivocation"`
}

// Verify checks a proof against a pin. A nil error means every statement of the package comment holds.
func Verify(p *Proof, pin Pin, opt Options) (*Registered, error) {
	if p == nil || p.Format != Format {
		return nil, errors.New("not a notary proof")
	}
	if len(p.Validators) == 0 || len(p.Validators) > MaxValidators || len(pin.Validators) == 0 || len(pin.Validators) > MaxValidators {
		return nil, fmt.Errorf("a validator set has 1 to %d validators", MaxValidators)
	}
	if len(p.Registry.Path) > MaxPathLength || len(p.Registry.Leaf) > MaxLeafSize || len(p.Commit.Signatures) > MaxValidators {
		return nil, errors.New("the proof exceeds the limits")
	}
	if p.ChainID == "" || p.ChainID != pin.ChainID {
		return nil, fmt.Errorf("the proof is for chain %q, the trust file pins chain %q", p.ChainID, pin.ChainID)
	}
	if pin.TrustPeriod > 0 && opt.Now.After(pin.PinnedAt.Add(pin.TrustPeriod)) {
		return nil, ErrPinExpired
	}
	if pin.PinnedAt.After(opt.Now.Add(MaxClockSkew)) {
		return nil, fmt.Errorf("%w: the validator set was pinned at %s", ErrFuture, pin.PinnedAt.Format(time.RFC3339))
	}
	pinned, err := canonicalSet(pin.Validators)
	if err != nil {
		return nil, fmt.Errorf("the pinned set: %w", err)
	}
	proofSet, err := canonicalSet(p.Validators)
	if err != nil {
		return nil, fmt.Errorf("the validator set of the proof: %w", err)
	}
	if !sameSet(pinned, proofSet) {
		return nil, ErrValidatorSetChanged
	}
	h := &p.Header
	if h.ChainID != p.ChainID || h.Height < 2 || h.Height != p.Commit.Height {
		return nil, errors.New("the header and the commit do not describe one block of the chain")
	}
	if !bytes.Equal(h.ValidatorsHash, SetHash(pinned)) {
		return nil, errors.New("the validators hash of the header is not the hash of the pinned set")
	}
	hh := HeaderHash(h)
	if len(hh) != 32 || !bytes.Equal(hh, p.Commit.BlockID.Hash) {
		return nil, errors.New("the commit is not for this header: the header hash differs from the block id of the commit")
	}
	signed, total, err := verifyCommit(p, pinned)
	if err != nil {
		return nil, err
	}
	if 3*signed <= 2*total {
		return nil, fmt.Errorf("signatures of %d of %d voting power, more than two thirds are needed", signed, total)
	}
	// the entry
	if len(p.Registry.Leaf) == 0 {
		return nil, errors.New("the proof has no entry")
	}
	prefix := "L\x00" + p.Origin + "\x00"
	if p.Origin == "" || !bytes.HasPrefix(p.Registry.Leaf, []byte(prefix)) {
		return nil, errors.New("the entry is not the entry of the origin")
	}
	var root [32]byte
	if len(h.AppHash) != 32 {
		return nil, errors.New("the application hash is not 32 bytes")
	}
	copy(root[:], h.AppHash)
	var path [][32]byte
	for _, s := range p.Registry.Path {
		if len(s) != 32 {
			return nil, errors.New("a path hash is not 32 bytes")
		}
		var x [32]byte
		copy(x[:], s)
		path = append(path, x)
	}
	if err := verifyInclusion(leafHash(p.Registry.Leaf), p.Registry.Index, p.Registry.Size, path, root); err != nil {
		return nil, err
	}
	var v view
	if err := json.Unmarshal(p.Registry.Leaf[len(prefix):], &v); err != nil {
		return nil, fmt.Errorf("the entry is not valid: %w", err)
	}
	if v.Origin != p.Origin || v.State.Origin != p.Origin {
		return nil, errors.New("the entry names another origin")
	}
	out := &Registered{Origin: p.Origin, Size: v.State.Size, Root: v.State.Root, Epoch: v.State.Epoch, RegisteredHeight: v.Height,
		StateHeight: h.Height - 1, HeaderTime: h.Time.Go(), Equivocating: len(v.Equivocation) > 0 && string(v.Equivocation) != "null",
		Closed: v.State.Closed != nil, SignedPower: signed, TotalPower: total}
	if v.State.Closed != nil {
		out.Successor = v.State.Closed.Successor
	}
	if v.Note != "" {
		n, err := decodeB64(v.Note)
		if err != nil {
			return nil, errors.New("the registered note is not base64")
		}
		out.Note = n
	}
	if out.HeaderTime.After(opt.Now.Add(MaxClockSkew)) {
		return out, fmt.Errorf("%w: the block is from %s", ErrFuture, out.HeaderTime.Format(time.RFC3339))
	}
	if opt.MaxAge > 0 && opt.Now.Sub(out.HeaderTime) > opt.MaxAge {
		return out, fmt.Errorf("%w: the block is from %s and the limit is %s", ErrStale, out.HeaderTime.Format(time.RFC3339), opt.MaxAge)
	}
	return out, nil
}

// --- validator sets ---

func address(pub []byte) []byte {
	s := sha256.Sum256(pub)
	return s[:20]
}

// canonicalSet checks a set and puts it in the order CometBFT keeps it in: voting power descending, then address ascending.
func canonicalSet(vs []Validator) ([]Validator, error) {
	out := append([]Validator(nil), vs...)
	seen := map[string]bool{}
	var total int64
	for _, v := range out {
		if len(v.PubKey) != ed25519.PublicKeySize || v.Power <= 0 {
			return nil, errors.New("a validator needs an Ed25519 key and a positive power")
		}
		if err := checkEd25519(v.PubKey); err != nil {
			return nil, fmt.Errorf("a validator key cannot be used: %w", err)
		}
		if seen[string(v.PubKey)] {
			return nil, errors.New("a validator is repeated")
		}
		seen[string(v.PubKey)] = true
		if total > (1<<60)-v.Power {
			return nil, errors.New("the total voting power is too large")
		}
		total += v.Power
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Power != out[j].Power {
			return out[i].Power > out[j].Power
		}
		return bytes.Compare(address(out[i].PubKey), address(out[j].PubKey)) < 0
	})
	return out, nil
}

func sameSet(a, b []Validator) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Power != b[i].Power || !bytes.Equal(a[i].PubKey, b[i].PubKey) {
			return false
		}
	}
	return true
}

// SetHash is the validators hash of CometBFT for a set (put in the order CometBFT keeps it in first).
func SetHash(vs []Validator) []byte {
	if c, err := canonicalSet(vs); err == nil {
		vs = c
	}
	leaves := make([][]byte, len(vs))
	for i, v := range vs {
		// SimpleValidator { PublicKey pub_key = 1 { bytes ed25519 = 1 }; int64 voting_power = 2 }
		pk := appendBytesField(nil, 1, v.PubKey)
		b := appendBytesField(nil, 1, pk)
		b = appendVarintField(b, 2, uint64(v.Power))
		leaves[i] = b
	}
	r := merkleRoot(leaves)
	return r[:]
}

// --- header hash ---

func appendVarint(b []byte, v uint64) []byte { return binary.AppendUvarint(b, v) }

func appendVarintField(b []byte, num int, v uint64) []byte {
	if v == 0 {
		return b
	}
	return appendVarint(appendVarint(b, uint64(num)<<3), v)
}

func appendBytesField(b []byte, num int, v []byte) []byte {
	b = appendVarint(b, uint64(num)<<3|2)
	b = appendVarint(b, uint64(len(v)))
	return append(b, v...)
}

// appendBytesFieldNonEmpty omits an empty value (proto3 scalar).
func appendBytesFieldNonEmpty(b []byte, num int, v []byte) []byte {
	if len(v) == 0 {
		return b
	}
	return appendBytesField(b, num, v)
}

func appendFixed64Field(b []byte, num int, v int64) []byte {
	if v == 0 {
		return b
	}
	b = appendVarint(b, uint64(num)<<3|1)
	return binary.LittleEndian.AppendUint64(b, uint64(v))
}

func encTime(t Time) []byte {
	var b []byte
	b = appendVarintField(b, 1, uint64(t.Seconds))
	b = appendVarintField(b, 2, uint64(int64(t.Nanos)))
	return b
}

func encPartSet(total uint32, hash []byte) []byte {
	b := appendVarintField(nil, 1, uint64(total))
	return appendBytesFieldNonEmpty(b, 2, hash)
}

// encBlockID is BlockID { bytes hash = 1; PartSetHeader part_set_header = 2 }, the part set header always written.
func encBlockID(id BlockID) []byte {
	b := appendBytesFieldNonEmpty(nil, 1, id.Hash)
	return appendBytesField(b, 2, encPartSet(id.PartsTotal, id.PartsHash))
}

// cdc is the encoding of a header field that CometBFT hashes: the protobuf wrapper message of the value, nothing for an empty value.
func cdcBytes(v []byte) []byte {
	if len(v) == 0 {
		return nil
	}
	return appendBytesField(nil, 1, v)
}

// HeaderHash is the hash CometBFT gives a header (the block id hash).
func HeaderHash(h *Header) []byte {
	if len(h.ValidatorsHash) == 0 {
		return nil
	}
	ver := appendVarintField(nil, 1, h.VersionBlock)
	ver = appendVarintField(ver, 2, h.VersionApp)
	var chain, height []byte
	if h.ChainID != "" {
		chain = appendBytesField(nil, 1, []byte(h.ChainID))
	}
	height = appendVarintField(nil, 1, uint64(h.Height))
	r := merkleRoot([][]byte{
		ver, chain, height, encTime(h.Time), encBlockID(h.LastBlockID),
		cdcBytes(h.LastCommitHash), cdcBytes(h.DataHash), cdcBytes(h.ValidatorsHash), cdcBytes(h.NextValidatorsHash),
		cdcBytes(h.ConsensusHash), cdcBytes(h.AppHash), cdcBytes(h.LastResultsHash), cdcBytes(h.EvidenceHash), cdcBytes(h.ProposerAddress),
	})
	return r[:]
}

// --- commit ---

// VoteSignBytes is what a validator signs for a precommit: the length-delimited CanonicalVote.
func VoteSignBytes(chainID string, height int64, round int32, id BlockID, t Time) []byte {
	var m []byte
	m = appendVarintField(m, 1, 2) // SIGNED_MSG_TYPE_PRECOMMIT
	m = appendFixed64Field(m, 2, height)
	m = appendFixed64Field(m, 3, int64(round))
	if !id.isZero() {
		// CanonicalBlockID { bytes hash = 1; CanonicalPartSetHeader part_set_header = 2 }
		cb := appendBytesFieldNonEmpty(nil, 1, id.Hash)
		cb = appendBytesField(cb, 2, encPartSet(id.PartsTotal, id.PartsHash))
		m = appendBytesField(m, 4, cb)
	}
	m = appendBytesField(m, 5, encTime(t))
	if chainID != "" {
		m = appendBytesField(m, 6, []byte(chainID))
	}
	return append(binary.AppendUvarint(nil, uint64(len(m))), m...)
}

func verifyCommit(p *Proof, set []Validator) (signed, total int64, err error) {
	byAddr := map[string]Validator{}
	for _, v := range set {
		byAddr[string(address(v.PubKey))] = v
		total += v.Power
	}
	seen := map[string]bool{}
	for i, s := range p.Commit.Signatures {
		switch s.Flag {
		case FlagAbsent:
			continue
		case FlagNil:
			continue // a vote for nil is not a vote for this block
		case FlagCommit:
		default:
			return 0, 0, fmt.Errorf("signature %d has the block id flag %d", i, s.Flag)
		}
		v, ok := byAddr[string(s.Address)]
		if !ok {
			return 0, 0, fmt.Errorf("signature %d is of an address that is not in the pinned set", i)
		}
		if seen[string(s.Address)] {
			return 0, 0, fmt.Errorf("signature %d repeats a validator", i)
		}
		seen[string(s.Address)] = true
		msg := VoteSignBytes(p.ChainID, p.Commit.Height, p.Commit.Round, p.Commit.BlockID, s.Time)
		if len(s.Signature) != ed25519.SignatureSize || !ed25519.Verify(v.PubKey, msg, s.Signature) {
			return 0, 0, fmt.Errorf("signature %d of a validator does not verify", i)
		}
		signed += v.Power
	}
	return signed, total, nil
}

// --- merkle (RFC 6962 / 9162) ---

func leafHash(data []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte{0})
	h.Write(data)
	var out [32]byte
	h.Sum(out[:0])
	return out
}

func nodeHash(l, r [32]byte) [32]byte {
	h := sha256.New()
	h.Write([]byte{1})
	h.Write(l[:])
	h.Write(r[:])
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// merkleRoot is the root over raw items (CometBFT's HashFromByteSlices).
func merkleRoot(items [][]byte) [32]byte {
	switch len(items) {
	case 0:
		return sha256.Sum256(nil)
	case 1:
		return leafHash(items[0])
	}
	k := 1 << (bits.Len(uint(len(items)-1)) - 1)
	return nodeHash(merkleRoot(items[:k]), merkleRoot(items[k:]))
}

func verifyInclusion(leaf [32]byte, index, size uint64, path [][32]byte, root [32]byte) error {
	if index >= size {
		return errors.New("inclusion proof: the index is not below the size")
	}
	fn, sn := index, size-1
	r := leaf
	for _, p := range path {
		if sn == 0 {
			return errors.New("inclusion proof: the path is longer than the tree is deep")
		}
		if fn&1 == 1 || fn == sn {
			r = nodeHash(p, r)
			if fn&1 == 0 {
				for fn&1 == 0 && fn != 0 {
					fn >>= 1
					sn >>= 1
				}
			}
		} else {
			r = nodeHash(r, p)
		}
		fn >>= 1
		sn >>= 1
	}
	if sn != 0 {
		return errors.New("inclusion proof: the path is shorter than the tree is deep")
	}
	if r != root {
		return errors.New("inclusion proof: the entry does not lead to the application hash of the block")
	}
	return nil
}

func decodeB64(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }

// CheckValidatorKey refuses a validator key that cannot be used: not the canonical encoding of a point of the curve, or of small order (a signature under
// such a key proves nothing).
func CheckValidatorKey(key []byte) error { return checkEd25519(key) }

// Claim is what the entry of a proof says, read WITHOUT checking anything: no signature, no audit path, no validator set. It is for a party
// that stores or serves a proof and wants to be sure the proof is about the checkpoint it will be shown beside (the publisher of a cluster);
// whoever relies on a proof calls Verify.
type Claim struct {
	Origin       string
	Size         uint64
	Root         string
	Epoch        int
	Closed       bool
	Equivocating bool
}

// ClaimOf reads the claim of the entry of a parsed proof.
func ClaimOf(p *Proof) (Claim, error) {
	prefix := "L\x00" + p.Origin + "\x00"
	if p.Origin == "" || !bytes.HasPrefix(p.Registry.Leaf, []byte(prefix)) {
		return Claim{}, errors.New("the entry is not the entry of the origin")
	}
	var v view
	if err := json.Unmarshal(p.Registry.Leaf[len(prefix):], &v); err != nil {
		return Claim{}, fmt.Errorf("the entry is not valid: %w", err)
	}
	if v.Origin != p.Origin || v.State.Origin != p.Origin {
		return Claim{}, errors.New("the entry names another origin")
	}
	return Claim{Origin: p.Origin, Size: v.State.Size, Root: v.State.Root, Epoch: v.State.Epoch, Closed: v.State.Closed != nil,
		Equivocating: len(v.Equivocation) > 0 && string(v.Equivocation) != "null"}, nil
}
