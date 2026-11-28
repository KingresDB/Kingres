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
	"github.com/cometbft/cometbft/store"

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
	// WrapApp lets a test replace the application with a faulty one.
	WrapApp func(*app.App) proxy.ClientCreator
}

// Instance is a running node.
type Instance struct {
	Config  *cfg.Config
	Node    *cmtnode.Node
	App     *app.App
	Client  *rpclocal.Local
	api     *http.Server
	APIAddr net.Addr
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
func CheckTrust(c *cfg.Config, bs *store.BlockStore) error {
	th, hs := c.StateSync.TrustHeight, strings.TrimSpace(c.StateSync.TrustHash)
	if th <= 0 && hs == "" {
		return nil
	}
	if th <= 0 || hs == "" {
		return errors.New("trust_height and trust_hash must be set together")
	}
	want, err := hex.DecodeString(hs)
	if err != nil || len(want) != 32 {
		return errors.New("trust_hash is not 32 bytes of hex")
	}
	if bs.Height() < th {
		return nil // the node has not reached the trusted height; state sync or block sync will check it against the same root
	}
	if bs.Base() > th {
		return nil // pruned below the trusted height: the root is not in this store any more
	}
	meta := bs.LoadBlockMeta(th)
	if meta == nil || !bytes.Equal(meta.BlockID.Hash, want) {
		return fmt.Errorf("the block store holds another block at the trusted height %d than the trusted hash %s: this node's history is not the one you trust; do not start it", th, hs)
	}
	return nil
}

// Run starts the node of a configuration.
func Run(c *cfg.Config, o RunOptions) (*Instance, error) {
	if err := c.ValidateBasic(); err != nil {
		return nil, err
	}
	if err := CheckKeyFile(c.PrivValidatorKeyFile()); err != nil {
		return nil, err
	}
	if err := CheckKeyFile(c.NodeKeyFile()); err != nil {
		return nil, err
	}
	pv, err := loadOrGenPV(c)
	if err != nil {
		return nil, err
	}
	nk, err := p2p.LoadNodeKey(c.NodeKeyFile())
	if err != nil {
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
	in := &Instance{Config: c, Node: n, App: a, Client: rpclocal.New(n)}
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
