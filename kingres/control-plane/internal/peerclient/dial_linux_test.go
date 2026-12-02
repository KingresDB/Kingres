// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package peerclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peers"
)

// swallow listens on a loopback port with a backlog of 0 and fills the accept queue, so that the kernel drops every
// further SYN: a connect to the address hangs until its own timeout, as a connect to a host that vanished. It needs no
// privilege. It returns the address.
func swallow(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	sa := &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}
	if err := syscall.Bind(fd, sa); err != nil {
		_ = syscall.Close(fd)
		t.Fatal(err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		_ = syscall.Close(fd)
		t.Fatal(err)
	}
	got, err := syscall.Getsockname(fd)
	if err != nil {
		_ = syscall.Close(fd)
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", got.(*syscall.SockaddrInet4).Port)
	var held []net.Conn
	for i := 0; i < 4; i++ {
		if c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond); err == nil {
			held = append(held, c)
		}
	}
	t.Cleanup(func() {
		for _, c := range held {
			_ = c.Close()
		}
		_ = syscall.Close(fd)
	})
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Skip("the accept queue of this kernel does not fill up: no black hole can be made")
	}
	return addr
}

func blackholeClient(t *testing.T, lost func(string) bool, dial time.Duration) *Client {
	t.Helper()
	f := newFixture(t, "127.0.0.1:1")
	pd, _ := peers.Open(t.TempDir())
	_ = pd.Put(peers.Peer{ServerID: "srv", InternalAddr: swallow(t)})
	return New(Config{PKIDir: f.dir, Peers: pd, Revoked: f.ca.Revoked, Timeout: time.Minute, DialTimeout: dial, Lost: lost})
}

// A host that drops every packet ends the call at the dial timeout, not at the kernel's.
func TestACallToAHostThatDropsPacketsEndsAtTheDialTimeout(t *testing.T) {
	c := blackholeClient(t, nil, 400*time.Millisecond)
	start := time.Now()
	// A call outside a step that changes something: made once.
	err := c.Do(context.Background(), "srv", "POST", "/forward", nil, nil)
	d := time.Since(start)
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("got %v", err)
	}
	if d < 300*time.Millisecond || d > 3*time.Second {
		t.Fatalf("the call took %s, want about the dial timeout of 400ms", d)
	}
}

// A dial timeout is a failure no request has seen, so a reading is made again, within the three tries: the budget is
// three dial timeouts, never more.
func TestADialTimeoutIsRepeatedWithinTheBudget(t *testing.T) {
	c := blackholeClient(t, nil, 400*time.Millisecond)
	start := time.Now()
	err := c.Do(fence.With(context.Background(), fence.Token{Task: 1, Epoch: 1}), "srv", "GET", "/state", nil, nil)
	d := time.Since(start)
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("got %v", err)
	}
	if d < 1100*time.Millisecond || d > 5*time.Second {
		t.Fatalf("three tries took %s, want about 3 x 400ms plus the pauses", d)
	}
}

// A server that the tracker calls dead is dialled once: the failover has gone on without it.
func TestADialTimeoutIsNotRepeatedAgainstALostServer(t *testing.T) {
	c := blackholeClient(t, func(id string) bool { return id == "srv" }, 400*time.Millisecond)
	start := time.Now()
	err := c.Do(fence.With(context.Background(), fence.Token{Task: 1, Epoch: 1}), "srv", "GET", "/state", nil, nil)
	d := time.Since(start)
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("got %v", err)
	}
	if d < 300*time.Millisecond || d > 1100*time.Millisecond {
		t.Fatalf("the call took %s, want one dial timeout of 400ms", d)
	}
}

// A server that is not lost is still repeated (the hook answers per server).
func TestTheLostHookIsAskedPerServer(t *testing.T) {
	c := blackholeClient(t, func(id string) bool { return id == "other" }, 300*time.Millisecond)
	start := time.Now()
	_ = c.Do(fence.With(context.Background(), fence.Token{Task: 1, Epoch: 1}), "srv", "GET", "/state", nil, nil)
	if d := time.Since(start); d < 800*time.Millisecond {
		t.Fatalf("a server that is not lost was dialled once only (%s)", d)
	}
}
