// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package registry is the state machine of the notary: a deterministic registry of the signed checkpoints of ledger logs. It imports no
// consensus engine and does no I/O; the ABCI application of kingres-notary drives it block by block, and the tests drive it directly.
//
// The registry executes no SQL and holds no member data: for each log origin it holds the latest checkpoint (size and root), the signed
// note, the keys that sign the log, the epoch records and the evidence of misbehaviour. A submission is accepted only if the note is
// signed by a key of the log and the consistency proof leads from the registered head to the new one. The rules for checkpoints and
// for the closing statements of epochs are those of the witness (package witness of the verifier module), applied here by the same code, so
// the notary and a witness cannot disagree about what is an extension, a fork or a legal successor.
//
// Determinism. The state changes only in Apply, from the transaction bytes and the block height. No clock, no randomness, no map
// iteration order: records are kept in a sorted list, and the state hash is the RFC 9162 Merkle root over them.
package registry

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// Version is the version of the state machine and of its transactions.
const Version = 1

// RulesVersion names the consensus rules of the state machine: the transaction formats, the decisions (which are those of the witness library of the verifier
// module, applied by its code) and the state hash. Validators of one network must run the same rule set: it is in the genesis, in the parameters leaf
// of the state (so the application hash of the first block already differs between binaries of different rules) and in every state file and snapshot.
// A change of any decision, in this package or in package witness, is a new rule set: change this string, regenerate the golden vectors
// (testdata/golden.json; the golden test fails until then), and upgrade the validators together (README, "Upgrades").
const RulesVersion = "kingres-notary-rules/1"

// Limits (denial of service by a member: every one of them is checked before anything is verified).
const (
	// The sizes are bounded so that the largest entry the registry can hold (the registered note, an equivocation with two notes, 16 refusals) stays
	// under the limit of a leaf that the verifier reads (notaryproof.MaxLeafSize); a test computes it.
	MaxTxSize         = 64 << 10
	MaxNoteSize       = 16 << 10
	MaxRefusalNote    = 8 << 10
	MaxProofHashes    = witness.MaxProofLines
	MaxLogs           = 1024
	MaxKeysPerLog     = 8
	MaxSuccessors     = 8
	MaxRefusalsPerLog = 16
	MaxMembers        = 64
)

// Result codes. A refusal that comes from the witness rules keeps the HTTP status that rule gives (400, 403, 404, 409, 422).
const (
	CodeOK = 0
	// Codes of the registry itself.
	CodeMalformed  = 1001
	CodeTooLarge   = 1002
	CodeFrozen     = 1003 // the log has recorded equivocation
	CodeGovernance = 1004
	CodeEvidence   = 1005 // the evidence is not valid
	CodeInternal   = 1007 // a panic in the decision, turned into a refusal
)

// Result is what a transaction did.
type Result struct {
	Code uint32
	Log  string
	// Data is the stored size (decimal) for a refusal because the old size is not the registered one, and empty otherwise.
	Data string
	// Kind names what a successful transaction was: "submit", "close", "equivocation", "refusal", "register_log" ("noop" for an idempotent repeat).
	Kind string
	// Origin is the log the transaction concerned, when known.
	Origin string
}

// OK says whether the transaction succeeded.
func (r Result) OK() bool { return r.Code == CodeOK }

// Member is a participant that may vote on the configuration (a new log).
type Member struct {
	ID  string `json:"id"`
	Key string `json:"key"` // base64 Ed25519
}

// LogConfig is the configuration of a log: its origin and the keys that sign its checkpoints.
type LogConfig struct {
	Origin     string   `json:"origin"`
	Keys       []string `json:"keys"` // base64 Ed25519
	Epochs     bool     `json:"epochs"`
	Successors []string `json:"successors,omitempty"`
}

// Genesis is the initial state.
type Genesis struct {
	// ChainID is the id of the chain; the application sets it from InitChain. It is in the state hash and in the votes of members.
	ChainID string `json:"chain_id"`
	// Rules is the rule set the network runs under; a binary of another rule set refuses the genesis (RulesVersion).
	Rules   string      `json:"rules"`
	Members []Member    `json:"members"`
	Logs    []LogConfig `json:"logs"`
}

// Equivocation is the proof that the key of a log signed two checkpoints of one size with different roots: both notes are kept.
type Equivocation struct {
	Size   uint64 `json:"size"`
	Note1  string `json:"note1"` // base64
	Note2  string `json:"note2"`
	Height int64  `json:"height"`
}

// Refusal records a submission that the registry refused although the note was signed by the key of the log, and that cannot be proven
// to be a fork by itself (a failed consistency proof can come from a careless submitter). It is recorded as such, bounded, and does not
// freeze the log.
type Refusal struct {
	Kind   string   `json:"kind"` // "inconsistent" or "closed-log"
	Height int64    `json:"height"`
	Old    uint64   `json:"old"`
	Size   uint64   `json:"size"`
	Note   string   `json:"note"` // base64
	Proof  []string `json:"proof,omitempty"`
}

// Entry is the record of one log.
type Entry struct {
	Origin string `json:"origin"`
	// Config is the configuration of the log: from genesis or a vote, or inherited through a closing statement.
	Config LogConfig `json:"config"`
	// State is the head, the epoch and the closing records, in the form the witness keeps them.
	State witness.State `json:"state"`
	// Note is the latest registered checkpoint as signed (base64), and Height the block that registered it.
	Note         string        `json:"note,omitempty"`
	Height       int64         `json:"height"`
	Equivocation *Equivocation `json:"equivocation,omitempty"`
	Refusals     []Refusal     `json:"refusals,omitempty"`
}

// Registry is the state. It is not safe for concurrent use except through Clone copies that are only read.
type Registry struct {
	// ChainID is the id of the chain the registry runs on.
	ChainID string
	Members []Member
	entries map[string]*Entry
	order   []string // sorted origins

	mu     sync.Mutex
	leaves []Hash // cached leaf hashes: params, then entries in order
	hash   *Hash
}

// New builds the state of a genesis document and refuses an invalid one.
func New(g Genesis) (*Registry, error) {
	if g.Rules != "" && g.Rules != RulesVersion {
		return nil, fmt.Errorf("the genesis is for the rule set %q and this binary has %q", g.Rules, RulesVersion)
	}
	if len(g.Members) > MaxMembers {
		return nil, fmt.Errorf("at most %d members", MaxMembers)
	}
	r := &Registry{entries: map[string]*Entry{}, ChainID: g.ChainID}
	seen, seenKey := map[string]bool{}, map[string]bool{}
	for _, m := range g.Members {
		if m.ID == "" || len(m.ID) > 64 || seen[m.ID] {
			return nil, fmt.Errorf("member id %q is empty, too long or repeated", m.ID)
		}
		seen[m.ID] = true
		if _, err := decodeKey(m.Key); err != nil {
			return nil, fmt.Errorf("member %q: %w", m.ID, err)
		}
		if seenKey[m.Key] {
			return nil, fmt.Errorf("member %q has the key of another member: two members with one key would count twice toward two thirds", m.ID)
		}
		seenKey[m.Key] = true
	}
	r.Members = append(r.Members, g.Members...)
	sort.Slice(r.Members, func(i, j int) bool { return r.Members[i].ID < r.Members[j].ID })
	for _, lc := range g.Logs {
		if err := r.addLog(lc, 0); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func decodeKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("a key is not 32 bytes of base64")
	}
	if err := checkEd25519(b); err != nil {
		return nil, fmt.Errorf("a key cannot be used: %w", err)
	}
	return b, nil
}

// checkConfig validates a log configuration against the logs already there.
func (r *Registry) checkConfig(lc LogConfig) error {
	if lc.Origin == "" || !witness.ValidName(lc.Origin) {
		return errors.New("the origin is not valid")
	}
	if len(lc.Keys) == 0 || len(lc.Keys) > MaxKeysPerLog {
		return fmt.Errorf("a log has 1 to %d keys", MaxKeysPerLog)
	}
	for _, k := range lc.Keys {
		if _, err := decodeKey(k); err != nil {
			return err
		}
	}
	if len(lc.Successors) > MaxSuccessors {
		return fmt.Errorf("at most %d successors", MaxSuccessors)
	}
	if len(lc.Successors) > 0 && !lc.Epochs {
		return errors.New("successors need epochs")
	}
	for _, s := range lc.Successors {
		if s == "" || !witness.ValidName(s) || s == lc.Origin {
			return fmt.Errorf("the successor %q is not valid", s)
		}
		if _, ok := r.entries[s]; ok {
			return fmt.Errorf("the successor %q is a log of the registry", s)
		}
	}
	if _, ok := r.entries[lc.Origin]; ok {
		return fmt.Errorf("the origin %q is already registered", lc.Origin)
	}
	// no declared successor of another log may be this origin, and none of these successors may be declared by another log (one
	// successor belongs to one log)
	for _, o := range r.order {
		e := r.entries[o]
		for _, s := range e.Config.Successors {
			if s == lc.Origin {
				return fmt.Errorf("the origin %q is a declared successor of %q", lc.Origin, e.Origin)
			}
			for _, t := range lc.Successors {
				if s == t {
					return fmt.Errorf("the successor %q already belongs to %q", s, e.Origin)
				}
			}
		}
	}
	return nil
}

func (r *Registry) addLog(lc LogConfig, height int64) error {
	if len(r.entries) >= MaxLogs {
		return fmt.Errorf("at most %d logs", MaxLogs)
	}
	if err := r.checkConfig(lc); err != nil {
		return err
	}
	r.entries[lc.Origin] = &Entry{Origin: lc.Origin, Config: lc, State: witness.State{Origin: lc.Origin, Epoch: 1}, Height: height}
	r.reindex()
	return nil
}

func (r *Registry) reindex() {
	r.order = r.order[:0]
	for o := range r.entries {
		r.order = append(r.order, o)
	}
	sort.Strings(r.order)
	r.invalidate()
}

func (r *Registry) invalidate() {
	r.mu.Lock()
	r.leaves, r.hash = nil, nil
	r.mu.Unlock()
}

// Clone is a deep copy.
func (r *Registry) Clone() *Registry {
	c := &Registry{ChainID: r.ChainID, Members: append([]Member(nil), r.Members...), entries: make(map[string]*Entry, len(r.entries))}
	for o, e := range r.entries {
		cp := *e
		cp.Config.Keys = append([]string(nil), e.Config.Keys...)
		cp.Config.Successors = append([]string(nil), e.Config.Successors...)
		cp.Refusals = append([]Refusal(nil), e.Refusals...)
		if e.Equivocation != nil {
			eq := *e.Equivocation
			cp.Equivocation = &eq
		}
		c.entries[o] = &cp
	}
	c.order = append([]string(nil), r.order...)
	return c
}

// Origins are the registered origins in order.
func (r *Registry) Origins() []string { return append([]string(nil), r.order...) }

// Lookup returns a copy of the entry of an origin.
func (r *Registry) Lookup(origin string) (Entry, bool) {
	e, ok := r.entries[origin]
	if !ok {
		return Entry{}, false
	}
	return *e, true
}

// --- state hash and proofs ---

// Leaf data. Leaf 0 holds the members (the registry's parameters); leaf i+1 holds the entry of the i-th origin. The data starts with a tag
// and the key so that a leaf of one kind can never be read as another.
func (r *Registry) paramsLeaf() []byte {
	b, _ := json.Marshal(struct {
		Version int      `json:"version"`
		Rules   string   `json:"rules"`
		ChainID string   `json:"chain_id"`
		Members []Member `json:"members"`
	}{Version, RulesVersion, r.ChainID, r.Members})
	return append([]byte("P\x00params\x00"), b...)
}

// EntryLeaf is the leaf data of an entry: "L", a zero byte, the origin, a zero byte and the JSON of the entry.
func EntryLeaf(e *Entry) []byte {
	b, _ := json.Marshal(e)
	return append([]byte("L\x00"+e.Origin+"\x00"), b...)
}

func (r *Registry) computeLeaves() []Hash {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.leaves != nil {
		return r.leaves
	}
	ls := make([]Hash, 0, len(r.order)+1)
	ls = append(ls, LeafHash(r.paramsLeaf()))
	for _, o := range r.order {
		ls = append(ls, LeafHash(EntryLeaf(r.entries[o])))
	}
	r.leaves = ls
	h := Root(ls)
	r.hash = &h
	return ls
}

// StateHash is the root of the state: the application hash of the block.
func (r *Registry) StateHash() Hash {
	r.computeLeaves()
	r.mu.Lock()
	defer r.mu.Unlock()
	return *r.hash
}

// EntryProof is the inclusion proof of one entry in the state hash.
type EntryProof struct {
	Leaf  []byte
	Index uint64
	Size  uint64
	Path  []Hash
	Root  Hash
}

// Prove returns the proof of the entry of origin.
func (r *Registry) Prove(origin string) (*EntryProof, error) {
	i := sort.SearchStrings(r.order, origin)
	if i >= len(r.order) || r.order[i] != origin {
		return nil, fmt.Errorf("the origin %q is not registered", origin)
	}
	ls := r.computeLeaves()
	path, err := InclusionPath(i+1, ls)
	if err != nil {
		return nil, err
	}
	return &EntryProof{Leaf: EntryLeaf(r.entries[origin]), Index: uint64(i + 1), Size: uint64(len(ls)), Path: path, Root: r.StateHash()}, nil
}

// --- persistence ---

type stored struct {
	Version int      `json:"version"`
	Rules   string   `json:"rules"`
	ChainID string   `json:"chain_id"`
	Members []Member `json:"members"`
	Entries []*Entry `json:"entries"`
}

// Marshal is the serialisation of the state (a snapshot, and the file of the application). It is canonical: the same state gives the same bytes.
func (r *Registry) Marshal() []byte {
	s := stored{Version: Version, Rules: RulesVersion, ChainID: r.ChainID, Members: r.Members}
	for _, o := range r.order {
		s.Entries = append(s.Entries, r.entries[o])
	}
	b, _ := json.Marshal(s)
	return b
}

// Unmarshal reads a serialised state and checks its structure.
func Unmarshal(data []byte) (*Registry, error) {
	var s stored
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("the state is not valid: %w", err)
	}
	if s.Version != Version {
		return nil, fmt.Errorf("the state has version %d, expected %d", s.Version, Version)
	}
	if s.Rules != RulesVersion {
		return nil, fmt.Errorf("the state was written under the rule set %q and this binary has %q: a state is read only by the binary of its rules", s.Rules, RulesVersion)
	}
	r := &Registry{Members: s.Members, ChainID: s.ChainID, entries: map[string]*Entry{}}
	for _, e := range s.Entries {
		if e == nil || e.Origin == "" || r.entries[e.Origin] != nil || e.Config.Origin != e.Origin {
			return nil, errors.New("the state has a bad or repeated entry")
		}
		r.entries[e.Origin] = e
	}
	r.reindex()
	return r, nil
}

// --- transactions ---

// Tx is a transaction. Exactly the fields of its kind are set.
type Tx struct {
	V    int    `json:"v"`
	Kind string `json:"kind"` // "submit", "close", "report", "register_log"

	// submit and close
	Old   uint64   `json:"old,omitempty"`
	Proof []string `json:"proof,omitempty"`
	Note  string   `json:"note,omitempty"` // base64 of the signed note

	// report
	Report *Report `json:"report,omitempty"`

	// register_log
	Log   *LogConfig `json:"log,omitempty"`
	Votes []Vote     `json:"votes,omitempty"`
}

// Report is evidence. Type "equivocation" carries one or two notes (one is compared with the registered head); type "refusal" carries a
// submission that the registry refuses with evidence.
type Report struct {
	Type  string   `json:"type"`
	Notes []string `json:"notes,omitempty"`
	Old   uint64   `json:"old,omitempty"`
	Proof []string `json:"proof,omitempty"`
	Note  string   `json:"note,omitempty"`
}

// Vote is the signature of a member over a log configuration.
type Vote struct {
	Member string `json:"member"`
	Sig    string `json:"sig"` // base64 Ed25519 over VoteMessage
}

// VoteMessage is what a member signs to approve the registration of a log: the chain id is in it, so the votes of one network cannot be replayed in another
// that has the same members.
func VoteMessage(chainID string, lc LogConfig) []byte {
	b, _ := json.Marshal(lc)
	return append([]byte("kingres-notary-register-log/v2\n"+chainID+"\n"), b...)
}

// Encode is the wire form of a transaction.
func (t Tx) Encode() []byte {
	t.V = Version
	b, _ := json.Marshal(t)
	return b
}

// DecodeTx parses a transaction strictly: unknown fields, trailing data and a wrong version are refused.
func DecodeTx(b []byte) (*Tx, error) {
	if len(b) > MaxTxSize {
		return nil, fmt.Errorf("the transaction has %d bytes, expected at most %d", len(b), MaxTxSize)
	}
	var t Tx
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("not a transaction: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err == nil || !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the transaction")
	}
	if t.V != Version {
		return nil, fmt.Errorf("transaction version %d, expected %d", t.V, Version)
	}
	return &t, nil
}

func refusal(code uint32, format string, a ...any) Result {
	return Result{Code: code, Log: fmt.Sprintf(format, a...)}
}

func decodeNote(s string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) == 0 || len(b) > MaxNoteSize {
		return nil, errors.New("the note is not base64 of 1 to 65536 bytes")
	}
	return b, nil
}

func decodeProof(p []string) ([][32]byte, error) {
	if len(p) > MaxProofHashes {
		return nil, fmt.Errorf("the proof has %d hashes, expected at most %d", len(p), MaxProofHashes)
	}
	out := make([][32]byte, 0, len(p))
	for _, s := range p {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(b) != 32 {
			return nil, errors.New("a proof hash is not 32 bytes of base64")
		}
		var h [32]byte
		copy(h[:], b)
		out = append(out, h)
	}
	return out, nil
}

// EncodeProof is the wire form of a consistency proof.
func EncodeProof(p []Hash) []string {
	out := make([]string, 0, len(p))
	for _, h := range p {
		out = append(out, base64.StdEncoding.EncodeToString(h[:]))
	}
	return out
}

// change is what a transaction does to the state, decided without changing it.
type change func(r *Registry)

// Check decides a transaction against the current state and changes nothing (CheckTx).
func (r *Registry) Check(raw []byte) Result {
	res, _ := r.decide(raw, 0)
	return res
}

// Apply decides a transaction and, if it succeeds, changes the state (FinalizeBlock). A refused transaction changes nothing.
func (r *Registry) Apply(height int64, raw []byte) (res Result) {
	result, ch := r.decide(raw, height)
	if !result.OK() || ch == nil {
		return result
	}
	// The change runs on a copy, inside its own recover: a panic in it (like one in the decision) is the same fixed refusal on every validator and
	// leaves the state as it was, never half changed. Only a change that finished is swapped in.
	defer func() {
		if p := recover(); p != nil {
			res = Result{Code: CodeInternal, Log: "the transaction could not be applied"}
		}
	}()
	c := r.Clone()
	ch(c)
	if panicHook != nil {
		panicHook("apply") // a test panics after the change was made on the copy
	}
	r.entries, r.order, r.Members = c.entries, c.order, c.Members
	r.invalidate()
	return result
}

// epoch0 is the fixed time the witness rules are given: the registry reads no clock.
var epoch0 = time.Unix(0, 0)

// panicHook lets a test make the decision panic.
var panicHook func(kind string)

func (r *Registry) decide(raw []byte, height int64) (res Result, ch change) {
	// A panic in the decision would halt every validator on the same block and again after every restart (the block stays in the store), so
	// it becomes a fixed refusal: the same on every validator, with no change of state.
	defer func() {
		if p := recover(); p != nil {
			res, ch = Result{Code: CodeInternal, Log: "the transaction could not be decided"}, nil
		}
	}()
	if len(raw) > MaxTxSize {
		return refusal(CodeTooLarge, "the transaction is larger than %d bytes", MaxTxSize), nil
	}
	t, err := DecodeTx(raw)
	if err != nil {
		return refusal(CodeMalformed, "%v", err), nil
	}
	// one effect has one spelling: only the canonical encoding is accepted, so a valid transaction cannot be replayed under other bytes
	if !bytes.Equal(t.Encode(), raw) {
		return refusal(CodeMalformed, "not the canonical encoding of the transaction (the JSON of the notary tool, no extra space or other field order)"), nil
	}
	if panicHook != nil {
		panicHook(t.Kind)
	}
	switch t.Kind {
	case "submit":
		return r.decideSubmit(t, height)
	case "close":
		return r.decideClose(t, height)
	case "report":
		return r.decideReport(t, height)
	case "register_log":
		return r.decideRegister(t, height)
	}
	return refusal(CodeMalformed, "unknown transaction kind %q", t.Kind), nil
}

// logOf is the witness configuration of an entry.
func (e *Entry) logOf() (*witness.Log, error) {
	lg := &witness.Log{Origin: e.Origin, Epochs: e.Config.Epochs, Successors: e.Config.Successors}
	for _, k := range e.Config.Keys {
		pk, err := decodeKey(k)
		if err != nil {
			return nil, err
		}
		lg.Keys = append(lg.Keys, pk)
	}
	return lg, nil
}

func parseAdd(old uint64, proofS []string, noteS string) (*witness.AddRequest, [][32]byte, []byte, *Result) {
	noteB, err := decodeNote(noteS)
	if err != nil {
		r := refusal(CodeMalformed, "%v", err)
		return nil, nil, nil, &r
	}
	proof, err := decodeProof(proofS)
	if err != nil {
		r := refusal(CodeMalformed, "%v", err)
		return nil, nil, nil, &r
	}
	body, err := witness.EncodeAddRequest(old, proof, noteB)
	if err != nil {
		r := refusal(CodeMalformed, "%v", err)
		return nil, nil, nil, &r
	}
	req, err := witness.ParseAddRequest(body)
	if err != nil {
		r := refusal(CodeMalformed, "%v", err)
		return nil, nil, nil, &r
	}
	return req, proof, noteB, nil
}

func (r *Registry) decideSubmit(t *Tx, height int64) (Result, change) {
	req, _, _, bad := parseAdd(t.Old, t.Proof, t.Note)
	if bad != nil {
		return *bad, nil
	}
	origin := req.Origin()
	e, ok := r.entries[origin]
	if !ok {
		return Result{Code: http.StatusNotFound, Log: fmt.Sprintf("the origin %q is not registered", origin), Origin: origin}, nil
	}
	if e.Equivocation != nil {
		return Result{Code: CodeFrozen, Log: fmt.Sprintf("the log %q has recorded equivocation and accepts nothing", origin), Origin: origin}, nil
	}
	lg, err := e.logOf()
	if err != nil {
		return Result{Code: http.StatusInternalServerError, Log: err.Error(), Origin: origin}, nil
	}
	st := e.State
	d := witness.AddCheckpoint(lg, &st, req, epoch0)
	if d.Status != http.StatusOK {
		res := Result{Code: uint32(d.Status), Log: d.Reason, Origin: origin}
		if d.Status == http.StatusConflict {
			res.Data = fmt.Sprint(st.Size)
		}
		return res, nil
	}
	if e.Note != "" && e.State.Size == d.Next.Size && e.State.Root == d.Next.Root {
		return Result{Kind: "noop", Origin: origin, Log: "the checkpoint is the registered head"}, nil
	}
	next := d.Next
	note := t.Note
	return Result{Kind: "submit", Origin: origin}, func(r *Registry) {
		en := r.entries[origin]
		en.State = *next
		en.State.CosignedAt = 0
		en.State.Note = ""
		en.Note = note
		en.Height = height
	}
}

func (r *Registry) decideClose(t *Tx, height int64) (Result, change) {
	noteB, err := decodeNote(t.Note)
	if err != nil {
		return refusal(CodeMalformed, "%v", err), nil
	}
	// the origin of the statement is the second line of its text
	text, perr := parseNoteText(noteB)
	if perr != nil {
		return refusal(http.StatusBadRequest, "the closing statement is not a signed note: %v", perr), nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) < 3 {
		return refusal(CodeMalformed, "the closing statement is too short"), nil
	}
	origin := lines[1]
	e, ok := r.entries[origin]
	if !ok {
		return Result{Code: http.StatusNotFound, Log: "the origin of the statement is not registered", Origin: origin}, nil
	}
	if e.Equivocation != nil {
		return Result{Code: CodeFrozen, Log: fmt.Sprintf("the log %q has recorded equivocation and accepts nothing", origin), Origin: origin}, nil
	}
	lg, err := e.logOf()
	if err != nil {
		return Result{Code: http.StatusInternalServerError, Log: err.Error(), Origin: origin}, nil
	}
	var succ *witness.State
	if c, cerr := witness.ParseClosing([]byte(text)); cerr == nil {
		if se, ok := r.entries[c.New]; ok {
			s := se.State
			succ = &s
		}
	}
	st := e.State
	d := witness.CloseLog(lg, &st, succ, noteB, epoch0)
	if d.Status != http.StatusOK {
		return Result{Code: uint32(d.Status), Log: d.Reason, Origin: origin}, nil
	}
	if d.Next == nil { // the log is already closed with this successor
		return Result{Kind: "noop", Origin: origin, Log: d.Reason}, nil
	}
	next, child := d.Next, d.Also
	cl, lerr := witness.LogOf(child)
	if lerr != nil {
		return Result{Code: http.StatusInternalServerError, Log: "the successor log cannot be built: " + lerr.Error(), Origin: origin}, nil
	}
	cfg := LogConfig{Origin: child.Origin, Epochs: true, Successors: child.Successors}
	for _, k := range cl.Keys {
		cfg.Keys = append(cfg.Keys, base64.StdEncoding.EncodeToString(k))
	}
	return Result{Kind: "close", Origin: origin}, func(r *Registry) {
		en := r.entries[origin]
		en.State = *next
		en.State.CosignedAt = 0
		en.Height = height
		ch := *child
		ch.Keys = nil // the keys live in the configuration of the entry
		r.entries[child.Origin] = &Entry{Origin: child.Origin, Config: cfg, State: ch, Height: height}
		r.reindex()
	}
}

func (r *Registry) decideRegister(t *Tx, height int64) (Result, change) {
	if t.Log == nil || len(t.Votes) == 0 || len(t.Votes) > MaxMembers {
		return refusal(CodeMalformed, "register_log needs a log and votes"), nil
	}
	if len(r.entries) >= MaxLogs {
		return refusal(CodeGovernance, "the registry holds %d logs, the most it accepts", MaxLogs), nil
	}
	if err := r.checkConfig(*t.Log); err != nil {
		return refusal(CodeGovernance, "%v", err), nil
	}
	msg := VoteMessage(r.ChainID, *t.Log)
	counted := map[string]bool{}
	for _, v := range t.Votes {
		var key ed25519.PublicKey
		for _, m := range r.Members {
			if m.ID == v.Member {
				key, _ = decodeKey(m.Key)
			}
		}
		sig, err := base64.StdEncoding.DecodeString(v.Sig)
		if key == nil || err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(key, msg, sig) {
			return refusal(CodeGovernance, "the vote of %q is not valid", v.Member), nil
		}
		counted[v.Member] = true
	}
	// more than two thirds of the members
	if 3*len(counted) <= 2*len(r.Members) {
		return refusal(CodeGovernance, "%d of %d members voted, more than two thirds are needed", len(counted), len(r.Members)), nil
	}
	lc := *t.Log
	lc.Keys = append([]string(nil), lc.Keys...)
	lc.Successors = append([]string(nil), lc.Successors...)
	return Result{Kind: "register_log", Origin: lc.Origin}, func(r *Registry) {
		r.entries[lc.Origin] = &Entry{Origin: lc.Origin, Config: lc, State: witness.State{Origin: lc.Origin, Epoch: 1}, Height: height}
		r.reindex()
	}
}

// parseNoteText returns the text of a note (up to and including the newline before the blank line), without verifying it; the callers
// verify before they rely on it.
func parseNoteText(note []byte) (string, error) {
	i := bytes.Index(note, []byte("\n\n"))
	if i < 0 {
		return "", errors.New("no blank line before the signatures")
	}
	return string(note[:i+1]), nil
}

type headNote struct {
	size uint64
	root Hash
	raw  []byte
}

// verifiedNote verifies a note against the keys of an entry and returns its size and root.
func verifiedNote(e *Entry, raw []byte) (*headNote, error) {
	lg, err := e.logOf()
	if err != nil {
		return nil, err
	}
	sk, err := lg.SignedKeys()
	if err != nil {
		return nil, err
	}
	cp, _, err := witness.ParseCheckpointNote(raw, sk, e.Origin)
	if err != nil {
		return nil, err
	}
	return &headNote{size: cp.Size, root: cp.Root, raw: raw}, nil
}

func (r *Registry) decideReport(t *Tx, height int64) (Result, change) {
	if t.Report == nil {
		return refusal(CodeMalformed, "report needs a report"), nil
	}
	rp := t.Report
	switch rp.Type {
	case "equivocation":
		return r.decideEquivocation(rp, height)
	case "refusal":
		return r.decideRefusal(rp, height)
	}
	return refusal(CodeMalformed, "unknown report type %q", rp.Type), nil
}

func originOfNote(raw []byte) string {
	first, _, _ := strings.Cut(string(raw), "\n")
	return first
}

func (r *Registry) decideEquivocation(rp *Report, height int64) (Result, change) {
	if len(rp.Notes) < 1 || len(rp.Notes) > 2 {
		return refusal(CodeEvidence, "an equivocation report carries one or two notes"), nil
	}
	var raws [][]byte
	for _, s := range rp.Notes {
		b, err := decodeNote(s)
		if err != nil {
			return refusal(CodeMalformed, "%v", err), nil
		}
		raws = append(raws, b)
	}
	origin := originOfNote(raws[0])
	e, ok := r.entries[origin]
	if !ok {
		return Result{Code: http.StatusNotFound, Log: fmt.Sprintf("the origin %q is not registered", origin), Origin: origin}, nil
	}
	a, err := verifiedNote(e, raws[0])
	if err != nil {
		return Result{Code: CodeEvidence, Log: fmt.Sprintf("the first note is not a checkpoint signed by a key of the log: %v", err), Origin: origin}, nil
	}
	var b *headNote
	if len(raws) == 2 {
		b, err = verifiedNote(e, raws[1])
		if err != nil {
			return Result{Code: CodeEvidence, Log: fmt.Sprintf("the second note is not a checkpoint signed by a key of the log: %v", err), Origin: origin}, nil
		}
	} else {
		if e.Note == "" {
			return Result{Code: CodeEvidence, Log: "the log has no registered head to compare the note with", Origin: origin}, nil
		}
		hb, _ := base64.StdEncoding.DecodeString(e.Note)
		b, err = verifiedNote(e, hb)
		if err != nil {
			return Result{Code: http.StatusInternalServerError, Log: err.Error(), Origin: origin}, nil
		}
	}
	if a.size != b.size || a.root == b.root {
		return Result{Code: CodeEvidence, Log: "the notes are not two checkpoints of one size with different roots", Origin: origin}, nil
	}
	if e.Equivocation != nil {
		return Result{Kind: "noop", Origin: origin, Log: "the equivocation of this log is already recorded"}, nil
	}
	eq := &Equivocation{Size: a.size, Note1: base64.StdEncoding.EncodeToString(a.raw), Note2: base64.StdEncoding.EncodeToString(b.raw), Height: height}
	return Result{Kind: "equivocation", Origin: origin}, func(r *Registry) {
		r.entries[origin].Equivocation = eq
	}
}

func (r *Registry) decideRefusal(rp *Report, height int64) (Result, change) {
	req, proof, noteB, bad := parseAdd(rp.Old, rp.Proof, rp.Note)
	if bad != nil {
		return *bad, nil
	}
	origin := req.Origin()
	e, ok := r.entries[origin]
	if !ok {
		return Result{Code: http.StatusNotFound, Log: fmt.Sprintf("the origin %q is not registered", origin), Origin: origin}, nil
	}
	lg, err := e.logOf()
	if err != nil {
		return Result{Code: http.StatusInternalServerError, Log: err.Error(), Origin: origin}, nil
	}
	st := e.State
	d := witness.AddCheckpoint(lg, &st, req, epoch0)
	if len(noteB) > MaxRefusalNote {
		return Result{Code: CodeEvidence, Log: fmt.Sprintf("the note has %d bytes: a refusal is recorded only for a note of at most %d bytes", len(noteB), MaxRefusalNote), Origin: origin}, nil
	}
	if d.Evidence != "fork" && d.Evidence != "closed-log" {
		return Result{Code: CodeEvidence, Log: "the registry does not refuse this submission as a fork or as growth of a closed log", Origin: origin}, nil
	}
	hn, err := verifiedNote(e, noteB)
	if err != nil {
		return Result{Code: CodeEvidence, Log: err.Error(), Origin: origin}, nil
	}
	if d.Evidence == "fork" && hn.size == st.Size {
		return Result{Code: CodeEvidence, Log: "a checkpoint of the registered size with another root is equivocation: report it as such", Origin: origin}, nil
	}
	if len(e.Refusals) >= MaxRefusalsPerLog {
		return Result{Code: CodeEvidence, Log: fmt.Sprintf("the log already has %d recorded refusals, the most that is kept", MaxRefusalsPerLog), Origin: origin}, nil
	}
	kind := "inconsistent"
	if d.Evidence == "closed-log" {
		kind = "closed-log"
	}
	rf := Refusal{Kind: kind, Height: height, Old: rp.Old, Size: hn.size, Note: base64.StdEncoding.EncodeToString(noteB), Proof: EncodeProof(proof)}
	return Result{Kind: "refusal", Origin: origin}, func(r *Registry) {
		en := r.entries[origin]
		en.Refusals = append(en.Refusals, rf)
	}
}

// Voters returns the distinct members whose votes a register_log transaction carries, sorted; nil for a transaction that is not one or does not
// decode. It reads the votes only: whether they are valid is the decision of Check, and the application asks after Check accepted the transaction.
func Voters(tx []byte) []string {
	t, err := DecodeTx(tx)
	if err != nil || t.Kind != "register_log" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, v := range t.Votes {
		if !seen[v.Member] {
			seen[v.Member] = true
			out = append(out, v.Member)
		}
	}
	sort.Strings(out)
	return out
}
