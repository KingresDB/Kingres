// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

func TestHookHoldClosesOnlyTheLdapKindAndLiftsItself(t *testing.T) {
	defer secretstore.ClearLdapHold()
	defer instance.SetLdapSecretKeyFile("")
	stale := errors.New("instance 101 still runs an older kingres_ldap_password library: restart the instance first")
	var staleErr error = stale
	applied := false
	h := &hookHold{keyFile: "/run/k", log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		stale:   func(context.Context) error { return staleErr },
		applied: func(context.Context) error { return appliedErr(applied) }}
	ctx := context.Background()

	// stale instance: held, the key file IS given to the renderer (one restart of the instance is then enough), a finding that names the instance, other kinds untouched
	if !h.Check(ctx) || secretstore.StoredPasswordAvailable() || instance.LdapSecretKeyFile() != "/run/k" {
		t.Fatal("a stale instance must hold the LDAP kind and the key file must reach the renderer")
	}
	if f := h.Findings(); len(f) != 1 || f[0].Code != secretstore.FindLdapLibraryStale || !strings.Contains(f[0].Detail, "instance 101") || !strings.Contains(f[0].Detail, "restart the instance") {
		t.Fatalf("%+v", f)
	}
	if !strings.Contains(secretstore.HeldMessage(), "restart the instance first") {
		t.Fatal(secretstore.HeldMessage())
	}
	defer secretstore.SetKindAvailable(secretstore.KindBackupS3, true)()
	if !secretstore.KindAvailable(secretstore.KindBackupS3) || secretstore.KindAvailable(secretstore.KindLDAPBind) {
		t.Fatal("only the LDAP kind is closed")
	}
	// the library is current but the instance runs without the current key file: still held
	staleErr = nil
	if !h.Check(ctx) || secretstore.StoredPasswordAvailable() {
		t.Fatal("not applied: gate closed")
	}
	if f := h.Findings(); len(f) != 1 || !strings.Contains(f[0].Detail, "secrets-key-file") {
		t.Fatalf("%+v", f)
	}
	// every instance runs with the setting: open again, no restart of kingresd
	applied = true
	if h.Check(ctx) || !secretstore.StoredPasswordAvailable() || len(h.Findings()) != 0 || secretstore.LdapHold() != "" {
		t.Fatal("the hold must lift itself")
	}
	// stale again later
	staleErr = stale
	if !h.Check(ctx) || secretstore.StoredPasswordAvailable() {
		t.Fatal("held again")
	}
}

// The answer is asked on every check, not only while held: the first check with no instance running opens the gate, an instance then starts from the old
// file (EnsureConfig renders the new line, a reload cannot apply a postmaster setting), and the next check - the tick, or the recheck after the render or the start -
// must close it. It opens again when the instance runs with the key file, and an unrelated rewrite of a managed file does not matter while the answer is right.
func TestHookHoldAsksOnEveryCheckNotOnlyWhileHeld(t *testing.T) {
	defer secretstore.ClearLdapHold()
	defer instance.SetLdapSecretKeyFile("")
	applied := true // the first check: nothing runs, nothing to apply
	calls := 0
	h := &hookHold{keyFile: "/run/k", log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		stale:   func(context.Context) error { return nil },
		applied: func(context.Context) error { calls++; return appliedErr(applied) }}
	ctx := context.Background()
	if h.Check(ctx) || !secretstore.StoredPasswordAvailable() {
		t.Fatal("no instance runs: open")
	}
	applied = false // an instance started from the old file
	if !h.Check(ctx) || secretstore.StoredPasswordAvailable() {
		t.Fatal("an instance that runs without the current key file must close an open gate (H1)")
	}
	applied = true // restarted with the key file
	if h.Check(ctx) || !secretstore.StoredPasswordAvailable() {
		t.Fatal("must open when applied")
	}
	if calls != 3 {
		t.Fatalf("applied asked %d times in 3 checks", calls)
	}
}

// The log names the held state and the path of the key file, and never a byte of the key: the key file of the test holds a marker that must not appear.
func TestHookHoldLogNamesThePathAndNoKey(t *testing.T) {
	defer secretstore.ClearLdapHold()
	defer instance.SetLdapSecretKeyFile("")
	const marker = "KEYMATERIAL-MUST-NOT-APPEAR-0123456789"
	kf := filepath.Join(t.TempDir(), "store.key")
	if err := os.WriteFile(kf, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	h := &hookHold{keyFile: kf, log: slog.New(slog.NewTextHandler(&buf, nil)),
		stale: func(context.Context) error {
			return errors.New("instance 1 still runs an older kingres_ldap_password library")
		},
		applied: func(context.Context) error { return errors.New("instance 1 cannot be asked") }}
	h.Check(context.Background())
	out := buf.String() + secretstore.HeldMessage()
	for _, f := range h.Findings() {
		out += f.Detail
	}
	if !strings.Contains(buf.String(), "held") || !strings.Contains(buf.String(), "secretsKeyFile") || !strings.Contains(buf.String(), filepath.Base(kf)) {
		t.Fatalf("the log must name the held state and the path of the key file: %s", buf.String())
	}
	if strings.Contains(out, marker) {
		t.Fatalf("key material in a log, a finding or a message: %s", out)
	}
}

func appliedErr(ok bool) error {
	if ok {
		return nil
	}
	return errors.New("instance 1 runs with another kingres_ldap_password.key_file than the current one")
}

// H1 of the third review: a check whose question never answers (a postmaster that accepts the connection and never replies) ends at its deadline, counts as not
// applied and closes the gate, and Findings answers while the check is still running.
func TestHookHoldHungQuestionClosesTheGateAtTheDeadlineAndFindingsAnswers(t *testing.T) {
	defer secretstore.ClearLdapHold()
	defer instance.SetLdapSecretKeyFile("")
	started := make(chan struct{}, 1)
	h := &hookHold{keyFile: "/run/k", log: slog.New(slog.NewTextHandler(io.Discard, nil)), timeout: 300 * time.Millisecond,
		stale: func(context.Context) error { return nil },
		applied: func(ctx context.Context) error {
			started <- struct{}{}
			<-ctx.Done() // the question blocks until its context ends
			return ctx.Err()
		}}
	done := make(chan bool, 1)
	go func() { done <- h.Check(context.Background()) }()
	<-started
	answered := make(chan struct{})
	go func() { _ = h.Findings(); close(answered) }()
	select {
	case <-answered:
	case <-time.After(150 * time.Millisecond):
		t.Fatal("Findings waited behind a running check")
	}
	select {
	case held := <-done:
		if !held || secretstore.StoredPasswordAvailable() {
			t.Fatal("a check that cannot finish must close the gate")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check did not end at its deadline")
	}
	if f := h.Findings(); len(f) != 1 || !strings.Contains(f[0].Detail, "did not finish in time") {
		t.Fatalf("%+v", f)
	}
}

// A question that ignores its context altogether still ends the check at the deadline.
func TestHookHoldQuestionThatIgnoresItsContextStillEndsAtTheDeadline(t *testing.T) {
	defer secretstore.ClearLdapHold()
	defer instance.SetLdapSecretKeyFile("")
	release := make(chan struct{})
	defer close(release)
	h := &hookHold{keyFile: "/run/k", log: slog.New(slog.NewTextHandler(io.Discard, nil)), timeout: 200 * time.Millisecond,
		stale:   func(context.Context) error { return nil },
		applied: func(context.Context) error { <-release; return nil }}
	if !h.Check(context.Background()) || secretstore.StoredPasswordAvailable() {
		t.Fatal("fail closed at the deadline")
	}
}

// Many requests while checks run collapse into a bounded number of checks.
func TestHookHoldRequestsCollapse(t *testing.T) {
	defer secretstore.ClearLdapHold()
	defer instance.SetLdapSecretKeyFile("")
	var mu sync.Mutex
	runs := 0
	gate := make(chan struct{})
	h := &hookHold{keyFile: "/run/k", log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		stale: func(context.Context) error { return nil },
		applied: func(context.Context) error {
			mu.Lock()
			runs++
			mu.Unlock()
			<-gate
			return nil
		}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.Run(ctx, time.Hour)
	h.Request()
	for i := 0; i < 1000; i++ { // while the first check is blocked
		h.Request()
	}
	time.Sleep(100 * time.Millisecond)
	close(gate)
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if runs < 1 || runs > 2 {
		t.Fatalf("1001 requests ran %d checks, want at most 2", runs)
	}
}
