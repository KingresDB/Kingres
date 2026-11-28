// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command testnode runs a notary node for the network tests, with an optional injected fault. It is never shipped: the tests build it into
// a temporary directory.
//
//	testnode -home DIR -api ADDR [-fault wrong-app-hash]
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/proxy"

	"github.com/KingresDB/Kingres/kingres/notary/internal/app"
	"github.com/KingresDB/Kingres/kingres/notary/internal/node"
)

// faulty computes a wrong application hash: a validator whose software or state is broken.
type faulty struct{ *app.App }

func (f faulty) FinalizeBlock(ctx context.Context, req *abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	r, err := f.App.FinalizeBlock(ctx, req)
	if err == nil && len(r.AppHash) > 0 {
		r.AppHash = append([]byte(nil), r.AppHash...)
		r.AppHash[0] ^= 0xff
	}
	return r, err
}

func main() {
	home := flag.String("home", "", "home directory")
	api := flag.String("api", "127.0.0.1:0", "API address")
	fault := flag.String("fault", "", "injected fault: wrong-app-hash")
	snap := flag.Int64("snapshot-interval", 5, "blocks between snapshots")
	flag.Parse()
	c, err := node.Load(*home)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	o := node.RunOptions{APIAddr: *api, Log: io.Discard, SnapshotInterval: *snap, NoTrustPoint: true}
	if *fault == "wrong-app-hash" {
		o.WrapApp = func(a *app.App) proxy.ClientCreator { return proxy.NewLocalClientCreator(faulty{a}) }
	}
	in, err := node.Run(c, o)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("api", in.APIAddr.String())
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	<-ch
	in.Stop()
}
