// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// hookHold keeps the stored LDAP bind password closed on this server while a key file that the administrator provides (secrets-key-file) cannot be used by the
// library of a running instance (design 18.1 of credential-store-040.md). Only the LDAP kind is held: every other kind of the store works with the external key.
//
// The key file is rendered into every managed file from the start of kingresd (instance.EnsureConfig), whatever the state; one restart of an instance gives it the
// current library and the key file together. The gate is closed (secretstore.SetLdapHold, the finding ldapLibraryStale, the alert secretSurroundingsUnsafe, a log line
// that names the cause) while
//
//	stale      a running instance still has an older kingres_ldap_password library mapped, or
//	unapplied  a running instance does not use the current key file (the postmaster is asked for its value of kingres_ldap_password.key_file), or one that
//	           is not running has a managed file without the current line, or the state cannot be told
//
// and opens by itself when neither holds, with no restart of kingresd.
type hookHold struct {
	stale   func(ctx context.Context) error // instance.Manager.HookLibraryStale
	applied func(ctx context.Context) bool  // instance.Manager.HookKeyFileApplied
	keyFile string                          // the absolute path of secrets-key-file
	log     *slog.Logger

	mu     sync.Mutex
	held   bool
	reason string
}

// Check runs the check once and changes the state; it returns whether the LDAP kind is held.
func (h *hookHold) Check(ctx context.Context) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	// The key file is always given to the renderer: a managed file that already names it is what a single restart of the instance needs (a running instance with
	// an older library drops the unknown setting with a warning at a reload, and stays held below). The hold is only about the gate of the stored password.
	instance.SetLdapSecretKeyFile(h.keyFile)
	reason := ""
	if err := h.stale(ctx); err != nil {
		reason = err.Error()
	} else if !h.applied(ctx) { // asked on every call: the running instance itself says which value it uses (design 18.2), nothing is remembered
		reason = "an instance runs without the current secrets-key-file: restart it (the managed file already names the key file)"
	}
	if reason != "" {
		if !h.held || h.reason != reason {
			h.log.Error("the stored LDAP bind password is held on this server", "reason", reason, "secretsKeyFile", h.keyFile)
		}
		h.held, h.reason = true, reason
		secretstore.SetLdapHold(reason)
		return true
	}
	if h.held {
		h.log.Info("the stored LDAP bind password is available again on this server")
	}
	h.held, h.reason = false, ""
	secretstore.ClearLdapHold()
	return false
}

// Findings is the extra finding of the check of the surroundings while the LDAP kind is held.
func (h *hookHold) Findings() []secretstore.Finding {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.held {
		return nil
	}
	return []secretstore.Finding{{Code: secretstore.FindLdapLibraryStale, Detail: "the stored LDAP bind password is held on this server: " + h.reason}}
}

// Run checks every interval until ctx ends.
func (h *hookHold) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.Check(ctx)
		}
	}
}

// runningKeyFile asks the running instance id for the value its postmaster uses for kingres_ldap_password.key_file (a PGC_POSTMASTER setting: the value of the
// last start, not of the file on disk, so a reload that only recorded a new line shows the old value here and a pending restart). The library's own definition is
// meant: a placeholder that an older library leaves for an unknown name is not an answer. Not running, no connection, no such setting: an error, which the gate
// counts as not applied.
func runningKeyFile(ctx context.Context, svc *cluster.Service, m *instance.Manager, id int) (string, error) {
	mk, err := m.Managed(id)
	if err != nil {
		return "", err
	}
	c, err := svc.ServiceConnAt(ctx, id, mk.Port, "postgres")
	if err != nil {
		return "", err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var v string
	err = c.QueryRow(ctx, `SELECT setting FROM pg_catalog.pg_settings WHERE name = $1 AND short_desc <> 'GUC_CUSTOM_PLACEHOLDER'`, instance.HookKeyFileSetting).Scan(&v)
	return v, err
}
