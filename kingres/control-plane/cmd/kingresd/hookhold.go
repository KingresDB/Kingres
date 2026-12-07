// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// hookHold keeps the stored LDAP bind password closed on this server while a key file that the administrator provides (secrets-key-file) cannot be used by the
// library of a running instance (design 18.1 of credential-store-040.md). Only the LDAP kind is held: every other kind of the store works with the external key.
//
//	stale      a running instance still has an older kingres_ldap_password library mapped: the key file is not given to the instances, the LDAP gate is closed, the
//	           finding ldapLibraryStale is raised (the alert secretSurroundingsUnsafe) and the log names the instance
//	restarted  no instance is stale any more: the key file is given to the instances again (it is written at their next render), the gate stays closed until every
//	           running instance runs with the setting (restart it once more)
//	open       the gate is open again, with no restart of kingresd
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
	if err := h.stale(ctx); err != nil {
		if !h.held || h.reason != err.Error() {
			h.log.Error("the stored LDAP bind password is held on this server: secrets-key-file is not given to the instances", "error", err.Error())
		}
		h.held, h.reason = true, err.Error()
		instance.SetLdapSecretKeyFile("")
		secretstore.SetLdapHold(h.reason)
		return true
	}
	if !h.held {
		instance.SetLdapSecretKeyFile(h.keyFile)
		return false
	}
	instance.SetLdapSecretKeyFile(h.keyFile)
	if !h.applied(ctx) {
		h.reason = "the instances were restarted with the new library, but not yet with secrets-key-file: restart every instance once more"
		secretstore.SetLdapHold(h.reason)
		return true
	}
	h.held, h.reason = false, ""
	secretstore.ClearLdapHold()
	h.log.Info("the stored LDAP bind password is available again on this server")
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
