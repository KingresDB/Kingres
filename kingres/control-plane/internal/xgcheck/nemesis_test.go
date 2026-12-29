// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseFaults(t *testing.T) {
	st, err := ParseFaults("origin-kill:after_first_prepare:0.02,kill-node:2@5s,cut:3@10s,heal:3@15s,restart-all@20s")
	if err != nil {
		t.Fatal(err)
	}
	if len(st) != 5 || st[0].Action != "origin-kill" || st[1].At != 5*time.Second || st[1].Args[0] != "2" || st[4].Action != "restart-all" {
		t.Fatalf("unexpected %+v", st)
	}
	st2, err := ParseFaults("kill-node:r@20s*60s")
	if err != nil || len(st2) != 1 || st2[0].Every != 60*time.Second || st2[0].At != 20*time.Second {
		t.Fatalf("repeat: %+v %v", st2, err)
	}
	if _, err := ParseFaults("no-such-fault@1s"); err == nil {
		t.Fatal("an unknown action must be refused")
	}
}

func TestGoAheadRequired(t *testing.T) {
	t.Setenv("KINGRES_BENCH_GO_FILE", filepath.Join(t.TempDir(), "none"))
	if RequireGoAhead() == nil {
		t.Fatal("no go-ahead file must refuse")
	}
	if _, err := NewFaultNemesis(nil, "", false, nil); err == nil {
		t.Fatal("a real fault run must refuse without the go-ahead")
	}
	if _, err := NewFaultNemesis(nil, "", true, nil); err != nil {
		t.Fatal("a dry run needs no go-ahead")
	}
}

func TestProxyCut(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); c.Close() }()
		}
	}()
	pl, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := pl.Addr().String()
	pl.Close()
	ctl := filepath.Join(t.TempDir(), "cut")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = RunProxy(ctx, addr, echo.Addr().String(), ctl) }()
	time.Sleep(200 * time.Millisecond)
	ping := func() bool {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return false
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(time.Second))
		if _, err := c.Write([]byte("x")); err != nil {
			return false
		}
		b := make([]byte, 1)
		_, err = c.Read(b)
		return err == nil
	}
	if !ping() {
		t.Fatal("the proxy must forward")
	}
	_ = os.WriteFile(ctl, nil, 0o600)
	if ping() {
		t.Fatal("a cut proxy must not forward")
	}
	_ = os.Remove(ctl)
	if !ping() {
		t.Fatal("a healed proxy must forward")
	}
}

func TestPickNodePaired(t *testing.T) {
	n := &FaultNemesis{}
	for k := 0; k < 20; k++ {
		a, b := n.pickNode("r1", k, 5), n.pickNode("r1", k, 5)
		if a != b {
			t.Fatalf("repetition %d: r1 gave %s and %s", k, a, b)
		}
	}
	if n.pickNode("3", 0, 5) != "3" {
		t.Fatal("a number is itself")
	}
}
