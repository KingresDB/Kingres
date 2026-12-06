// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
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

	// stale instance: held, no key file for the instances, a finding that names the instance, other kinds untouched
	if !h.Check(ctx) || secretstore.StoredPasswordAvailable() || instance.LdapSecretKeyFile() != "" {
		t.Fatal("a stale instance must hold the LDAP kind and withhold the key file")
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
	// restarted with the new library, not yet with the setting: the key file is given again, the gate stays closed
	staleErr = nil
	if !h.Check(ctx) || instance.LdapSecretKeyFile() != "/run/k" || secretstore.StoredPasswordAvailable() {
		t.Fatal("restarted but not applied: key file given, gate closed")
	}
	if f := h.Findings(); len(f) != 1 || !strings.Contains(f[0].Detail, "once more") {
		t.Fatalf("%+v", f)
	}
	// every instance runs with the setting: open again, no restart of kingresd
	applied = true
	if h.Check(ctx) || !secretstore.StoredPasswordAvailable() || len(h.Findings()) != 0 || secretstore.LdapHold() != "" {
		t.Fatal("the hold must lift itself")
	}
	// not stale from the start: nothing is held and the key file is given at once
	instance.SetLdapSecretKeyFile("")
	if h.Check(ctx) || instance.LdapSecretKeyFile() != "/run/k" {
		t.Fatal("not stale: not held, key file given")
	}
	// stale again later
	staleErr = stale
	if !h.Check(ctx) || secretstore.StoredPasswordAvailable() {
		t.Fatal("held again")
	}
}
