// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-notary is a validator of the checkpoint notary of the multi-node ledger: a CometBFT node whose application registers the
// signed checkpoints of ledger logs.
//
//	kingres-notary init       -home DIR [-chain-id ID] [-registry FILE]     keys, configuration and, if there is none, a one-validator genesis
//	kingres-notary testnet    -out DIR -validators N [-chain-id ID] [-registry FILE] [-base-port P]
//	kingres-notary start      -home DIR [-api ADDR] [-snapshot-interval N]
//	kingres-notary show-node-id|show-validator -home DIR
//	kingres-notary status|logs -api URL
//	kingres-notary proof      -api URL -origin O [-min-size N] [-wait D] [-o FILE]
//	kingres-notary submit     -api URL -tx FILE|-
//	kingres-notary backup     -home DIR -out DIR           (keys and configuration; never the validator state file)
//	kingres-notary restore    -from DIR -home DIR
//	kingres-notary version
//
// The notary is a deterministic registry of checkpoints; it executes no SQL. See the README of this module for what it proves and what a
// network run by one party does not prove.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	cmttypes "github.com/cometbft/cometbft/types"

	"github.com/KingresDB/Kingres/kingres/notary/internal/node"
	"github.com/KingresDB/Kingres/kingres/notary/registry"
)

// version is set by the linker (-X main.version=...).
var version = "dev"

// cometbftVersion is the pinned version of the consensus library (see dependencies.md).
const cometbftVersion = "v0.38.26"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errw, "usage: kingres-notary init|testnet|start|show-node-id|show-validator|status|logs|proof|submit|backup|restore|version")
		return 2
	}
	var err error
	switch args[0] {
	case "version":
		fmt.Fprintf(out, "kingres-notary %s (CometBFT %s, registry v%d)\n", version, cometbftVersion, registry.Version)
	case "init":
		err = cmdInit(args[1:], out)
	case "testnet":
		err = cmdTestnet(args[1:], out)
	case "start":
		err = cmdStart(args[1:], out, errw)
	case "show-node-id", "show-validator":
		err = cmdShow(args[0], args[1:], out)
	case "status", "logs":
		err = cmdGet(args[0], args[1:], out)
	case "proof":
		err = cmdProof(args[1:], out)
	case "submit":
		err = cmdSubmit(args[1:], out)
	case "backup":
		err = cmdBackup(args[1:], out)
	case "restore":
		err = cmdRestore(args[1:], out)
	default:
		fmt.Fprintf(errw, "unknown command %q\n", args[0])
		return 2
	}
	if err != nil {
		fmt.Fprintln(errw, "kingres-notary:", err)
		return 1
	}
	return 0
}

func readRegistry(path string) (registry.Genesis, error) {
	var g registry.Genesis
	if path == "" {
		return g, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return g, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return g, fmt.Errorf("%s: %w", path, err)
	}
	return g, nil
}

func cmdInit(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	home := fs.String("home", "", "home directory")
	chain := fs.String("chain-id", "kingres-notary", "chain id")
	reg := fs.String("registry", "", "registry genesis (JSON: members and logs)")
	trustH := fs.Int64("trust-height", 0, "a trusted height of the network (with -trust-hash), for a node that joins: it is checked against the block store while the node runs")
	trustHash := fs.String("trust-hash", "", "the hash of the block at -trust-height, 32 bytes of hex, from a channel you trust")
	syncRPC := fs.String("state-sync-rpc", "", "turn state sync on: two RPC servers of the network, comma separated (needs -trust-height and -trust-hash)")
	p2pListen := fs.String("p2p-listen", "", "the p2p listen address (default: the loopback interface; set the address your peers reach, and close the port to all but the validators)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *home == "" {
		return errors.New("-home is required")
	}
	ic := node.DefaultConfig(*home)
	if (*trustH > 0) != (*trustHash != "") {
		return errors.New("-trust-height and -trust-hash are given together")
	}
	if *trustH > 0 {
		ic.StateSync.TrustHeight, ic.StateSync.TrustHash = *trustH, *trustHash
	}
	if *syncRPC != "" {
		if *trustH == 0 {
			return errors.New("-state-sync-rpc needs -trust-height and -trust-hash: state sync trusts a snapshot only against a trusted block")
		}
		ic.StateSync.Enable = true
		ic.StateSync.RPCServers = strings.Split(*syncRPC, ",")
	}
	if *p2pListen != "" {
		ic.P2P.ListenAddress = *p2pListen
	}
	if err := ic.ValidateBasic(); err != nil {
		return err
	}
	id, err := node.InitHome(*home, ic)
	if err != nil {
		return err
	}
	c, err := node.Load(*home)
	if err != nil {
		return err
	}
	if _, err := os.Stat(c.GenesisFile()); errors.Is(err, os.ErrNotExist) {
		g, err := readRegistry(*reg)
		if err != nil {
			return err
		}
		if err := node.WriteGenesis(c.GenesisFile(), *chain, []cmttypes.GenesisValidator{id.PubKey}, g); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "node id %s\nvalidator address %s\nhome %s\n", id.NodeID, id.Address, *home)
	return nil
}

func cmdTestnet(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("testnet", flag.ContinueOnError)
	dir := fs.String("out", "", "output directory")
	n := fs.Int("validators", 4, "number of validators")
	chain := fs.String("chain-id", "kingres-notary-test", "chain id")
	reg := fs.String("registry", "", "registry genesis (JSON: members and logs)")
	port := fs.Int("base-port", 26656, "first port (node i uses base+3i: p2p, +1 rpc, +2 api)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("-out is required")
	}
	g, err := readRegistry(*reg)
	if err != nil {
		return err
	}
	nodes, err := node.Testnet(node.TestnetOptions{Dir: *dir, ChainID: *chain, Validators: *n, Registry: g, BasePort: *port})
	if err != nil {
		return err
	}
	for _, nd := range nodes {
		fmt.Fprintf(out, "%s  node id %s  api %s\n", nd.Home, nd.Identity.NodeID, nd.APIAddr)
	}
	return nil
}

func cmdStart(args []string, out, errw io.Writer) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	home := fs.String("home", "", "home directory")
	api := fs.String("api", "127.0.0.1:26680", "local API address (loopback only; empty: off)")
	snap := fs.Int64("snapshot-interval", 1000, "blocks between state-sync snapshots (0: none)")
	noTrust := fs.Bool("no-trust-point", false, "start without statesync.trust_height and trust_hash: the genesis document is the only anchor (a validator that starts from the genesis)")
	remote := fs.Bool("allow-remote-api", false, "let the RPC and the API listen beyond the loopback interface (they have no authentication: only behind your own access control)")
	openP2P := fs.Bool("allow-open-p2p", false, "allow peer exchange (an open network); the default is a closed network of the validators")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *home == "" {
		return errors.New("-home is required")
	}
	c, err := node.Load(*home)
	if err != nil {
		return err
	}
	in, err := node.Run(c, node.RunOptions{APIAddr: *api, Log: errw, SnapshotInterval: *snap, AllowRemote: *remote, AllowOpenP2P: *openP2P, NoTrustPoint: *noTrust})
	if err != nil {
		return err
	}
	if in.APIAddr != nil {
		fmt.Fprintf(out, "api http://%s\n", in.APIAddr)
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	select {
	case <-ch:
	case <-in.Failed():
		in.Stop()
		return in.Err()
	}
	in.Stop()
	return nil
}

func cmdShow(what string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet(what, flag.ContinueOnError)
	home := fs.String("home", "", "home directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	id, err := node.ReadIdentity(*home) // reads only: it never creates keys
	if err != nil {
		return err
	}
	if what == "show-node-id" {
		fmt.Fprintln(out, id.NodeID)
		return nil
	}
	// only public data: the address, the public key and the voting power
	b, _ := json.Marshal(map[string]any{"address": id.Address, "pub_key": base64.StdEncoding.EncodeToString(id.PubKey.PubKey.Bytes()), "type": "ed25519", "power": id.PubKey.Power})
	fmt.Fprintln(out, string(b))
	return nil
}

func apiClient() *http.Client { return &http.Client{Timeout: 2 * time.Minute} }

func get(api, path string, q url.Values, out io.Writer) error {
	u := api + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	resp, err := apiClient().Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", resp.Status, bytes.TrimSpace(b))
	}
	_, err = out.Write(b)
	return err
}

func cmdGet(what string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet(what, flag.ContinueOnError)
	api := fs.String("api", "http://127.0.0.1:26680", "API URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return get(*api, "/v1/"+what, nil, out)
}

func cmdProof(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("proof", flag.ContinueOnError)
	api := fs.String("api", "http://127.0.0.1:26680", "API URL")
	origin := fs.String("origin", "", "log origin")
	minSize := fs.Uint64("min-size", 0, "wait until at least this size is registered")
	wait := fs.Duration("wait", 30*time.Second, "how long to wait")
	file := fs.String("o", "", "write the proof to this file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *origin == "" {
		return errors.New("-origin is required")
	}
	q := url.Values{"origin": {*origin}, "min_size": {strconv.FormatUint(*minSize, 10)}, "wait": {wait.String()}}
	var buf bytes.Buffer
	if err := get(*api, "/v1/proof", q, &buf); err != nil {
		return err
	}
	if *file == "" {
		_, err := out.Write(buf.Bytes())
		return err
	}
	return os.WriteFile(*file, buf.Bytes(), 0o644)
}

func cmdSubmit(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	api := fs.String("api", "http://127.0.0.1:26680", "API URL")
	txf := fs.String("tx", "", "transaction file, or - for standard input")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var b []byte
	var err error
	switch *txf {
	case "":
		return errors.New("-tx is required")
	case "-":
		b, err = io.ReadAll(io.LimitReader(os.Stdin, registry.MaxTxSize+1))
	default:
		b, err = os.ReadFile(*txf)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, *api+"/v1/tx", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := apiClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	fmt.Fprintln(out, string(bytes.TrimSpace(rb)))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the transaction was not accepted (%s)", resp.Status)
	}
	var m struct {
		Code uint32 `json:"code"`
	}
	if json.Unmarshal(rb, &m) == nil && m.Code != 0 {
		return fmt.Errorf("the transaction was refused with code %d", m.Code)
	}
	return nil
}

// The files a backup holds: the keys and the configuration. The validator state file (data/priv_validator_state.json) is NEVER part of it:
// restoring an old one lets the validator sign again at a height it already signed, which is double signing.
// backupInfoFile records, beside the keys, the height the validator had signed when the backup was made.
const backupInfoFile = "backup-info.json"

type backupInfo struct {
	LastSignedHeight int64 `json:"last_signed_height"`
}

var backupFiles = []string{"config/config.toml", "config/genesis.json", "config/node_key.json", "config/priv_validator_key.json"}

func cmdBackup(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	home := fs.String("home", "", "home directory")
	dst := fs.String("out", "", "backup directory (created, mode 0700)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *home == "" || *dst == "" {
		return errors.New("-home and -out are required")
	}
	if ents, err := os.ReadDir(*dst); err == nil && len(ents) > 0 {
		return errors.New("the backup directory is not empty: a backup goes into a new directory, so that no older file is mixed in")
	}
	if err := os.MkdirAll(filepath.Join(*dst, "config"), 0o700); err != nil {
		return err
	}
	// MkdirAll leaves an existing directory as it is: one that was made with a wider mode would hold the validator key for others to read
	for _, d := range []string{*dst, filepath.Join(*dst, "config")} {
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	for _, f := range backupFiles {
		b, err := os.ReadFile(filepath.Join(*home, f))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*dst, f), b, 0o600); err != nil {
			return err
		}
	}
	// the height the validator had signed at the time of the backup is recorded (read from its state file, which is not copied): restore refuses a
	// signing state that does not start above it
	info := backupInfo{}
	if b, err := os.ReadFile(filepath.Join(*home, "data", "priv_validator_state.json")); err == nil {
		var st struct {
			Height json.Number `json:"height"`
		}
		if json.Unmarshal(b, &st) == nil {
			info.LastSignedHeight, _ = strconv.ParseInt(st.Height.String(), 10, 64)
		}
	}
	ib, _ := json.Marshal(info)
	if err := os.WriteFile(filepath.Join(*dst, "config", backupInfoFile), ib, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(out, "backed up %d files to %s\nThe validator state file is not part of a backup and must never be restored from one.\nThe backup holds the validator key: keep it as you keep the key.\n", len(backupFiles), *dst)
	return nil
}

func cmdRestore(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	from := fs.String("from", "", "backup directory")
	home := fs.String("home", "", "new home directory (must be empty or absent)")
	lastHeight := fs.Int64("last-height", 0, "REQUIRED: a height above anything this validator could have signed (the latest height of the chain plus a margin of several blocks); it signs nothing at or below it")
	peers := fs.String("peer-rpc", "", "RPC addresses (http://HOST:PORT, comma separated) of validators that are running: the restore asks them for the latest height and refuses a -last-height that is not above it")
	noPeers := fs.Bool("no-peer-check", false, "restore without asking a running validator for the latest height (the network is down or this is the only validator): the height is then on your own judgement")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *from == "" || *home == "" {
		return errors.New("-from and -home are required")
	}
	if *lastHeight < 1 {
		return errors.New("-last-height is required: a restored validator needs the signing state to start above the heights it may already have signed (never zero)")
	}
	if ents, err := os.ReadDir(*home); err == nil && len(ents) > 0 {
		return errors.New("the home directory is not empty: restore into a new one, so that no state file of an older run is mixed in")
	}
	if b, err := os.ReadFile(filepath.Join(*from, "config", backupInfoFile)); err == nil {
		var info backupInfo
		if json.Unmarshal(b, &info) == nil && *lastHeight <= info.LastSignedHeight {
			return fmt.Errorf("-last-height %d is not above %d, the height this validator had signed when the backup was made: give the latest height of the chain plus a margin of several blocks", *lastHeight, info.LastSignedHeight)
		}
	} else {
		fmt.Fprintln(out, "warning: the backup has no record of the height the validator had signed (a backup of an older version): -last-height must be above the latest height of the chain")
	}
	// A -last-height below what the chain has reached lets the restored validator sign again at a height that it signed before the loss (a chain that
	// stalled there is the case): the peers are asked, and the restore is refused unless the height is above what they report.
	switch {
	case *noPeers:
		fmt.Fprintln(out, "warning: -no-peer-check: no running validator was asked for the latest height; -last-height must be above every height this validator may have signed")
	case *peers == "":
		return errors.New("-peer-rpc is required: give the RPC address of at least one running validator so that -last-height can be checked against the latest height of the chain, or -no-peer-check when none is running")
	default:
		top, err := latestPeerHeight(strings.Split(*peers, ","))
		if err != nil {
			return err
		}
		if *lastHeight <= top {
			return fmt.Errorf("-last-height %d is not above %d, the latest height a running validator reports: a restored validator must start above the chain, or it can sign again at a height it signed before the loss; give %d plus a margin of several blocks", *lastHeight, top, top)
		}
	}
	for _, f := range backupFiles {
		b, err := os.ReadFile(filepath.Join(*from, f))
		if err != nil {
			return err
		}
		p := filepath.Join(*home, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(*home, "data"), 0o700); err != nil {
		return err
	}
	c, err := node.Load(*home)
	if err != nil {
		return err
	}
	if err := node.RestoreSignState(c, *lastHeight); err != nil {
		return err
	}
	fmt.Fprintf(out, "restored the keys and the configuration, and wrote a signing state at height %d: the validator signs nothing at or below it. It starts with an empty chain and syncs from its peers (set the trusted height and hash of the configuration first). Keep the height above the latest height of the chain at the moment of the restore.\n", *lastHeight)
	return nil
}

// latestPeerHeight asks each RPC address for /status and returns the highest latest_block_height; at least one must answer.
func latestPeerHeight(addrs []string) (int64, error) {
	var top int64
	answered := 0
	cl := &http.Client{Timeout: 5 * time.Second}
	var last error
	for _, a := range addrs {
		a = strings.TrimRight(strings.TrimSpace(a), "/")
		if a == "" {
			continue
		}
		u, err := url.Parse(a)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return 0, fmt.Errorf("-peer-rpc %q is not an http(s) address", a)
		}
		resp, err := cl.Get(a + "/status")
		if err != nil {
			last = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			last = fmt.Errorf("%s answered %d", a, resp.StatusCode)
			continue
		}
		var st struct {
			Result struct {
				SyncInfo struct {
					Height string `json:"latest_block_height"`
				} `json:"sync_info"`
			} `json:"result"`
		}
		if json.Unmarshal(body, &st) != nil {
			last = fmt.Errorf("%s did not answer with a status", a)
			continue
		}
		h, err := strconv.ParseInt(st.Result.SyncInfo.Height, 10, 64)
		if err != nil || h < 1 {
			last = fmt.Errorf("%s reports no height", a)
			continue
		}
		answered++
		if h > top {
			top = h
		}
	}
	if answered == 0 {
		return 0, fmt.Errorf("no running validator answered at -peer-rpc (%v): start one, or give -no-peer-check if none is running", last)
	}
	return top, nil
}
