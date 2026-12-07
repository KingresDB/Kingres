// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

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
		applied: func(context.Context) bool { return applied }}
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

// A key file that is set (or changed) while instances run: the first check holds the gate until every instance runs with it, and after that an unrelated render
// of a managed file (a later file time) does not close it again.
func TestHookHoldFirstCheckWaitsForAppliedAndLaterChecksDoNot(t *testing.T) {
	defer secretstore.ClearLdapHold()
	defer instance.SetLdapSecretKeyFile("")
	applied := false
	h := &hookHold{keyFile: "/run/k", log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		stale:   func(context.Context) error { return nil },
		applied: func(context.Context) bool { return applied }}
	ctx := context.Background()
	if !h.Check(ctx) || secretstore.StoredPasswordAvailable() {
		t.Fatal("first check with an instance that does not run with the key file must hold")
	}
	applied = true
	if h.Check(ctx) || !secretstore.StoredPasswordAvailable() {
		t.Fatal("must open when applied")
	}
	applied = false // an unrelated render touched the file: the open gate stays open
	if h.Check(ctx) || !secretstore.StoredPasswordAvailable() {
		t.Fatal("an open gate is not closed by a later file time")
	}
}

// The key file path goes to the log only as a path; nothing of a key.
func TestHookHoldLogNamesNoKey(t *testing.T) {
	defer secretstore.ClearLdapHold()
	defer instance.SetLdapSecretKeyFile("")
	var buf bytes.Buffer
	h := &hookHold{keyFile: "/run/k", log: slog.New(slog.NewTextHandler(&buf, nil)),
		stale: func(context.Context) error {
			return errors.New("instance 1 still runs an older kingres_ldap_password library")
		},
		applied: func(context.Context) bool { return true }}
	h.Check(context.Background())
	if !strings.Contains(buf.String(), "held") || strings.Contains(buf.String(), "/run/k") {
		t.Fatal(buf.String())
	}
}
