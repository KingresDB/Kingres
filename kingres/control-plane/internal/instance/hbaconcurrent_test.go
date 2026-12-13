// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func ruleFor(addr string) []HBARule {
	return []HBARule{{Type: "hostssl", Databases: []string{"all"}, Users: []string{"all"}, Address: addr, Method: "scram-sha-256"}}
}

// seedRules gives instance 1 a trust, and the rules rendered from it.
func seedRules(t *testing.T, m *Manager, trust NodeTrust) string {
	t.Helper()
	data, err := m.DataDir(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetTrust(1, trust); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteHBA(1, ruleFor("192.0.2.0/24"), false); err != nil {
		t.Fatal(err)
	}
	return data
}

func readText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// blocked starts f and reports whether it is still running after a short wait.
func blocked(f func()) (stillRunning bool, wait func()) {
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
		return false, func() {}
	case <-time.After(150 * time.Millisecond):
		return true, func() { <-done }
	}
}

// The writers of pg_hba.conf run at the same time in kingresd (a pushed set of rules, the switch-on of backup, the hold of a switchover, the refresh of the addresses of the
// peers, the check of the build, the copy of the rules to a standby). They shared one temporary file name, and the removal of stale temporary files took the file of a writer
// away between its creation and its rename ("rename pg_hba.conf.tmp: no such file or directory" in the switch-on of backup on a standby). None of them may fail, and no
// temporary file may stay.
func TestTheWritersOfTheAccessRulesRunAtTheSameTimeWithoutLosingTheirTemporaryFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("kingresd does not run on Windows, and there a file that was just created or renamed is held for a moment by the system (scanner, indexer), so the removal of the temporary file fails at random")
	}
	m := buildRig(t, BuildOptions{}, 1, 101)
	data := seedRules(t, m, trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}}))
	dst, _ := m.DataDir(101)
	hba := filepath.Join(data, "pg_hba.conf")
	var wg sync.WaitGroup
	errs := make(chan error, 4000)
	run := func(n int, f func(i int) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n; i++ {
				if err := f(i); err != nil {
					errs <- err
				}
			}
		}()
	}
	ctx := context.Background()
	run(150, func(int) error { removeStaleHBATemps(data); return nil })
	run(100, func(int) error { return m.SetBackupAccess(1, true) })
	run(100, func(int) error { return m.SetBackupAccess(1, false) })
	run(60, func(int) error { return m.Quiesce(ctx, 1) })
	run(60, func(int) error { return m.Unquiesce(ctx, 1) })
	run(80, func(i int) error { return m.WriteHBA(1, ruleFor("192.0.2.0/24"), i%2 == 0) })
	run(80, func(i int) error {
		_, err := m.ReplaceNodeTrust(1, trustOf(map[string][]string{"a.svc": {"10.0.1." + string(rune('1'+i%8)) + "/32"}}))
		return err
	})
	run(80, func(int) error { return m.WriteIdent(101, "kingres", []string{"app"}) })
	run(80, func(int) error { _, err := m.SyncAccess(ctx, 1, 101, "kingres"); return err })
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("a writer of the access rules failed: %v", err)
	}
	for _, d := range []string{data, dst} {
		for _, n := range []string{"pg_hba.conf.tmp", hbaBackupName + ".tmp", "pg_ident.conf.tmp"} {
			if _, err := os.Stat(filepath.Join(d, n)); err == nil {
				t.Errorf("the temporary file %s stayed in %s", n, d)
			}
		}
	}
	if _, err := os.Stat(hba); err != nil {
		t.Errorf("pg_hba.conf is gone: %v", err)
	}
}

// The hold of a switchover must stay in force while other writers change the rules, and the last change must be in the rules that Unquiesce puts back.
func TestAHoldSurvivesTheOtherWritersAndTheLastChangeIsPutBack(t *testing.T) {
	m := buildRig(t, BuildOptions{}, 1)
	data := seedRules(t, m, trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}}))
	ctx := context.Background()
	if err := m.Quiesce(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 1000)
	run := func(n int, f func(i int) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n; i++ {
				if err := f(i); err != nil {
					errs <- err
				}
			}
		}()
	}
	run(60, func(i int) error { return m.WriteHBA(1, ruleFor("192.0.2.0/24"), i%2 == 0) })
	run(60, func(i int) error { return m.SetBackupAccess(1, i%2 == 0) })
	run(60, func(i int) error {
		_, err := m.ReplaceNodeTrust(1, trustOf(map[string][]string{"a.svc": {"10.0.2." + string(rune('1'+i%8)) + "/32"}}))
		return err
	})
	run(60, func(int) error { return m.Quiesce(ctx, 1) }) // idempotent: it must not take the held rules for the real ones
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("a writer failed: %v", err)
	}
	if !m.Quiesced(1) {
		t.Fatal("the hold was lifted by a writer that is not Unquiesce")
	}
	held := readText(t, filepath.Join(data, "pg_hba.conf"))
	if !strings.HasPrefix(held, "# Held by kingresd") || strings.Contains(held, "192.0.2.0/24") {
		t.Fatalf("pg_hba.conf is not the hold any more:\n%s", held)
	}
	// the last changes, made one after the other while the hold is in force
	if err := m.WriteHBA(1, ruleFor("198.51.100.0/24"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ReplaceNodeTrust(1, trustOf(map[string][]string{"a.svc": {"10.9.9.9/32"}})); err != nil {
		t.Fatal(err)
	}
	if held := readText(t, filepath.Join(data, "pg_hba.conf")); !strings.HasPrefix(held, "# Held by kingresd") || strings.Contains(held, "198.51.100.0/24") {
		t.Fatalf("a rule written behind the hold came out in force:\n%s", held)
	}
	if err := m.Unquiesce(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if m.Quiesced(1) {
		t.Fatal("the hold stayed after Unquiesce")
	}
	got := readText(t, filepath.Join(data, "pg_hba.conf"))
	if !strings.Contains(got, "198.51.100.0/24") || !strings.Contains(got, "10.9.9.9/32") || strings.Contains(got, "10.0.2.") {
		t.Fatalf("the last changes are not in the rules put back:\n%s", got)
	}
}

// ReplaceNodeTrust, WriteHBA and WriteIdent hold the lock of the rules over their whole read, change and write: with the lock held by someone else none of them may
// finish, and the one that renders from the trust must read the trust only after it has the lock.
func TestTrustAndIdentWritersWaitForTheLockOfTheRules(t *testing.T) {
	m := buildRig(t, BuildOptions{}, 1)
	data := seedRules(t, m, trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}}))
	next := trustOf(map[string][]string{"a.svc": {"10.0.0.7/32"}})
	before := readText(t, filepath.Join(data, "pg_hba.conf"))

	unlock := hbaLock(data)
	running, wait := blocked(func() {
		if _, err := m.ReplaceNodeTrust(1, next); err != nil {
			t.Error(err)
		}
	})
	if !running {
		t.Error("ReplaceNodeTrust finished while another writer held the lock of the rules")
	}
	identRunning, identWait := blocked(func() {
		if err := m.WriteIdent(1, "kingres", []string{"app"}); err != nil {
			t.Error(err)
		}
	})
	if !identRunning {
		t.Error("WriteIdent finished while another writer held the lock of the rules")
	}
	if got := readText(t, filepath.Join(data, "pg_hba.conf")); got != before {
		t.Errorf("pg_hba.conf was written while the lock was held elsewhere:\n%s", got)
	}
	unlock()
	wait()
	identWait()
	if got := readText(t, filepath.Join(data, "pg_hba.conf")); !strings.Contains(got, "10.0.0.7/32") {
		t.Errorf("the new trust is not in the rules:\n%s", got)
	}
}

// WriteHBA reads the trust under the lock: a change of the trust that commits while it waits for the lock must be in the rules it writes.
func TestWriteHBAReadsTheTrustAfterItHasTheLock(t *testing.T) {
	m := buildRig(t, BuildOptions{}, 1)
	data := seedRules(t, m, trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}}))
	unlock := hbaLock(data)
	running, wait := blocked(func() {
		if err := m.WriteHBA(1, ruleFor("192.0.2.0/24"), false); err != nil {
			t.Error(err)
		}
	})
	if !running {
		t.Error("WriteHBA finished while another writer held the lock of the rules")
	}
	// the change that a ReplaceNodeTrust commits while WriteHBA waits
	if err := m.SetTrust(1, trustOf(map[string][]string{"a.svc": {"10.0.0.7/32"}})); err != nil {
		t.Fatal(err)
	}
	unlock()
	wait()
	got := readText(t, filepath.Join(data, "pg_hba.conf"))
	if !strings.Contains(got, "10.0.0.7/32") || strings.Contains(got, "10.0.0.1/32") {
		t.Errorf("WriteHBA wrote the node rules of the trust it read before the lock:\n%s", got)
	}
}

// WriteIdent reads the trust under the lock too.
func TestWriteIdentReadsTheTrustAfterItHasTheLock(t *testing.T) {
	m := buildRig(t, BuildOptions{}, 1)
	data := seedRules(t, m, trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}}))
	unlock := hbaLock(data)
	running, wait := blocked(func() {
		if err := m.WriteIdent(1, "kingres", []string{"app"}); err != nil {
			t.Error(err)
		}
	})
	if !running {
		t.Error("WriteIdent finished while another writer held the lock of the rules")
	}
	if err := m.SetTrust(1, trustOf(map[string][]string{"b.svc": {"10.0.0.7/32"}})); err != nil {
		t.Fatal(err)
	}
	unlock()
	wait()
	got := readText(t, filepath.Join(data, "pg_ident.conf"))
	if !strings.Contains(got, "b.svc") || strings.Contains(got, "a.svc") {
		t.Errorf("WriteIdent wrote the mapping of the trust it read before the lock:\n%s", got)
	}
}

// WriteHBAKeepingNetwork (the apply of the transfer rules) writes the network rules that the last WriteHBA of the instance wrote, read inside the lock of the rules: a change of
// the network rules that is written while another writer holds the lock is seen by the writer that waits, so it never writes the older rules that its caller had read.
func TestWriteHBAKeepingNetworkUsesTheRecordedRulesInsideTheLock(t *testing.T) {
	m := buildRig(t, BuildOptions{}, 1)
	data := seedRules(t, m, trustOf(map[string][]string{"a.svc": {"10.0.0.1/32"}}))
	stale := ruleFor("192.0.2.0/24") // what the caller read before the change below
	unlock := hbaLock(data)
	running, wait := blocked(func() {
		if err := m.WriteHBAKeepingNetwork(1, stale, false); err != nil {
			t.Error(err)
		}
	})
	if !running {
		unlock()
		t.Fatal("WriteHBAKeepingNetwork finished while the lock of the rules was held")
	}
	// the change that the holder of the lock makes meanwhile: a new set of network rules is written (and recorded) by WriteHBA
	dir, err := m.Dir(1)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(networkRecord{Rules: ruleFor("198.51.100.0/24")})
	if err := os.WriteFile(filepath.Join(dir, NetworkFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	unlock()
	wait()
	got := readText(t, filepath.Join(data, "pg_hba.conf"))
	if !strings.Contains(got, "198.51.100.0/24") || strings.Contains(got, "192.0.2.0/24") {
		t.Fatalf("the rules written are not the ones recorded when the lock was got:\n%s", got)
	}
	// WriteHBA records what it writes; an instance with no record takes the fallback and does not record it
	if err := m.WriteHBA(1, ruleFor("203.0.113.0/24"), false); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteHBAKeepingNetwork(1, stale, false); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(data, "pg_hba.conf")); !strings.Contains(got, "203.0.113.0/24") || strings.Contains(got, "192.0.2.0/24") {
		t.Fatalf("the recorded rules were not kept:\n%s", got)
	}
	if err := os.Remove(filepath.Join(dir, NetworkFile)); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteHBAKeepingNetwork(1, stale, false); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(data, "pg_hba.conf")); !strings.Contains(got, "192.0.2.0/24") {
		t.Fatalf("without a record the fallback must be written:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, NetworkFile)); err == nil {
		t.Fatal("the fallback was recorded")
	}
}
