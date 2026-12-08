// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package node

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	dbm "github.com/cometbft/cometbft-db"
	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/store"
	cmttypes "github.com/cometbft/cometbft/types"

	"github.com/KingresDB/Kingres/kingres/notary/registry"
)

func TestKeysAreFilesOfModeOwnerOnlyAndNeverInTheLog(t *testing.T) {
	home := t.TempDir()
	id, err := InitHome(home, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{c.PrivValidatorKeyFile(), c.NodeKeyFile()} {
		if err := CheckKeyFile(f); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if runtime.GOOS != "windows" {
			fi, _ := os.Stat(f)
			if fi.Mode().Perm() != 0o600 {
				t.Fatalf("%s has mode %o", f, fi.Mode().Perm())
			}
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(c.PrivValidatorKeyFile(), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := CheckKeyFile(c.PrivValidatorKeyFile()); err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("a group-readable key file was accepted: %v", err)
		}
	}
	// the identity that the tool prints holds public data only
	key, _ := os.ReadFile(c.PrivValidatorKeyFile())
	priv := extractPrivKey(t, key)
	for _, s := range []string{id.NodeID, id.Address, id.P2PListen} {
		if strings.Contains(s, priv) {
			t.Fatal("the private key is in the identity")
		}
	}
	// a second InitHome keeps the keys
	id2, err := InitHome(home, nil)
	if err != nil || id2.Address != id.Address || id2.NodeID != id.NodeID {
		t.Fatalf("keys were replaced: %v", err)
	}
}

func extractPrivKey(t *testing.T, key []byte) string {
	// the key file is JSON with priv_key.value (base64)
	s := string(key)
	i := strings.Index(s, `"priv_key"`)
	if i < 0 {
		t.Fatal("no priv_key in the key file")
	}
	j := strings.Index(s[i:], `"value": "`)
	if j < 0 {
		t.Fatal("no value")
	}
	rest := s[i+j+len(`"value": "`):]
	return rest[:strings.Index(rest, `"`)]
}

func TestCheckTrust(t *testing.T) {
	db := dbm.NewMemDB()
	bs := store.NewBlockStore(db)
	c := DefaultConfig(t.TempDir())
	// no trust root: nothing to check
	if err := CheckTrust(c, bs); err != nil {
		t.Fatal(err)
	}
	good := strings.Repeat("ab", 32)
	for _, tc := range []struct {
		h  int64
		hs string
		ok bool
	}{{5, "", false}, {0, good, false}, {5, "zz", false}, {5, "abcd", false}, {5, good, true}} {
		c.StateSync.TrustHeight, c.StateSync.TrustHash = tc.h, tc.hs
		err := CheckTrust(c, bs)
		if (err == nil) != tc.ok {
			t.Fatalf("height %d hash %q: %v", tc.h, tc.hs, err)
		}
	}
}

func TestCheckTrustRefusesAnotherBlockAtTheTrustedHeight(t *testing.T) {
	bs := newStoreWithBlocks(t, 3)
	c := DefaultConfig(t.TempDir())
	meta := bs.LoadBlockMeta(2)
	c.StateSync.TrustHeight, c.StateSync.TrustHash = 2, hex.EncodeToString(meta.BlockID.Hash)
	if err := CheckTrust(c, bs); err != nil {
		t.Fatalf("the trusted block: %v", err)
	}
	wrong := bytes.Clone(meta.BlockID.Hash)
	wrong[0] ^= 1
	c.StateSync.TrustHash = hex.EncodeToString(wrong)
	err := CheckTrust(c, bs)
	if err == nil || !strings.Contains(err.Error(), "do not run it") {
		t.Fatalf("another block at the trusted height was accepted: %v", err)
	}
	// a trusted height above the store: the later sync checks it
	c.StateSync.TrustHeight = 10
	if err := CheckTrust(c, bs); err != nil {
		t.Fatal(err)
	}
}

func newStoreWithBlocks(t *testing.T, n int64) *store.BlockStore {
	t.Helper()
	bs := store.NewBlockStore(dbm.NewMemDB())
	var last cmttypes.BlockID
	lastCommit := &cmttypes.Commit{}
	for h := int64(1); h <= n; h++ {
		b := cmttypes.MakeBlock(h, nil, lastCommit, nil)
		b.Header.ChainID = "t"
		b.Header.ValidatorsHash = bytes.Repeat([]byte{1}, 32)
		b.Header.ProposerAddress = bytes.Repeat([]byte{2}, 20)
		ps, err := b.MakePartSet(cmttypes.BlockPartSizeBytes)
		if err != nil {
			t.Fatal(err)
		}
		id := cmttypes.BlockID{Hash: b.Hash(), PartSetHeader: ps.Header()}
		commit := &cmttypes.Commit{Height: h, BlockID: id}
		bs.SaveBlock(b, ps, commit)
		last, lastCommit = id, commit
	}
	_ = last
	return bs
}

func TestConfigRoundTripAndHardenedDefaults(t *testing.T) {
	home := t.TempDir()
	c := DefaultConfig(home)
	if !strings.HasPrefix(c.RPC.ListenAddress, "tcp://127.0.0.1:") {
		t.Fatalf("the RPC listens on %s: it must stay on the loopback interface", c.RPC.ListenAddress)
	}
	if c.RPC.Unsafe || c.Instrumentation.Prometheus || c.P2P.PexReactor || c.StateSync.Enable {
		t.Fatal("unsafe RPC, metrics, peer exchange and state sync are off by default")
	}
	if c.Mempool.MaxTxBytes < registry.MaxTxSize {
		t.Fatal("the mempool must take the largest transaction the registry accepts")
	}
	if _, err := InitHome(home, c); err != nil {
		t.Fatal(err)
	}
	l, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if l.RPC.ListenAddress != c.RPC.ListenAddress || l.Mempool.MaxTxBytes != c.Mempool.MaxTxBytes || l.Moniker != c.Moniker || l.TxIndex.Indexer != "null" {
		t.Fatalf("the configuration file did not round trip: %+v", l.RPC)
	}
	if _, err := Load(filepath.Join(home, "nothing")); err == nil {
		t.Fatal("a missing configuration")
	}
}

func TestTestnetGeneratesOneGenesisAndPeers(t *testing.T) {
	nodes, err := Testnet(TestnetOptions{Dir: t.TempDir(), Validators: 4, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	var ref []byte
	seen := map[string]bool{}
	for i, n := range nodes {
		g, err := os.ReadFile(n.Config.GenesisFile())
		if err != nil {
			t.Fatal(err)
		}
		if ref == nil {
			ref = g
		} else if !bytes.Equal(ref, g) {
			t.Fatalf("node %d has another genesis", i)
		}
		if seen[n.Identity.NodeID] {
			t.Fatal("two nodes with one id")
		}
		seen[n.Identity.NodeID] = true
		if got := strings.Count(n.Config.P2P.PersistentPeers, "@"); got != 3 {
			t.Fatalf("node %d has %d peers", i, got)
		}
		l, err := Load(n.Home)
		if err != nil || l.P2P.PersistentPeers != n.Config.P2P.PersistentPeers {
			t.Fatalf("node %d: config on disk: %v", i, err)
		}
		if err := CheckKeyFile(l.PrivValidatorKeyFile()); err != nil {
			t.Fatal(err)
		}
	}
	gd, err := cmttypes.GenesisDocFromJSON(ref)
	if err != nil || len(gd.Validators) != 4 {
		t.Fatalf("genesis: %v", err)
	}
	if _, err := Testnet(TestnetOptions{Dir: t.TempDir(), Validators: 0}); err == nil {
		t.Fatal("no validators")
	}
	_ = cfg.DefaultConfig
}

func TestAKeyWithoutASigningStateIsRefusedAtStartAndNeverReplaced(t *testing.T) {
	home := t.TempDir()
	if _, err := InitHome(home, nil); err != nil {
		t.Fatal(err)
	}
	c, err := Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loadPV(c); err != nil {
		t.Fatalf("a key with its state: %v", err)
	}
	// the data directory is lost
	if err := os.Remove(c.PrivValidatorStateFile()); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPV(c); !errors.Is(err, ErrNoSignState) {
		t.Fatalf("a key without a state file was loaded: %v", err)
	}
	if _, err := Run(c, RunOptions{Log: io.Discard}); !errors.Is(err, ErrNoSignState) {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(c.PrivValidatorStateFile()); err == nil {
		t.Fatal("a refused start created a signing state")
	}
	// init and ReadIdentity do not repair it either
	if _, err := InitHome(home, nil); !errors.Is(err, ErrNoSignState) {
		t.Fatalf("InitHome: %v", err)
	}
	if _, err := ReadIdentity(home); err != nil {
		t.Fatalf("reading the public identity needs no state: %v", err)
	}
	if _, err := os.Stat(c.PrivValidatorStateFile()); err == nil {
		t.Fatal("reading the identity created a signing state")
	}
}

func TestRestoredSigningStateBlocksSigningAtOrBelowTheHeight(t *testing.T) {
	home := t.TempDir()
	if _, err := InitHome(home, nil); err != nil {
		t.Fatal(err)
	}
	c, _ := Load(home)
	if err := os.Remove(c.PrivValidatorStateFile()); err != nil {
		t.Fatal(err)
	}
	for _, h := range []int64{0, -3} {
		if err := RestoreSignState(c, h); err == nil {
			t.Fatalf("height %d accepted", h)
		}
	}
	if err := RestoreSignState(c, 500); err != nil {
		t.Fatal(err)
	}
	if err := RestoreSignState(c, 600); err == nil {
		t.Fatal("an existing state file was replaced")
	}
	pv, err := loadPV(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, hrs := range [][3]int64{{1, 0, 1}, {499, 7, 3}, {500, 0, 1}, {500, 99999, 3}, {500, 1 << 30, 3}} {
		if same, err := pv.LastSignState.CheckHRS(hrs[0], int32(hrs[1]), int8(hrs[2])); err == nil {
			t.Fatalf("the validator may sign at height %d round %d step %d (same=%v)", hrs[0], hrs[1], hrs[2], same)
		}
	}
	if _, err := pv.LastSignState.CheckHRS(501, 0, 1); err != nil {
		t.Fatalf("the validator cannot sign above the height: %v", err)
	}
}

func TestExposureIsEnforced(t *testing.T) {
	home := t.TempDir()
	c := DefaultConfig(home)
	if err := CheckExposure(c, "127.0.0.1:26680", RunOptions{}); err != nil {
		t.Fatalf("the defaults: %v", err)
	}
	for _, a := range []string{"127.0.0.1:1", "localhost:1", "[::1]:1", "tcp://127.0.0.1:1"} {
		if !isLoopback(a) {
			t.Fatalf("%s is loopback", a)
		}
	}
	for _, a := range []string{":26657", "0.0.0.0:1", "tcp://0.0.0.0:26657", "10.0.0.1:1", "example.com:1", "garbage"} {
		if isLoopback(a) {
			t.Fatalf("%s is not loopback", a)
		}
	}
	bad := map[string]func(*cfg.Config){
		"rpc 0.0.0.0":    func(c *cfg.Config) { c.RPC.ListenAddress = "tcp://0.0.0.0:26657" },
		"rpc empty host": func(c *cfg.Config) { c.RPC.ListenAddress = "tcp://:26657" },
		"grpc":           func(c *cfg.Config) { c.RPC.GRPCListenAddress = "tcp://0.0.0.0:36658" },
		"pprof":          func(c *cfg.Config) { c.RPC.PprofListenAddress = "0.0.0.0:6060" },
	}
	for name, f := range bad {
		c := DefaultConfig(home)
		f(c)
		if err := CheckExposure(c, "127.0.0.1:1", RunOptions{}); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Fatalf("%s: %v", name, err)
		}
		if err := CheckExposure(c, "127.0.0.1:1", RunOptions{AllowRemote: true}); err != nil {
			t.Fatalf("%s with -allow-remote-api: %v", name, err)
		}
	}
	if err := CheckExposure(DefaultConfig(home), "0.0.0.0:26680", RunOptions{}); err == nil {
		t.Fatal("an API on every interface")
	}
	// the unsafe RPC is refused whatever the flag
	u := DefaultConfig(home)
	u.RPC.Unsafe = true
	if err := CheckExposure(u, "127.0.0.1:1", RunOptions{AllowRemote: true, AllowOpenP2P: true}); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("unsafe: %v", err)
	}
	// peer exchange is off unless asked for
	p := DefaultConfig(home)
	p.P2P.PexReactor = true
	if err := CheckExposure(p, "127.0.0.1:1", RunOptions{}); err == nil {
		t.Fatal("peer exchange accepted")
	}
	if err := CheckExposure(p, "127.0.0.1:1", RunOptions{AllowOpenP2P: true}); err != nil {
		t.Fatal(err)
	}
	// a configuration file that says so is refused at Run, before anything starts
	if _, err := InitHome(home, nil); err != nil {
		t.Fatal(err)
	}
	cc, _ := Load(home)
	cc.RPC.ListenAddress = "tcp://0.0.0.0:26657"
	if _, err := Run(cc, RunOptions{Log: io.Discard}); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("Run: %v", err)
	}
}

func TestTestnetIsAClosedNetwork(t *testing.T) {
	nodes, err := Testnet(TestnetOptions{Dir: t.TempDir(), Validators: 4, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, n := range nodes {
		l, err := Load(n.Home)
		if err != nil {
			t.Fatal(err)
		}
		if l.P2P.PexReactor || l.P2P.MaxNumInboundPeers != 4 || l.P2P.MaxNumOutboundPeers != 4 {
			t.Fatalf("node %d: pex %v in %d out %d", i, l.P2P.PexReactor, l.P2P.MaxNumInboundPeers, l.P2P.MaxNumOutboundPeers)
		}
		if got := strings.Count(l.P2P.UnconditionalPeerIDs, ",") + 1; got != 3 || strings.Contains(l.P2P.UnconditionalPeerIDs, n.Identity.NodeID) {
			t.Fatalf("node %d unconditional peers %q", i, l.P2P.UnconditionalPeerIDs)
		}
		if !strings.HasPrefix(l.P2P.ListenAddress, "tcp://127.0.0.1:") {
			t.Fatalf("p2p %s", l.P2P.ListenAddress)
		}
	}
	if d := DefaultConfig(t.TempDir()); !strings.HasPrefix(d.P2P.ListenAddress, "tcp://127.0.0.1:") || d.P2P.MaxNumInboundPeers > 10 {
		t.Fatalf("the defaults open the p2p port: %s %d", d.P2P.ListenAddress, d.P2P.MaxNumInboundPeers)
	}
}

func TestConcurrentRequestsAreBounded(t *testing.T) {
	in := &Instance{txSem: make(chan struct{}, 2)}
	rec := httptest.NewRecorder()
	if !in.acquire(in.txSem, rec) || !in.acquire(in.txSem, rec) {
		t.Fatal("the places were refused")
	}
	rec = httptest.NewRecorder()
	if in.acquire(in.txSem, rec) || rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a third request: %d", rec.Code)
	}
	<-in.txSem
	if !in.acquire(in.txSem, httptest.NewRecorder()) {
		t.Fatal("a free place was refused")
	}
}

// fakeStore grows by one block each time it is asked its height.
type fakeStore struct {
	mu     sync.Mutex
	height int64
	hashes map[int64][]byte
}

func (f *fakeStore) Height() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.height++
	return f.height
}
func (f *fakeStore) Base() int64 { return 1 }
func (f *fakeStore) LoadBlockMeta(h int64) *cmttypes.BlockMeta {
	return &cmttypes.BlockMeta{BlockID: cmttypes.BlockID{Hash: f.hashes[h]}}
}

func TestTheTrustPointIsCheckedWhenTheStoreReachesItNotOnlyAtStart(t *testing.T) {
	good := bytes.Repeat([]byte{7}, 32)
	c := DefaultConfig(t.TempDir())
	c.StateSync.TrustHeight, c.StateSync.TrustHash = 5, hex.EncodeToString(good)
	// the node starts below the trusted height; at height 5 it holds another block
	st := &fakeStore{hashes: map[int64][]byte{5: bytes.Repeat([]byte{8}, 32)}}
	if err := CheckTrust(c, st); err != nil {
		t.Fatalf("below the trusted height there is nothing to compare yet: %v", err)
	}
	st = &fakeStore{hashes: map[int64][]byte{5: bytes.Repeat([]byte{8}, 32)}}
	err := awaitTrust(context.Background(), c, st, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "do not run it") {
		t.Fatalf("a history that differs at the trusted height passed while running: %v", err)
	}
	// the right block passes; a cancelled context ends the wait without an error
	st = &fakeStore{hashes: map[int64][]byte{5: good}}
	if err := awaitTrust(context.Background(), c, st, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	slow := &fakeStore{height: -1 << 40, hashes: nil}
	if err := awaitTrust(ctx, c, slow, time.Millisecond); err != nil {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestATrustPointIsRequiredUnlessTheGenesisIsTheAnchor(t *testing.T) {
	c := DefaultConfig(t.TempDir())
	if err := RequireTrust(c, RunOptions{}); err == nil || !strings.Contains(err.Error(), "no trust point") {
		t.Fatalf("no trust point: %v", err)
	}
	if err := RequireTrust(c, RunOptions{NoTrustPoint: true}); err != nil {
		t.Fatal(err)
	}
	c.StateSync.TrustHeight, c.StateSync.TrustHash = 9, strings.Repeat("ab", 32)
	if err := RequireTrust(c, RunOptions{}); err != nil {
		t.Fatalf("with a trust point: %v", err)
	}
	// state sync cannot run on the genesis alone
	s := DefaultConfig(t.TempDir())
	s.StateSync.Enable = true
	if err := RequireTrust(s, RunOptions{NoTrustPoint: true}); err == nil || !strings.Contains(err.Error(), "state sync") {
		t.Fatalf("state sync without a trust point: %v", err)
	}
	h := DefaultConfig(t.TempDir())
	h.StateSync.TrustHeight = 3
	if err := RequireTrust(h, RunOptions{NoTrustPoint: true}); err == nil {
		t.Fatal("half a trust point")
	}
}

func TestAZeroSigningStateBesideBlocksOfAGenesisValidatorIsRefused(t *testing.T) {
	nodes, err := Testnet(TestnetOptions{Dir: t.TempDir(), Validators: 1, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Load(nodes[0].Home)
	if err != nil {
		t.Fatal(err)
	}
	pv, err := loadPV(c)
	if err != nil {
		t.Fatal(err)
	}
	// a fresh node with no blocks: fine
	if err := checkSignState(c, pv); err != nil {
		t.Fatalf("a new node: %v", err)
	}
	// it holds blocks, and the state says it never signed: the state file was reset ("{}" reads as height 0)
	bdir := filepath.Join(c.DBDir(), "blockstore.db")
	if err := os.MkdirAll(bdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bdir, "000001.log"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.PrivValidatorStateFile(), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	pv, err = loadPV(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkSignState(c, pv); !errors.Is(err, ErrStateBehindChain) {
		t.Fatalf("a reset state beside blocks: %v", err)
	}
	if _, err := Run(c, RunOptions{Log: io.Discard, NoTrustPoint: true}); !errors.Is(err, ErrStateBehindChain) {
		t.Fatalf("Run: %v", err)
	}
	// a restored state (height above zero) is accepted
	if err := os.Remove(c.PrivValidatorStateFile()); err != nil {
		t.Fatal(err)
	}
	if err := RestoreSignState(c, 40); err != nil {
		t.Fatal(err)
	}
	pv, _ = loadPV(c)
	if err := checkSignState(c, pv); err != nil {
		t.Fatalf("a restored state: %v", err)
	}
	// a key that is not a validator of the genesis (it joined later) may have height 0 beside blocks
	other := DefaultConfig(t.TempDir())
	if _, err := InitHome(other.RootDir, other); err != nil {
		t.Fatal(err)
	}
	oc, _ := Load(other.RootDir)
	if err := os.MkdirAll(filepath.Join(oc.DBDir(), "blockstore.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oc.DBDir(), "blockstore.db", "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteGenesis(oc.GenesisFile(), "other", nil2validators(t, nodes[0]), registry.Genesis{}); err != nil {
		t.Fatal(err)
	}
	opv, _ := loadPV(oc)
	if err := checkSignState(oc, opv); err != nil {
		t.Fatalf("not a genesis validator: %v", err)
	}
}

func nil2validators(t *testing.T, n *TestnetNode) []cmttypes.GenesisValidator {
	return []cmttypes.GenesisValidator{n.Identity.PubKey}
}
