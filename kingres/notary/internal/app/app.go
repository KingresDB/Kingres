// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package app is the ABCI application of kingres-notary: it drives the registry (package registry) block by block, keeps its state in a file under
// the data directory, serves entry proofs from the last heights, and keeps state-sync snapshots. It contains no consensus code.
package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	abci "github.com/cometbft/cometbft/abci/types"

	"github.com/KingresDB/Kingres/kingres/notary/registry"
)

// Version is reported to CometBFT as the application version.
const Version = "kingres-notary/1"

// History is how many heights of registry state are kept for proofs.
const History = 256

// SnapshotChunkSize is the size of a state-sync chunk.
const SnapshotChunkSize = 1 << 20

// MaxSnapshotChunks bounds a snapshot offered to this node: the state is bounded by the number of logs and their notes, and an offer is checked only after
// all its chunks are held (64 MiB at most), so a hostile offer cannot make a syncing node allocate gigabytes.
const MaxSnapshotChunks = 64

// SnapshotFormat is the format number of the snapshots.
const SnapshotFormat = 1

// Options of the application.
type Options struct {
	// Dir is the directory of the state file and the snapshots.
	Dir string
	// SnapshotInterval is the number of blocks between snapshots (0: none); KeepSnapshots how many are kept (default 3).
	SnapshotInterval int64
	KeepSnapshots    int
}

// stateFile is the durable state: written after every block with a file sync and a rename.
type stateFile struct {
	Height   int64           `json:"height"`
	AppHash  string          `json:"app_hash"` // hex
	Registry json.RawMessage `json:"registry"`
}

// App is the application.
type App struct {
	abci.BaseApplication
	opt Options

	mu        sync.Mutex
	committed *registry.Registry // state after Height; never changed after Commit
	pending   *registry.Registry // state of the block being finalised
	height    int64
	appHash   []byte
	history   map[int64]*registry.Registry

	restore *restoring
	limit   *limiter
	members *limiter
}

type restoring struct {
	snap   *abci.Snapshot
	appH   []byte
	chunks map[uint32][]byte
}

// New opens the application, loading its state file when there is one.
func New(opt Options) (*App, error) {
	if opt.Dir == "" {
		return nil, errors.New("no data directory")
	}
	if opt.KeepSnapshots == 0 {
		opt.KeepSnapshots = 3
	}
	if err := os.MkdirAll(filepath.Join(opt.Dir, "snapshots"), 0o700); err != nil {
		return nil, err
	}
	// a crash between creating and renaming a file leaves a temporary file: they are removed at start
	for _, d := range []string{opt.Dir, filepath.Join(opt.Dir, "snapshots")} {
		if ents, err := os.ReadDir(d); err == nil {
			for _, e := range ents {
				if !e.IsDir() && strings.Contains(e.Name(), ".tmp") {
					_ = os.Remove(filepath.Join(d, e.Name()))
				}
			}
		}
	}
	a := &App{opt: opt, history: map[int64]*registry.Registry{}, limit: newLimiter(time.Now), members: newMemberLimiter(time.Now)}
	b, err := os.ReadFile(a.statePath())
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		var sf stateFile
		if err := json.Unmarshal(b, &sf); err != nil {
			return nil, fmt.Errorf("the state file is not valid: %w", err)
		}
		r, err := registry.Unmarshal(sf.Registry)
		if err != nil {
			return nil, err
		}
		h := r.StateHash()
		if hex.EncodeToString(h[:]) != sf.AppHash {
			return nil, errors.New("the state file does not match its application hash: it is damaged or was changed")
		}
		a.committed, a.height, a.appHash = r, sf.Height, h[:]
		a.history[a.height] = r
	}
	return a, nil
}

func (a *App) statePath() string { return filepath.Join(a.opt.Dir, "app-state.json") }

// Height is the last committed height.
func (a *App) Height() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.height
}

// StateHash is the application hash of the last committed block.
func (a *App) StateHash() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]byte(nil), a.appHash...)
}

// Registry is a snapshot of the committed state for reading (it must not be changed).
func (a *App) Registry(height int64) (*registry.Registry, int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.committed == nil {
		return nil, 0, errors.New("the chain has no state yet")
	}
	if height == 0 {
		return a.committed, a.height, nil
	}
	if height > a.height {
		return nil, 0, fmt.Errorf("height %d is above the last committed height %d", height, a.height)
	}
	r, ok := a.history[height]
	if !ok {
		return nil, 0, fmt.Errorf("the state of height %d is no longer kept (the last %d heights are)", height, History)
	}
	return r, height, nil
}

func (a *App) Info(_ context.Context, _ *abci.RequestInfo) (*abci.ResponseInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return &abci.ResponseInfo{Data: "kingres-notary", Version: Version + " " + registry.RulesVersion, AppVersion: registry.Version, LastBlockHeight: a.height, LastBlockAppHash: a.appHash}, nil
}

func (a *App) InitChain(_ context.Context, req *abci.RequestInitChain) (*abci.ResponseInitChain, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var g registry.Genesis
	dec := json.NewDecoder(bytes.NewReader(req.AppStateBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return nil, fmt.Errorf("the app_state of the genesis is not a registry genesis: %w", err)
	}
	if g.Rules != registry.RulesVersion {
		return nil, fmt.Errorf("the genesis is for the rule set %q and this binary runs %q: every validator of a network runs one rule set; use the binary of the network or a new genesis", g.Rules, registry.RulesVersion)
	}
	if g.ChainID != "" && g.ChainID != req.ChainId {
		return nil, fmt.Errorf("the genesis names the chain %q and the chain is %q", g.ChainID, req.ChainId)
	}
	g.ChainID = req.ChainId
	r, err := registry.New(g)
	if err != nil {
		return nil, fmt.Errorf("the registry genesis is not valid: %w", err)
	}
	h := r.StateHash()
	a.committed, a.height, a.appHash = r, 0, h[:]
	a.history[0] = r
	if err := a.persist(); err != nil {
		return nil, err
	}
	return &abci.ResponseInitChain{AppHash: h[:]}, nil
}

func (a *App) CheckTx(_ context.Context, req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	a.mu.Lock()
	r := a.committed
	a.mu.Unlock()
	if r == nil {
		return &abci.ResponseCheckTx{Code: registry.CodeMalformed, Log: "the chain has no state yet"}, nil
	}
	res := r.Check(req.Tx)
	if res.OK() && res.Kind == "noop" {
		// an idempotent repeat is a success for the submitter, but it must not take room in a block: it is refused here (the local API answers it
		// without broadcasting)
		return &abci.ResponseCheckTx{Code: CodeNoop, Log: "already registered: " + res.Log}, nil
	}
	if res.OK() && req.Type != abci.CheckTxType_Recheck && !a.limit.allow(res.Origin) {
		return &abci.ResponseCheckTx{Code: CodeRateLimited, Log: "too many transactions for this log: try again in a few seconds"}, nil
	}
	if res.OK() && req.Type != abci.CheckTxType_Recheck && res.Kind == "register_log" && !a.members.allowAll(registry.Voters(req.Tx)) {
		a.limit.refund(res.Origin) // the registration was refused: it must not have cost its log a token either
		return &abci.ResponseCheckTx{Code: CodeRateLimited, Log: "too many votes of one member: try again in a few seconds"}, nil
	}
	return &abci.ResponseCheckTx{Code: res.Code, Log: res.Log, Data: []byte(res.Data)}, nil
}

// PrepareProposal keeps the transactions as they are (CometBFT bounds their size).
func (a *App) PrepareProposal(_ context.Context, req *abci.RequestPrepareProposal) (*abci.ResponsePrepareProposal, error) {
	var txs [][]byte
	var total int64
	for _, tx := range req.Txs {
		if len(tx) > registry.MaxTxSize {
			continue
		}
		total += int64(len(tx))
		if total > req.MaxTxBytes {
			break
		}
		txs = append(txs, tx)
	}
	return &abci.ResponsePrepareProposal{Txs: txs}, nil
}

// ProcessProposal refuses a block with a transaction above the size limit: that is stateless and the same on every validator.
func (a *App) ProcessProposal(_ context.Context, req *abci.RequestProcessProposal) (*abci.ResponseProcessProposal, error) {
	for _, tx := range req.Txs {
		if len(tx) > registry.MaxTxSize {
			return &abci.ResponseProcessProposal{Status: abci.ResponseProcessProposal_REJECT}, nil
		}
	}
	return &abci.ResponseProcessProposal{Status: abci.ResponseProcessProposal_ACCEPT}, nil
}

func (a *App) FinalizeBlock(_ context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.committed == nil {
		return nil, errors.New("the chain has no state yet")
	}
	if req.Height != a.height+1 {
		return nil, fmt.Errorf("block %d after height %d", req.Height, a.height)
	}
	work := a.committed
	cloned := false
	out := &abci.ResponseFinalizeBlock{}
	for _, tx := range req.Txs {
		res, changed := a.applyTo(&work, &cloned, req.Height, tx)
		_ = changed
		ev := abci.Event{Type: "kingres.notary", Attributes: []abci.EventAttribute{
			{Key: "kind", Value: res.Kind, Index: true}, {Key: "origin", Value: res.Origin, Index: true}, {Key: "code", Value: strconv.Itoa(int(res.Code))}}}
		out.TxResults = append(out.TxResults, &abci.ExecTxResult{Code: res.Code, Log: res.Log, Data: []byte(res.Data), Events: []abci.Event{ev}})
	}
	a.pending = work
	h := work.StateHash()
	out.AppHash = h[:]
	return out, nil
}

// applyTo applies a transaction to *work, cloning the committed state on the first change so that the committed state stays as it is.
func (a *App) applyTo(work **registry.Registry, cloned *bool, height int64, tx []byte) (registry.Result, bool) {
	res := (*work).Check(tx)
	if !res.OK() || res.Kind == "noop" {
		return res, false
	}
	if !*cloned {
		*work = (*work).Clone()
		*cloned = true
	}
	return (*work).Apply(height, tx), true
}

// FinalizeBlock above decided with Check and applied with Apply; both run the same code, so the result is the one Check gave.

func (a *App) Commit(_ context.Context, _ *abci.RequestCommit) (*abci.ResponseCommit, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == nil {
		return nil, errors.New("commit without a finalised block")
	}
	changed := a.pending != a.committed
	a.committed = a.pending
	a.pending = nil
	a.height++
	h := a.committed.StateHash()
	a.appHash = h[:]
	a.history[a.height] = a.committed
	if old := a.height - History; old >= 0 {
		delete(a.history, old)
	}
	// the state file is written when the state changed and every 32 blocks otherwise: a block that changed nothing is replayed by CometBFT
	// after a crash at no cost, so an idle chain does not sync a file every second
	if changed || a.height%32 == 0 {
		if err := a.persist(); err != nil {
			return nil, err
		}
	}
	if a.opt.SnapshotInterval > 0 && a.height%a.opt.SnapshotInterval == 0 {
		if err := a.takeSnapshot(); err != nil {
			return nil, err
		}
	}
	return &abci.ResponseCommit{}, nil
}

// persist writes the state file: a temporary file in the same directory, synced, renamed, and the directory synced.
func (a *App) persist() error {
	sf := stateFile{Height: a.height, AppHash: hex.EncodeToString(a.appHash), Registry: a.committed.Marshal()}
	b, err := json.Marshal(sf)
	if err != nil {
		return err
	}
	return writeFileAtomic(a.statePath(), b, 0o600)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(mode); err != nil && !errors.Is(err, os.ErrPermission) {
		_ = err // not every file system has modes (Windows)
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync() // not supported everywhere
		d.Close()
	}
	return nil
}

// --- queries ---

// EntryAnswer is the answer of the query "/entry": the entry as of a height and its audit path to the application hash.
type EntryAnswer struct {
	Height  int64    `json:"height"`
	AppHash string   `json:"app_hash"` // base64
	Leaf    []byte   `json:"leaf"`
	Index   uint64   `json:"index"`
	Size    uint64   `json:"size"`
	Path    [][]byte `json:"path"`
}

// Summary is one log in the answer of "/logs".
type Summary struct {
	Origin       string `json:"origin"`
	Size         uint64 `json:"size"`
	Root         string `json:"root"`
	Epoch        int    `json:"epoch"`
	Height       int64  `json:"height"`
	Closed       bool   `json:"closed"`
	Equivocating bool   `json:"equivocating"`
	Refusals     int    `json:"refusals"`
	// what the closing recorded (set only for a closed log): the successor and the head the statement named
	Successor  string `json:"successor,omitempty"`
	ClosedSize uint64 `json:"closed_size,omitempty"`
	ClosedRoot string `json:"closed_root,omitempty"`
}

// Query answers "/entry" (data: the origin), "/logs" and "/state", for the height of the request (0: the last).
func (a *App) Query(_ context.Context, req *abci.RequestQuery) (*abci.ResponseQuery, error) {
	r, h, err := a.Registry(req.Height)
	if err != nil {
		return &abci.ResponseQuery{Code: 1, Log: err.Error()}, nil
	}
	var v any
	switch req.Path {
	case "/entry":
		p, err := r.Prove(string(req.Data))
		if err != nil {
			return &abci.ResponseQuery{Code: 2, Log: err.Error(), Height: h}, nil
		}
		ans := EntryAnswer{Height: h, AppHash: base64.StdEncoding.EncodeToString(p.Root[:]), Leaf: p.Leaf, Index: p.Index, Size: p.Size}
		for _, x := range p.Path {
			ans.Path = append(ans.Path, x[:])
		}
		v = ans
	case "/logs":
		var out []Summary
		origins := r.Origins()
		sort.Strings(origins)
		for _, o := range origins {
			e, _ := r.Lookup(o)
			sm := Summary{Origin: o, Size: e.State.Size, Root: e.State.Root, Epoch: e.State.Epoch, Height: e.Height, Closed: e.State.Closed != nil,
				Equivocating: e.Equivocation != nil, Refusals: len(e.Refusals)}
			if c := e.State.Closed; c != nil {
				sm.Successor, sm.ClosedSize, sm.ClosedRoot = c.Successor, c.Size, c.Root
			}
			out = append(out, sm)
		}
		v = out
	case "/state":
		hh := r.StateHash()
		v = map[string]any{"height": h, "app_hash": hex.EncodeToString(hh[:])}
	default:
		return &abci.ResponseQuery{Code: 3, Log: "unknown path " + req.Path}, nil
	}
	b, _ := json.Marshal(v)
	return &abci.ResponseQuery{Code: 0, Value: b, Height: h}, nil
}

// --- snapshots ---

func (a *App) snapDir(h int64) string {
	return filepath.Join(a.opt.Dir, "snapshots", strconv.FormatInt(h, 10))
}

type snapMeta struct {
	Height  int64  `json:"height"`
	AppHash string `json:"app_hash"` // hex
	Hash    string `json:"hash"`     // hex sha256 of the state bytes
	Chunks  uint32 `json:"chunks"`
}

// takeSnapshot stores the committed state as chunks. The caller holds the lock.
func (a *App) takeSnapshot() error {
	data := a.committed.Marshal()
	dir := a.snapDir(a.height)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	n := uint32((len(data) + SnapshotChunkSize - 1) / SnapshotChunkSize)
	if n == 0 {
		n = 1
	}
	for i := uint32(0); i < n; i++ {
		lo, hi := int(i)*SnapshotChunkSize, int(i+1)*SnapshotChunkSize
		if hi > len(data) {
			hi = len(data)
		}
		if err := writeFileAtomic(filepath.Join(dir, fmt.Sprintf("chunk-%d", i)), data[lo:hi], 0o600); err != nil {
			return err
		}
	}
	sum := sha256.Sum256(data)
	mb, _ := json.Marshal(snapMeta{Height: a.height, AppHash: hex.EncodeToString(a.appHash), Hash: hex.EncodeToString(sum[:]), Chunks: n})
	if err := writeFileAtomic(filepath.Join(dir, "meta.json"), mb, 0o600); err != nil {
		return err
	}
	return a.pruneSnapshots()
}

func (a *App) listSnapshotMetas() []snapMeta {
	ents, _ := os.ReadDir(filepath.Join(a.opt.Dir, "snapshots"))
	var out []snapMeta
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(a.opt.Dir, "snapshots", e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		var m snapMeta
		if json.Unmarshal(b, &m) == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Height > out[j].Height })
	return out
}

func (a *App) pruneSnapshots() error {
	ms := a.listSnapshotMetas()
	for i := a.opt.KeepSnapshots; i < len(ms); i++ {
		if err := os.RemoveAll(a.snapDir(ms[i].Height)); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) ListSnapshots(_ context.Context, _ *abci.RequestListSnapshots) (*abci.ResponseListSnapshots, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := &abci.ResponseListSnapshots{}
	for _, m := range a.listSnapshotMetas() {
		h, _ := hex.DecodeString(m.Hash)
		ah, _ := hex.DecodeString(m.AppHash)
		out.Snapshots = append(out.Snapshots, &abci.Snapshot{Height: uint64(m.Height), Format: SnapshotFormat, Chunks: m.Chunks, Hash: h, Metadata: ah})
	}
	return out, nil
}

func (a *App) LoadSnapshotChunk(_ context.Context, req *abci.RequestLoadSnapshotChunk) (*abci.ResponseLoadSnapshotChunk, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if req.Format != SnapshotFormat {
		return &abci.ResponseLoadSnapshotChunk{}, nil
	}
	b, err := os.ReadFile(filepath.Join(a.snapDir(int64(req.Height)), fmt.Sprintf("chunk-%d", req.Chunk)))
	if err != nil {
		return &abci.ResponseLoadSnapshotChunk{}, nil
	}
	return &abci.ResponseLoadSnapshotChunk{Chunk: b}, nil
}

// OfferSnapshot accepts a snapshot of the known format. The trusted application hash comes from CometBFT's light client check
// (the weak-subjectivity root of the node's configuration); the state is verified against it when the last chunk arrives.
func (a *App) OfferSnapshot(_ context.Context, req *abci.RequestOfferSnapshot) (*abci.ResponseOfferSnapshot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := req.Snapshot
	if s == nil || s.Format != SnapshotFormat {
		return &abci.ResponseOfferSnapshot{Result: abci.ResponseOfferSnapshot_REJECT_FORMAT}, nil
	}
	if s.Chunks == 0 || s.Chunks > MaxSnapshotChunks || len(s.Hash) != sha256.Size || len(req.AppHash) == 0 {
		return &abci.ResponseOfferSnapshot{Result: abci.ResponseOfferSnapshot_REJECT}, nil
	}
	a.restore = &restoring{snap: s, appH: append([]byte(nil), req.AppHash...), chunks: map[uint32][]byte{}}
	return &abci.ResponseOfferSnapshot{Result: abci.ResponseOfferSnapshot_ACCEPT}, nil
}

func (a *App) ApplySnapshotChunk(_ context.Context, req *abci.RequestApplySnapshotChunk) (*abci.ResponseApplySnapshotChunk, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rs := a.restore
	if rs == nil || req.Index >= rs.snap.Chunks || len(req.Chunk) > SnapshotChunkSize {
		return &abci.ResponseApplySnapshotChunk{Result: abci.ResponseApplySnapshotChunk_ABORT}, nil
	}
	rs.chunks[req.Index] = append([]byte(nil), req.Chunk...)
	if uint32(len(rs.chunks)) < rs.snap.Chunks {
		return &abci.ResponseApplySnapshotChunk{Result: abci.ResponseApplySnapshotChunk_ACCEPT}, nil
	}
	var data []byte
	for i := uint32(0); i < rs.snap.Chunks; i++ {
		data = append(data, rs.chunks[i]...)
	}
	sum := sha256.Sum256(data)
	if !bytes.Equal(sum[:], rs.snap.Hash) {
		a.restore = nil
		return &abci.ResponseApplySnapshotChunk{Result: abci.ResponseApplySnapshotChunk_REJECT_SNAPSHOT, RejectSenders: []string{req.Sender}}, nil
	}
	r, err := registry.Unmarshal(data)
	if err != nil {
		a.restore = nil
		return &abci.ResponseApplySnapshotChunk{Result: abci.ResponseApplySnapshotChunk_REJECT_SNAPSHOT, RejectSenders: []string{req.Sender}}, nil
	}
	h := r.StateHash()
	if !bytes.Equal(h[:], rs.appH) {
		// the state does not lead to the application hash the light client trusts: the sender gave a state of another history
		a.restore = nil
		return &abci.ResponseApplySnapshotChunk{Result: abci.ResponseApplySnapshotChunk_REJECT_SNAPSHOT, RejectSenders: []string{req.Sender}}, nil
	}
	a.committed, a.height, a.appHash = r, int64(rs.snap.Height), h[:]
	a.history = map[int64]*registry.Registry{a.height: r}
	a.restore = nil
	if err := a.persist(); err != nil {
		return nil, err
	}
	return &abci.ResponseApplySnapshotChunk{Result: abci.ResponseApplySnapshotChunk_ACCEPT}, nil
}

// CheckLatest decides a transaction against the last committed state (what CheckTx does), for the local API.
func (a *App) CheckLatest(tx []byte) registry.Result {
	a.mu.Lock()
	r := a.committed
	a.mu.Unlock()
	if r == nil {
		return registry.Result{Code: registry.CodeMalformed, Log: "the chain has no state yet"}
	}
	return r.Check(tx)
}
