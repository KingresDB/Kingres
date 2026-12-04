// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-upgrade-helper-teststub is the helper of the upgrade built for the cluster tests (phase 19): the real helper code (internal/upgrade: the wire, the
// descriptors, the checks of the set and of the signed sums, the key set, the request keys, the lock, the records) running as an ordinary user on a Unix socket of its own,
// with a stand-in for dpkg or rpm behind the Runner (internal/upgrade/standin) that records the calls and fails on demand. It is NEVER part of a package: it is built by the
// tests, takes every place from its flags, and does not check that the files of its key store belong to root (the real helper does). The real package managers are tested
// by the container tests only.
//
//	kingres-upgrade-helper-teststub -socket S -state DIR -manager dpkg|rpm [-standin-state F] [-standin-calls F] [-standin-fail F] [-trust-key-file F]
//
// -trust-key-file names a file that holds a release key string; the key goes into the shipped directory of the key set at start, which is how a key that a package ships is
// trusted (a key that is endorsed is added through the key-add of the socket, as in production).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/upgrade"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/upgrade/standin"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "kingres-upgrade-helper-teststub:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs0 := flag.NewFlagSet("teststub", flag.ContinueOnError)
	socket := fs0.String("socket", "", "path of the Unix socket to listen on")
	state := fs0.String("state", "", "the state directory of the helper")
	manager := fs0.String("manager", "dpkg", "dpkg or rpm")
	sState := fs0.String("standin-state", "", "the state file of the stand-in package manager")
	sCalls := fs0.String("standin-calls", "", "the file that records the calls of the stand-in")
	sFail := fs0.String("standin-fail", "", "the file of the rules that make the stand-in fail")
	freeFile := fs0.String("free-file", "", "a file with the number of free bytes that the helper sees (a full volume for a test); without the file the volume's own answer")
	trust := fs0.String("trust-key-file", "", "a file with a release key string that is trusted as a shipped key")
	if err := fs0.Parse(args); err != nil {
		return err
	}
	if *socket == "" || *state == "" || (*manager != "dpkg" && *manager != "rpm") {
		return errors.New("-socket, -state and -manager dpkg|rpm are required")
	}
	if err := os.MkdirAll(*state, 0o700); err != nil {
		return err
	}
	shipped := filepath.Join(*state, "shipped")
	if err := os.MkdirAll(shipped, 0o700); err != nil {
		return err
	}
	if *trust != "" {
		if err := shipKey(shipped, *trust); err != nil {
			return err
		}
	}
	r := &standin.Runner{Manager: *manager, StateFile: *sState, CallsFile: *sCalls, FailFile: *sFail}
	var mgr upgrade.Manager = upgrade.Dpkg{R: r}
	if *manager == "rpm" {
		mgr = upgrade.RPM{R: r}
	}
	audit, err := os.OpenFile(filepath.Join(*state, "audit.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer audit.Close()
	keys := &upgrade.KeyStore{ShippedDir: shipped, AddedDir: filepath.Join(*state, "keys"), SeenDir: filepath.Join(*state, "seen"),
		CheckOwner: func(fs.FileInfo) error { return nil }}
	h := upgrade.New(upgrade.Config{
		StateDir: *state, Keys: keys, Mgr: mgr,
		ExpectedUID: func() (int, error) { return os.Getuid(), nil }, Lock: upgrade.LockDir, FreeBytes: freeFrom(*freeFile),
		Audit: audit, InstallAudit: audit, Version: "0.0.0-teststub", LogInterval: time.Second,
		LockFile: upgrade.LockFile, Alive: upgrade.ProcessAlive, ProcStart: upgrade.ProcStart,
	})
	_ = os.Remove(*socket)
	l, err := net.Listen("unix", *socket)
	if err != nil {
		return err
	}
	defer l.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() { <-ctx.Done(); _ = l.Close() }()
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		uc, ok := c.(*net.UnixConn)
		if !ok {
			_ = c.Close()
			continue
		}
		// one connection is one request; the real helper handles it in a process of its own, the stub in a goroutine
		go h.ServeConn(ctx, uc)
	}
}

// shipKey writes the key of the file into the shipped directory as a package would: <fingerprint>.key holding the key string and a newline.
func shipKey(dir, file string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	text := strings.TrimSpace(string(b))
	k, err := upgrade.ParseKeyString(text)
	if err != nil {
		return fmt.Errorf("the key file does not hold a release key: %w", err)
	}
	fp := upgrade.Fingerprint(k)
	return os.WriteFile(filepath.Join(dir, fp+".key"), []byte(text+"\n"), 0o600)
}

// freeFrom is the free space that the helper sees: the number in the file while it exists (a test makes the volume full or empty by writing it), else the volume's own.
func freeFrom(file string) func(dir string) (uint64, error) {
	return func(dir string) (uint64, error) {
		if file != "" {
			if b, err := os.ReadFile(file); err == nil {
				if n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err == nil {
					return n, nil
				}
			}
		}
		return upgrade.FreeBytes(dir)
	}
}
