// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package node sets up and runs a kingres-notary node: the home directory, the keys (files with mode 0600, never logged), the genesis, a
// CometBFT node around the application, the weak-subjectivity check at start and the local HTTP API.
package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	cfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/privval"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/spf13/viper"

	"github.com/KingresDB/Kingres/kingres/notary/registry"
)

// DefaultConfig is the configuration of a node: a closed network of the validators in the genesis (no peer exchange), the RPC and the API on
// the loopback interface only, no metrics, no transaction index.
func DefaultConfig(home string) *cfg.Config {
	c := cfg.DefaultConfig()
	c.SetRoot(home)
	c.Moniker = "kingres-notary"
	c.RPC.ListenAddress = "tcp://127.0.0.1:26657"
	c.RPC.Unsafe = false
	c.RPC.CORSAllowedOrigins = nil
	// the validators listen on the interface their peers reach; the default is the loopback one so that nothing is open until the operator chooses
	c.P2P.ListenAddress = "tcp://127.0.0.1:26656"
	c.P2P.MaxNumInboundPeers = 10
	c.P2P.MaxNumOutboundPeers = 10
	c.P2P.PexReactor = false
	c.P2P.AddrBookStrict = true
	c.Mempool.MaxTxBytes = registry.MaxTxSize + 4096
	c.TxIndex.Indexer = "null"
	c.Instrumentation.Prometheus = false
	c.StateSync.Enable = false
	c.LogLevel = "info"
	return c
}

// Load reads <home>/config/config.toml over the defaults.
func Load(home string) (*cfg.Config, error) {
	v := viper.New()
	v.SetConfigFile(filepath.Join(home, "config", "config.toml"))
	if err := v.ReadInConfig(); err != nil {
		return nil, fmt.Errorf("the configuration: %w", err)
	}
	c := DefaultConfig(home)
	if err := v.Unmarshal(c); err != nil {
		return nil, fmt.Errorf("the configuration: %w", err)
	}
	c.SetRoot(home)
	if err := c.ValidateBasic(); err != nil {
		return nil, fmt.Errorf("the configuration: %w", err)
	}
	return c, nil
}

// Identity is what a new home generated.
type Identity struct {
	NodeID    string
	Address   string // validator address, hex
	PubKey    cmttypes.GenesisValidator
	Home      string
	P2PListen string
}

// InitHome creates the directories and the keys of a node and its configuration file. Existing keys are kept (never overwritten).
func InitHome(home string, c *cfg.Config) (*Identity, error) {
	for _, d := range []string{"config", "data"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			return nil, err
		}
	}
	if c == nil {
		c = DefaultConfig(home)
	}
	c.SetRoot(home)
	nk, err := p2p.LoadOrGenNodeKey(c.NodeKeyFile())
	if err != nil {
		return nil, err
	}
	pv, err := genPV(c)
	if err != nil {
		return nil, err
	}
	pub, err := pv.GetPubKey()
	if err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(home, "config", "config.toml")
	if _, err := os.Stat(cfgPath); errors.Is(err, os.ErrNotExist) {
		cfg.WriteConfigFile(cfgPath, c)
	}
	return &Identity{NodeID: string(nk.ID()), Address: pub.Address().String(), Home: home, P2PListen: c.P2P.ListenAddress,
		PubKey: cmttypes.GenesisValidator{Address: pub.Address(), PubKey: pub, Power: 10, Name: c.Moniker}}, nil
}

// ErrNoSignState is returned when the validator key exists and its signing state file does not.
var ErrNoSignState = errors.New("the validator key exists but its signing state file (data/priv_validator_state.json) does not: starting would let the validator sign again at a height it may already have signed, which is double signing; if the data directory was lost, restore with `kingres-notary restore -last-height H` (a height above anything the validator could have signed), never by creating an empty state")

// recoverTo turns a panic of the CometBFT key loaders (they panic on a bad file) into an error.
func recoverTo(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("the validator key file is not usable: %v", r)
	}
}

// loadPV loads the validator key and its signing state. It never creates or replaces anything: a key without a state file is refused.
func loadPV(c *cfg.Config) (pv *privval.FilePV, err error) {
	defer recoverTo(&err)
	keyFile, stateFile := c.PrivValidatorKeyFile(), c.PrivValidatorStateFile()
	if _, kerr := os.Stat(keyFile); kerr != nil {
		return nil, fmt.Errorf("the validator key file: %w", kerr)
	}
	if _, serr := os.Stat(stateFile); errors.Is(serr, os.ErrNotExist) {
		return nil, ErrNoSignState
	}
	return privval.LoadFilePV(keyFile, stateFile), nil
}

// genPV is for `init` and the test networks: it creates the key and its state file together when there is no key, and refuses a key without a
// state file like loadPV does.
func genPV(c *cfg.Config) (pv *privval.FilePV, err error) {
	defer recoverTo(&err)
	if _, kerr := os.Stat(c.PrivValidatorKeyFile()); errors.Is(kerr, os.ErrNotExist) {
		if _, serr := os.Stat(c.PrivValidatorStateFile()); serr == nil {
			return nil, errors.New("a signing state file exists without a validator key: refusing to create a key beside it; move the state file away")
		}
		pv := privval.GenFilePV(c.PrivValidatorKeyFile(), c.PrivValidatorStateFile())
		pv.Save()
		return pv, nil
	}
	return loadPV(c)
}

// RestoreSignState writes the signing state of a restored validator: the last height is the one the operator names, with the highest round and
// step, so the validator signs nothing at or below that height. The height must be above anything the validator could have signed (the latest
// height of the chain plus a margin of several blocks). It refuses to replace an existing state file.
func RestoreSignState(c *cfg.Config, lastHeight int64) (err error) {
	defer recoverTo(&err)
	if lastHeight < 1 {
		return errors.New("-last-height must be a height of the chain, at least 1: a validator restored with a zero state can sign again at heights it already signed")
	}
	if _, serr := os.Stat(c.PrivValidatorStateFile()); serr == nil {
		return errors.New("a signing state file exists already: it is not replaced")
	}
	pv := privval.LoadFilePVEmptyState(c.PrivValidatorKeyFile(), c.PrivValidatorStateFile())
	pv.LastSignState.Height = lastHeight
	pv.LastSignState.Round = 1<<31 - 1
	pv.LastSignState.Step = 3
	pv.LastSignState.Save()
	return nil
}

// ReadIdentity reads the public identity of an existing home without creating or changing anything.
func ReadIdentity(home string) (id *Identity, err error) {
	defer recoverTo(&err)
	c, err := Load(home)
	if err != nil {
		return nil, err
	}
	nk, err := p2p.LoadNodeKey(c.NodeKeyFile())
	if err != nil {
		return nil, err
	}
	if _, kerr := os.Stat(c.PrivValidatorKeyFile()); kerr != nil {
		return nil, fmt.Errorf("the validator key file: %w", kerr)
	}
	pv := privval.LoadFilePVEmptyState(c.PrivValidatorKeyFile(), c.PrivValidatorStateFile()) // reads the key; writes nothing
	pub, err := pv.GetPubKey()
	if err != nil {
		return nil, err
	}
	return &Identity{NodeID: string(nk.ID()), Address: pub.Address().String(), Home: home, P2PListen: c.P2P.ListenAddress,
		PubKey: cmttypes.GenesisValidator{Address: pub.Address(), PubKey: pub, Power: 10, Name: c.Moniker}}, nil
}

// WriteGenesis writes <home>/config/genesis.json with the validators and the registry genesis as application state.
func WriteGenesis(path, chainID string, validators []cmttypes.GenesisValidator, reg registry.Genesis) error {
	reg.Rules = registry.RulesVersion
	reg.ChainID = chainID
	app, err := json.Marshal(reg)
	if err != nil {
		return err
	}
	cp := cmttypes.DefaultConsensusParams()
	cp.Block.MaxBytes = 1 << 20
	g := cmttypes.GenesisDoc{ChainID: chainID, GenesisTime: time.Now().UTC().Truncate(time.Second), ConsensusParams: cp, Validators: validators, AppState: app}
	if err := g.ValidateAndComplete(); err != nil {
		return err
	}
	return g.SaveAs(path)
}

// TestnetOptions describe a network of validators on one machine (for tests and for trying the notary out).
type TestnetOptions struct {
	Dir        string
	ChainID    string
	Validators int
	Registry   registry.Genesis
	// BasePort: the first port; node i uses BasePort+3*i (p2p), +1 (rpc), +2 (api). Zero: free ports are chosen.
	BasePort int
	// Fast shortens the consensus timeouts (tests).
	Fast bool
}

// TestnetNode is one node of a generated network.
type TestnetNode struct {
	Home     string
	Config   *cfg.Config
	Identity *Identity
	APIAddr  string
}

// Testnet generates the homes of the validators: keys, one genesis, the persistent peers of every node.
func Testnet(o TestnetOptions) ([]*TestnetNode, error) {
	if o.Validators < 1 || o.Validators > 64 {
		return nil, errors.New("1 to 64 validators")
	}
	if o.ChainID == "" {
		o.ChainID = "kingres-notary-test"
	}
	var nodes []*TestnetNode
	var gvals []cmttypes.GenesisValidator
	for i := 0; i < o.Validators; i++ {
		home := filepath.Join(o.Dir, fmt.Sprintf("node%d", i))
		c := DefaultConfig(home)
		c.Moniker = fmt.Sprintf("validator%d", i)
		p2pPort, rpcPort, apiPort := 0, 0, 0
		if o.BasePort > 0 {
			p2pPort, rpcPort, apiPort = o.BasePort+3*i, o.BasePort+3*i+1, o.BasePort+3*i+2
		} else {
			var err error
			if p2pPort, err = freePort(); err != nil {
				return nil, err
			}
			if rpcPort, err = freePort(); err != nil {
				return nil, err
			}
			if apiPort, err = freePort(); err != nil {
				return nil, err
			}
		}
		c.P2P.ListenAddress = fmt.Sprintf("tcp://127.0.0.1:%d", p2pPort)
		c.P2P.AllowDuplicateIP = true
		c.P2P.AddrBookStrict = false
		c.RPC.ListenAddress = fmt.Sprintf("tcp://127.0.0.1:%d", rpcPort)
		if o.Fast {
			c.Consensus.TimeoutPropose = 600 * time.Millisecond
			c.Consensus.TimeoutProposeDelta = 100 * time.Millisecond
			c.Consensus.TimeoutPrevote = 200 * time.Millisecond
			c.Consensus.TimeoutPrevoteDelta = 100 * time.Millisecond
			c.Consensus.TimeoutPrecommit = 200 * time.Millisecond
			c.Consensus.TimeoutPrecommitDelta = 100 * time.Millisecond
			c.Consensus.TimeoutCommit = 200 * time.Millisecond
		}
		id, err := InitHome(home, c)
		if err != nil {
			return nil, err
		}
		gvals = append(gvals, id.PubKey)
		nodes = append(nodes, &TestnetNode{Home: home, Config: c, Identity: id, APIAddr: fmt.Sprintf("127.0.0.1:%d", apiPort)})
	}
	for i, n := range nodes {
		var peers []string
		for j, m := range nodes {
			if i != j {
				peers = append(peers, fmt.Sprintf("%s@%s", m.Identity.NodeID, strings.TrimPrefix(m.Config.P2P.ListenAddress, "tcp://")))
			}
		}
		n.Config.P2P.PersistentPeers = strings.Join(peers, ",")
		// a closed network: the validators are the only peers, and no stranger is counted in
		var ids []string
		for j, m := range nodes {
			if i != j {
				ids = append(ids, m.Identity.NodeID)
			}
		}
		n.Config.P2P.UnconditionalPeerIDs = strings.Join(ids, ",")
		n.Config.P2P.MaxNumInboundPeers = o.Validators
		n.Config.P2P.MaxNumOutboundPeers = o.Validators
		if err := WriteGenesis(n.Config.GenesisFile(), o.ChainID, gvals, o.Registry); err != nil {
			return nil, err
		}
		// the generated configuration file is rewritten with the peers
		cfg.WriteConfigFile(filepath.Join(n.Home, "config", "config.toml"), n.Config)
	}
	// every node of one network has the same genesis time: take the first file
	first, err := os.ReadFile(nodes[0].Config.GenesisFile())
	if err != nil {
		return nil, err
	}
	for _, n := range nodes[1:] {
		if err := os.WriteFile(n.Config.GenesisFile(), first, 0o600); err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// ErrStateBehindChain is returned when the signing state says nothing was ever signed, the node holds blocks, and its key is a validator of the
// genesis: a genesis validator signs from the first block, so a state of height 0 beside a block store means the state file was replaced or reset.
var ErrStateBehindChain = errors.New("the signing state has height 0 but this node holds blocks and its key is a validator of the genesis: the signing state was lost or reset, and starting would let the validator sign again at heights it has signed; restore it with `kingres-notary restore -last-height H`")

// checkSignState refuses that case. A node with no block store, or a key that is not in the genesis (a validator that joined later and has not
// signed yet), is not concerned.
func checkSignState(c *cfg.Config, pv *privval.FilePV) error {
	if pv.LastSignState.Height != 0 {
		return nil
	}
	ents, err := os.ReadDir(filepath.Join(c.DBDir(), "blockstore.db"))
	if err != nil || len(ents) == 0 {
		return nil
	}
	gd, err := cmttypes.GenesisDocFromFile(c.GenesisFile())
	if err != nil {
		return nil
	}
	addr := pv.Key.Address
	for _, v := range gd.Validators {
		if bytes.Equal(v.Address, addr) {
			return ErrStateBehindChain
		}
	}
	return nil
}
