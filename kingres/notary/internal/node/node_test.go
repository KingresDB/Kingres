// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package node

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
	if err == nil || !strings.Contains(err.Error(), "do not start it") {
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
