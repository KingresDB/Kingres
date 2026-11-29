// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package node

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	cfg "github.com/cometbft/cometbft/config"
	cmtlog "github.com/cometbft/cometbft/libs/log"
	cmtnode "github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/p2p"
	"github.com/cometbft/cometbft/proxy"
	rpclocal "github.com/cometbft/cometbft/rpc/client/local"
	cmttypes "github.com/cometbft/cometbft/types"

	"github.com/KingresDB/Kingres/kingres/notary/internal/app"
)

// RunOptions of a node.
type RunOptions struct {
	// APIAddr is the address of the local HTTP API ("" turns it off). It has no authentication and must stay on the loopback interface.
	APIAddr string
	// Log receives the log of the node (nil: standard error).
	Log io.Writer
	// SnapshotInterval is the number of blocks between state-sync snapshots (0: none).
	SnapshotInterval int64
	// NoTrustPoint allows a start without statesync.trust_height and trust_hash: the genesis document is then the only anchor.
	NoTrustPoint bool
	// AllowRemote lets the RPC and the API listen on another interface than the loopback one (the operator's access control).
	AllowRemote bool
	// AllowOpenP2P allows peer exchange.
	AllowOpenP2P bool
	// WrapApp lets a test replace the application with a faulty one.
	WrapApp func(*app.App) proxy.ClientCreator
}

// Instance is a running node.
type Instance struct {
	Config    *cfg.Config
	Node      *cmtnode.Node
	App       *app.App
	Client    *rpclocal.Local
	api       *http.Server
	txSem     chan struct{}
	proofSem  chan struct{}
	failed    chan struct{} // closed when the node stopped itself (its history is not the trusted one)
	failErr   error
	stopTrust context.CancelFunc
	APIAddr   net.Addr
}

// CheckKeyFile refuses a key file that other users can read (not checked on Windows, whose file modes mean nothing).
func CheckKeyFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s has mode %o: a key file must be readable by its owner only (chmod 600)", filepath.Base(path), fi.Mode().Perm())
	}
	return nil
}

// CheckTrust is the weak-subjectivity check of the start: with a trusted height and hash in the configuration (statesync.trust_height and
// trust_hash), a block store that has that height must hold the trusted block. A node whose history differs from the one the operator trusts
// does not start.
// blockSource is the part of the block store the trust check reads.
type blockSource interface {
	Height() int64
	Base() int64
	LoadBlockMeta(height int64) *cmttypes.BlockMeta
}

// trustPoint reads the trusted height and hash of the configuration: ok is false when there is none; an error when it is half set or malformed.
func trustPoint(c *cfg.Config) (height int64, hash []byte, ok bool, err error) {
	th, hs := c.StateSync.TrustHeight, strings.TrimSpace(c.StateSync.TrustHash)
	if th <= 0 && hs == "" {
		return 0, nil, false, nil
	}
	if th <= 0 || hs == "" {
		return 0, nil, false, errors.New("trust_height and trust_hash must be set together")
	}
	want, err := hex.DecodeString(hs)
	if err != nil || len(want) != 32 {
		return 0, nil, false, errors.New("trust_hash is not 32 bytes of hex")
	}
	return th, want, true, nil
}

// checkTrust compares the block store with the trust point. done says that the store reached the trusted height (or has no use for the check), so
// the check need not be repeated.
func checkTrust(c *cfg.Config, bs blockSource) (done bool, err error) {
	th, want, ok, err := trustPoint(c)
	if err != nil || !ok {
		return true, err
	}
	if bs.Height() < th {
		return false, nil // not reached yet: checked again when the store gets there (awaitTrust)
	}
	if bs.Base() > th {
		return true, nil // pruned below the trusted height: the block is not in this store any more
	}
	meta := bs.LoadBlockMeta(th)
	if meta == nil || !bytes.Equal(meta.BlockID.Hash, want) {
		return true, fmt.Errorf("the block store holds another block at the trusted height %d than the trusted hash %s: this node's history is not the one you trust; do not run it", th, c.StateSync.TrustHash)
	}
	return true, nil
}

// CheckTrust is the weak-subjectivity check at start: with a trusted height and hash in the configuration (statesync.trust_height and
// trust_hash), a block store that has that height must hold the trusted block.
func CheckTrust(c *cfg.Config, bs blockSource) error {
	_, err := checkTrust(c, bs)
	return err
}

// RequireTrust refuses to run without a trust point (the hash of a block that the operator got from a channel they trust), unless NoTrustPoint
// says that the genesis document is the only anchor: a validator that starts from the genesis has it. State sync cannot run without one.
func RequireTrust(c *cfg.Config, o RunOptions) error {
	_, _, ok, err := trustPoint(c)
	if err != nil {
		return err
	}
	if !ok && c.StateSync.Enable {
		return errors.New("statesync.enable is true and there is no trust_height and trust_hash: state sync trusts a snapshot only against a trusted block")
	}
	if !ok && !o.NoTrustPoint {
		return errors.New("no trust point: set statesync.trust_height and statesync.trust_hash (a block of the network from a channel you trust; `init -trust-height H -trust-hash HEX`), or give -no-trust-point to rely on the genesis document alone (a validator that starts from the genesis)")
	}
	return nil
}

// awaitTrust repeats the check until the store reaches the trusted height (a node that syncs past it while running is checked then, not only at
// the next start). It returns nil when the check passed or the context ended, and the error of a mismatch.
func awaitTrust(ctx context.Context, c *cfg.Config, bs blockSource, poll time.Duration) error {
	for {
		done, err := checkTrust(c, bs)
		if done || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

// Run starts the node of a configuration.
func Run(c *cfg.Config, o RunOptions) (*Instance, error) {
	if err := c.ValidateBasic(); err != nil {
		return nil, err
	}
	if err := CheckExposure(c, o.APIAddr, o); err != nil {
		return nil, err
	}
	if err := CheckKeyFile(c.PrivValidatorKeyFile()); err != nil {
		return nil, err
	}
	if err := CheckKeyFile(c.NodeKeyFile()); err != nil {
		return nil, err
	}
	pv, err := loadPV(c)
	if err != nil {
		return nil, err
	}
	if err := checkSignState(c, pv); err != nil {
		return nil, err
	}
	nk, err := p2p.LoadNodeKey(c.NodeKeyFile())
	if err != nil {
		return nil, err
	}
	if err := RequireTrust(c, o); err != nil {
		return nil, err
	}
	a, err := app.New(app.Options{Dir: filepath.Join(c.RootDir, "data", "app"), SnapshotInterval: o.SnapshotInterval})
	if err != nil {
		return nil, err
	}
	w := o.Log
	if w == nil {
		w = os.Stderr
	}
	level, err := cmtlog.AllowLevel(c.LogLevel)
	if err != nil {
		level = cmtlog.AllowInfo()
	}
	logger := cmtlog.NewFilter(cmtlog.NewTMLogger(cmtlog.NewSyncWriter(w)), level)
	var creator proxy.ClientCreator = proxy.NewLocalClientCreator(a)
	if o.WrapApp != nil {
		creator = o.WrapApp(a)
	}
	n, err := cmtnode.NewNode(c, pv, nk, creator, cmtnode.DefaultGenesisDocProviderFunc(c), cfg.DefaultDBProvider,
		cmtnode.DefaultMetricsProvider(c.Instrumentation), logger)
	if err != nil {
		return nil, err
	}
	if err := CheckTrust(c, n.BlockStore()); err != nil {
		_ = n.BlockStore().Close()
		return nil, err
	}
	if err := n.Start(); err != nil {
		return nil, err
	}
	in := &Instance{Config: c, Node: n, App: a, Client: rpclocal.New(n), txSem: make(chan struct{}, maxConcurrent), proofSem: make(chan struct{}, maxConcurrent)}
	in.failed = make(chan struct{})
	var tctx context.Context
	tctx, in.stopTrust = context.WithCancel(context.Background())
	go in.watchTrust(tctx, logger)
	if o.APIAddr != "" {
		if err := in.startAPI(o.APIAddr); err != nil {
			_ = n.Stop()
			return nil, err
		}
	}
	return in, nil
}

// Stop stops the API and the node.
func (i *Instance) Stop() {
	if i.stopTrust != nil {
		i.stopTrust()
	}
	if i.api != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = i.api.Shutdown(ctx)
		cancel()
	}
	if i.Node.IsRunning() {
		_ = i.Node.Stop()
		i.Node.Wait()
	}
}

// isLoopback says whether an address ("tcp://127.0.0.1:26657", "localhost:8080") is on the loopback interface. An empty host (":8080") and
// the unspecified address (0.0.0.0) are not.
func isLoopback(addr string) bool {
	a := strings.TrimPrefix(strings.TrimPrefix(addr, "tcp://"), "http://")
	host, _, err := net.SplitHostPort(a)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CheckExposure refuses a configuration that exposes what must stay local: the RPC with its unsafe methods, a non-loopback RPC, gRPC or pprof
// address or API address (unless AllowRemote is set, and then they are the operator's responsibility behind their own access control), and peer
// exchange (a closed network of the validators in the genesis; unless AllowOpenP2P).
func CheckExposure(c *cfg.Config, apiAddr string, o RunOptions) error {
	if c.RPC.Unsafe {
		return errors.New("rpc.unsafe is true: the unsafe RPC methods (dialling peers, flushing the mempool) are refused; set it to false")
	}
	if !o.AllowRemote {
		for name, a := range map[string]string{"rpc.laddr": c.RPC.ListenAddress, "rpc.grpc_laddr": c.RPC.GRPCListenAddress, "rpc.pprof_laddr": c.RPC.PprofListenAddress, "the API address": apiAddr} {
			if a != "" && !isLoopback(a) {
				return fmt.Errorf("%s is %q, which is not on the loopback interface: the RPC and the API have no authentication and are for the machine of the node only; give -allow-remote-api only behind your own access control", name, a)
			}
		}
	}
	if c.P2P.PexReactor && !o.AllowOpenP2P {
		return errors.New("p2p.pex is true: peer exchange lets strangers into the network; the validators are the persistent peers of a closed network (give -allow-open-p2p to run an open one)")
	}
	return nil
}

// Failed is closed when the node stopped itself because its block store holds another block at the trusted height than the trusted hash; Err says why.
func (i *Instance) Failed() <-chan struct{} { return i.failed }

// Err is the reason of a stop by the node itself.
func (i *Instance) Err() error { return i.failErr }

func (i *Instance) watchTrust(ctx context.Context, logger cmtlog.Logger) {
	if err := awaitTrust(ctx, i.Config, i.Node.BlockStore(), 500*time.Millisecond); err != nil {
		logger.Error("weak subjectivity check failed: the node stops", "err", err)
		i.failErr = err
		go func() {
			if i.Node.IsRunning() {
				_ = i.Node.Stop()
			}
		}()
		close(i.failed)
	}
}
