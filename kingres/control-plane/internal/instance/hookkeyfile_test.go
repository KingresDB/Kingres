// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// keyFileRig is one managed instance with a fake pg_ctl (status, reload) and a fake answer of the running postmaster for kingres_ldap_password.key_file.
type keyFileRig struct {
	m       *Manager
	conf    string
	mu      sync.Mutex
	up      bool
	statErr error
	reloads int
	value   string
	askErr  error
	pending bool
	asked   int
}

func newKeyFileRig(t *testing.T) *keyFileRig {
	t.Helper()
	bin := fakeInstallation(t, true)
	m, conf := managedInstance(t, bin, "kingres_shard,kingres_ledger")
	r := &keyFileRig{m: m, conf: conf}
	m.runner = func(ctx context.Context, prog string, args ...string) (string, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if prog == "pg_ctl" && len(args) > 0 {
			switch args[0] {
			case "status":
				if r.statErr != nil {
					return "", r.statErr
				}
				if r.up {
					return "pg_ctl: server is running", nil
				}
				return "", exec.Command("sh", "-c", "exit 3").Run() // an ExitError with code 3: not running
			case "reload":
				r.reloads++
				return "", nil
			}
		}
		out, err := exec.CommandContext(ctx, filepath.Join(bin, prog), args...).Output() //nolint:gosec // the fake pg_config of the test
		return strings.TrimSpace(string(out)), err
	}
	m.SetHookKeyFileReader(func(context.Context, int) (string, bool, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.asked++
		return r.value, r.pending, r.askErr
	})
	SetLdapSecretKeyFile("")
	if _, err := m.EnsureConfig(1); err != nil { // the preload list is brought up to date once
		t.Fatal(err)
	}
	t.Cleanup(func() { SetLdapSecretKeyFile("") })
	return r
}

func (r *keyFileRig) set(f func()) { r.mu.Lock(); f(); r.mu.Unlock() }
func (r *keyFileRig) reloadCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reloads
}

func TestHookKeyFileAppliedAsksTheRunningInstance(t *testing.T) {
	r := newKeyFileRig(t)
	ctx := context.Background()
	SetLdapSecretKeyFile("/run/k")

	// not running, file without the current line (a key file was set or changed): not applied, and an instance started from this file is never seen as applied
	if r.m.HookKeyFileApplied(ctx) == nil {
		t.Fatal("an instance that is not running and has an old file must keep the gate closed")
	}
	// EnsureConfig renders the line: the next start reads it, so a stopped instance is applied
	if changed, err := r.m.EnsureConfig(1); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if r.m.HookKeyFileApplied(ctx) != nil {
		t.Fatal("not running with the current line in its file: applied")
	}
	// running: the file is irrelevant, the postmaster is asked
	r.set(func() { r.up = true; r.value = "/run/old" })
	if r.m.HookKeyFileApplied(ctx) == nil {
		t.Fatal("a running instance with another value is not applied, whatever the file says")
	}
	for name, f := range map[string]func(){
		"the question fails":   func() { r.askErr = errors.New("no connection") },
		"an empty answer":      func() { r.askErr = nil; r.value = "" },
		"another path":         func() { r.value = "/run/k2" },
		"a prefix of the path": func() { r.value = "/run/" },
	} {
		r.set(f)
		if r.m.HookKeyFileApplied(ctx) == nil {
			t.Errorf("%s: must not count as applied", name)
		}
	}
	r.set(func() { r.askErr = nil; r.value = "/run/k" })
	if r.m.HookKeyFileApplied(ctx) != nil {
		t.Fatal("the running value is the key file: applied")
	}
	// an unrelated rewrite of the managed file (a later file time, the same line) does not matter
	later := time.Now().Add(time.Hour)
	_ = os.Chtimes(r.conf, later, later)
	if r.m.HookKeyFileApplied(ctx) != nil {
		t.Fatal("a later file time must not close an applied instance")
	}
	// no reader: a running instance cannot be asked, fail closed
	r.m.SetHookKeyFileReader(nil)
	if r.m.HookKeyFileApplied(ctx) == nil {
		t.Fatal("a running instance that cannot be asked is not applied")
	}
}

// M1: an error of the question whether the instance runs is not "applied" (and not "not running"); the guard of a rekey refuses for the same reason.
func TestHookRunningErrorIsNotApplied(t *testing.T) {
	r := newKeyFileRig(t)
	ctx := context.Background()
	SetLdapSecretKeyFile("/run/k")
	if _, err := r.m.EnsureConfig(1); err != nil {
		t.Fatal(err)
	}
	if r.m.HookKeyFileApplied(ctx) != nil {
		t.Fatal("setup: a stopped instance with the line is applied")
	}
	r.set(func() { r.statErr = errors.New("pg_ctl status failed") })
	if r.m.HookKeyFileApplied(ctx) == nil {
		t.Fatal("an error of Running must not count as applied")
	}
	if err := r.m.HookLibraryStale(ctx); err == nil {
		t.Fatal("an error of Running must not count as 'not stale'")
	}
	r.set(func() { r.statErr = nil })
	if err := r.m.HookLibraryStale(ctx); err != nil {
		t.Fatalf("a stopped instance is not stale: %v", err)
	}
}

// H1, step by step: the key file is changed, no instance runs at the first check (it would open), the instance is then started from the OLD file, EnsureConfig
// renders the new line and a PGC_POSTMASTER setting cannot be applied by a reload: the gate must stay closed until the instance has been restarted.
func TestHookKeyFileGateHeldWhenInstanceStartsFromOldFile(t *testing.T) {
	r := newKeyFileRig(t)
	ctx := context.Background()
	SetLdapSecretKeyFile("/run/k")
	if _, err := r.m.EnsureConfig(1); err != nil { // the file names /run/k
		t.Fatal(err)
	}
	r.set(func() { r.up, r.value = true, "/run/k" })
	if r.m.HookKeyFileApplied(ctx) != nil {
		t.Fatal("setup: applied")
	}
	// the key file is changed and the host restarts: nothing runs at the first check, the old file is still on disk
	r.set(func() { r.up = false })
	SetLdapSecretKeyFile("/run/k2")
	if r.m.HookKeyFileApplied(ctx) == nil {
		t.Fatal("first check: nothing runs but the file is old: closed")
	}
	// kingresd starts the instance from the old file
	r.set(func() { r.up, r.value = true, "/run/k" })
	if r.m.HookKeyFileApplied(ctx) == nil {
		t.Fatal("started from the old file: closed")
	}
	// EnsureConfig renders the new line; the reload cannot change a postmaster setting
	before := r.reloadCount()
	if changed, err := r.m.EnsureConfig(1); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if r.reloadCount() != before+1 {
		t.Fatal("a running instance must be reloaded when the line changes, so that pending_restart shows (L4)")
	}
	if r.m.HookKeyFileApplied(ctx) == nil {
		t.Fatal("rendered but not restarted: the running value is still the old one, closed")
	}
	// restart: the postmaster reads the new line
	r.set(func() { r.value = "/run/k2" })
	if r.m.HookKeyFileApplied(ctx) != nil {
		t.Fatal("restarted with the new line: open")
	}
}

// L6: kingresd ended between the render and the reload: the file is current at the next start, the running instance never reloaded. EnsureConfig reloads when the
// running value differs, and not otherwise.
func TestEnsureConfigReloadsARunningInstanceWithAnotherKeyFileValue(t *testing.T) {
	r := newKeyFileRig(t)
	SetLdapSecretKeyFile("/run/k")
	if _, err := r.m.EnsureConfig(1); err != nil {
		t.Fatal(err)
	}
	r.set(func() { r.up, r.value, r.reloads = true, "/run/old", 0 })
	if changed, err := r.m.EnsureConfig(1); err != nil || changed {
		t.Fatalf("a current file is not rewritten: %v %v", changed, err)
	}
	if r.reloadCount() != 1 {
		t.Fatalf("reloads = %d, want 1: the running value differs from the file", r.reloadCount())
	}
	r.set(func() { r.value, r.reloads = "/run/k", 0 })
	_, _ = r.m.EnsureConfig(1)
	r.set(func() { r.askErr = errors.New("down") })
	_, _ = r.m.EnsureConfig(1)
	r.m.SetHookKeyFileReader(nil)
	_, _ = r.m.EnsureConfig(1)
	if r.reloadCount() != 0 {
		t.Fatalf("reloads = %d, want 0: right value, unanswered question, no reader", r.reloadCount())
	}
}

// The recheck runs after EnsureConfig changed a file.
func TestEnsureConfigCallsTheRecheck(t *testing.T) {
	r := newKeyFileRig(t)
	got := make(chan struct{}, 4)
	r.m.SetHookRecheck(func() { got <- struct{}{} })
	SetLdapSecretKeyFile("/run/k")
	if changed, err := r.m.EnsureConfig(1); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no recheck after EnsureConfig rewrote the file")
	}
	if changed, _ := r.m.EnsureConfig(1); changed {
		t.Fatal("second call must not change")
	}
	select {
	case <-got:
		t.Fatal("a recheck without any change")
	case <-time.After(200 * time.Millisecond):
	}
}

// M2 of the third review: a running instance that already waits for its restart (pending_restart) is not reloaded again by every EnsureConfig of a current file.
func TestEnsureConfigDoesNotReloadAnInstanceThatWaitsForItsRestart(t *testing.T) {
	r := newKeyFileRig(t)
	SetLdapSecretKeyFile("/run/k")
	if _, err := r.m.EnsureConfig(1); err != nil {
		t.Fatal(err)
	}
	r.set(func() { r.up, r.value, r.pending, r.reloads = true, "/run/old", true, 0 })
	for i := 0; i < 3; i++ {
		_, _ = r.m.EnsureConfig(1)
	}
	if r.reloadCount() != 0 {
		t.Fatalf("reloads = %d, want 0: the setting already waits for a restart", r.reloadCount())
	}
	r.set(func() { r.pending = false })
	_, _ = r.m.EnsureConfig(1)
	if r.reloadCount() != 1 {
		t.Fatalf("reloads = %d, want 1: the value differs and nothing is pending", r.reloadCount())
	}
}

// M4: the reason names the case.
func TestHookKeyFileAppliedReasonsTellTheCasesApart(t *testing.T) {
	r := newKeyFileRig(t)
	ctx := context.Background()
	SetLdapSecretKeyFile("/run/k")
	has := func(err error, sub string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), sub) {
			t.Errorf("want a reason with %q, got %v", sub, err)
		}
	}
	has(r.m.HookKeyFileApplied(ctx), "not running and its managed file has no current")
	_, _ = r.m.EnsureConfig(1)
	r.set(func() { r.up, r.value = true, "/run/old" })
	has(r.m.HookKeyFileApplied(ctx), "has not seen the new value")
	r.set(func() { r.pending = true })
	has(r.m.HookKeyFileApplied(ctx), "waits for its restart")
	r.set(func() { r.askErr = errors.New("no row") })
	has(r.m.HookKeyFileApplied(ctx), "no row")
	r.m.SetHookKeyFileReader(nil)
	has(r.m.HookKeyFileApplied(ctx), "no reader")
	r.set(func() { r.statErr = errors.New("boom") })
	has(r.m.HookKeyFileApplied(ctx), "whether it runs cannot be told")
}
