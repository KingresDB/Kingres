// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"errors"
	"fmt"

	"context"
	"github.com/jackc/pgx/v5"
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
	applied func(ctx context.Context) error // instance.Manager.HookKeyFileApplied: nil when every instance is on the current key file, else the reason
	keyFile string                          // the absolute path of secrets-key-file
	log     *slog.Logger
	timeout time.Duration // the deadline of one check (0: hookCheckTimeout)

	runMu sync.Mutex // one check runs at a time; it is held for the network, never by Findings or the state
	mu    sync.Mutex // the state below only: never held while a check asks anything
	held  bool
	// reason is what the held state says; it holds no secret and no key byte
	reason string

	wake   chan struct{} // capacity 1: a pending request for a check (Request)
	wakeMu sync.Once
}

// hookCheckTimeout is the deadline of one check, the tick as well as a recheck.
const hookCheckTimeout = 30 * time.Second

func (h *hookHold) deadline() time.Duration {
	if h.timeout > 0 {
		return h.timeout
	}
	return hookCheckTimeout
}

func (h *hookHold) wakeCh() chan struct{} {
	h.wakeMu.Do(func() { h.wake = make(chan struct{}, 1) })
	return h.wake
}

// Request asks Run for a check soon and returns at once. Requests that arrive while one is pending are one request, so a burst of starts and renders costs a
// bounded number of checks (at most one running and one pending), not a goroutine each.
func (h *hookHold) Request() {
	select {
	case h.wakeCh() <- struct{}{}:
	default:
	}
}

// Check runs the check once under its own deadline and changes the state; it returns whether the LDAP kind is held. A check that does not finish in time (a
// postmaster that accepts the connection and never answers) counts as NOT applied: the gate closes (fail closed) and the reason says so. The state has a mutex
// of its own, so Findings never waits behind a check.
func (h *hookHold) Check(ctx context.Context) bool {
	h.runMu.Lock()
	defer h.runMu.Unlock()
	// The key file is always given to the renderer: a managed file that already names it is what a single restart of the instance needs (a running instance with
	// an older library drops the unknown setting with a warning at a reload, and stays held below). The hold is only about the gate of the stored password.
	instance.SetLdapSecretKeyFile(h.keyFile)
	cctx, cancel := context.WithTimeout(ctx, h.deadline())
	defer cancel()
	reason := h.ask(cctx)
	h.mu.Lock()
	defer h.mu.Unlock()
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

// ask returns "" when nothing holds the gate, else the reason. The questions run in a goroutine of their own so that one that ignores its context still ends
// the check at the deadline.
func (h *hookHold) ask(ctx context.Context) string {
	done := make(chan string, 1)
	go func() {
		if err := h.stale(ctx); err != nil {
			done <- err.Error()
			return
		}
		if err := h.applied(ctx); err != nil { // asked on every call: the running instance itself says which value it uses (design 18.2), nothing is remembered
			done <- "an instance runs without the current secrets-key-file, or cannot be asked: " + err.Error() + " (restart it; the managed file already names the key file)"
			return
		}
		done <- ""
	}()
	select {
	case r := <-done:
		return r
	case <-ctx.Done():
		return "the check of the instances did not finish in time (" + ctx.Err().Error() + "): an instance may not answer, so the gate stays closed"
	}
}

// Findings is the extra finding of the check of the surroundings while the LDAP kind is held. It never waits for a check.
func (h *hookHold) Findings() []secretstore.Finding {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.held {
		return nil
	}
	return []secretstore.Finding{{Code: secretstore.FindLdapLibraryStale, Detail: "the stored LDAP bind password is held on this server: " + h.reason}}
}

// Run checks every interval, and when Request asked, until ctx ends. One worker: checks never overlap and requests do not pile up.
func (h *hookHold) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.Check(ctx)
		case <-h.wakeCh():
			h.Check(ctx)
		}
	}
}

// runningKeyFile asks the running instance id for the value its postmaster uses for kingres_ldap_password.key_file and whether it waits for a restart. The setting
// is PGC_POSTMASTER: after a reload without a restart pg_settings shows the OLD value and pending_restart true. On PostgreSQL 18 and 19 a placeholder row (a name
// of an unloaded library) is never in pg_settings, and under a prefix that the library reserved an older library has no row at all, so no row means the library
// does not define the setting: an error, which the gate counts as not applied. Not running, no connection, a service that is off: an error as well.
func runningKeyFile(ctx context.Context, svc *cluster.Service, m *instance.Manager, id int) (string, bool, error) {
	mk, err := m.Managed(id)
	if err != nil {
		return "", false, err
	}
	c, err := svc.ServiceConnAt(ctx, id, mk.Port, "postgres")
	if err != nil {
		return "", false, fmt.Errorf("no service connection: %w", err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var v string
	var pending bool
	err = c.QueryRow(ctx, `SELECT setting, pending_restart FROM pg_catalog.pg_settings WHERE name = $1`, instance.HookKeyFileSetting).Scan(&v, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, errors.New("the instance has no such setting (an older library, or the library is not loaded)")
	}
	if err != nil {
		return "", false, fmt.Errorf("the query failed: %w", err)
	}
	return v, pending, nil
}
