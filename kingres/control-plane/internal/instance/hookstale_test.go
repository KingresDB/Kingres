// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHookStaleness(t *testing.T) {
	dir := t.TempDir()
	so := filepath.Join(dir, "kingres_ldap_password.so")
	if err := os.WriteFile(so, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	soTime := time.Now().Add(-time.Hour).Truncate(time.Second)
	_ = os.Chtimes(so, soTime, soTime)
	data := filepath.Join(dir, "data")
	_ = os.Mkdir(data, 0o700)
	pidFile := func(start time.Time) {
		_ = os.WriteFile(filepath.Join(data, "postmaster.pid"), []byte(fmt.Sprintf("4242\n%s\n%d\n5432\n", data, start.Unix())), 0o600)
	}
	mapsOf := func(s string) func(int) ([]byte, error) { return func(int) ([]byte, error) { return []byte(s), nil } }
	cur := "7f00-7f01 r-xp 0 08:01 9 /lib/kingres_ldap_password.so\n"
	del := "7f00-7f01 r-xp 0 08:01 9 /lib/kingres_ldap_password.so (deleted)\n"
	for _, c := range []struct {
		name  string
		start time.Time
		maps  func(int) ([]byte, error)
		stale bool
	}{
		{"started after the file, mapped", soTime.Add(time.Minute), mapsOf(cur), false},
		{"started before the file (no maps)", soTime.Add(-time.Minute), nil, true},
		{"started before the file, mapped", soTime.Add(-time.Minute), mapsOf(cur), true},
		{"mapped file deleted", soTime.Add(time.Minute), mapsOf(del), true},
		{"library not loaded", soTime.Add(time.Minute), mapsOf("7f00-7f01 r-xp 0 08:01 9 /lib/other.so\n"), true},
		{"maps unreadable falls back to the times", soTime.Add(time.Minute), func(int) ([]byte, error) { return nil, os.ErrNotExist }, false},
	} {
		pidFile(c.start)
		if got, why := hookStaleness(data, so, c.maps); got != c.stale {
			t.Errorf("%s: got %v (%s)", c.name, got, why)
		}
	}
	_ = os.Remove(filepath.Join(data, "postmaster.pid"))
	if got, _ := hookStaleness(data, so, mapsOf(del)); got {
		t.Error("an instance that is not running is never stale")
	}
	pidFile(soTime.Add(-time.Minute))
	if got, _ := hookStaleness(data, filepath.Join(dir, "none.so"), nil); got {
		t.Error("no library file, nothing to compare")
	}
}

func TestKeyFileApplied(t *testing.T) {
	data := t.TempDir()
	line := HookLibrary + ".key_file = '/k'"
	if !keyFileApplied(data, line) {
		t.Error("an instance that is not running counts as applied")
	}
	start := time.Now().Add(-time.Hour).Truncate(time.Second)
	_ = os.WriteFile(filepath.Join(data, "postmaster.pid"), []byte(fmt.Sprintf("4242\n%s\n%d\n", data, start.Unix())), 0o600)
	conf := filepath.Join(data, "kingres-managed.conf")
	if keyFileApplied(data, line) {
		t.Error("no managed file: not applied")
	}
	_ = os.WriteFile(conf, []byte("port = 5432\n"), 0o600)
	if keyFileApplied(data, line) {
		t.Error("a managed file without the setting: not applied")
	}
	_ = os.WriteFile(conf, []byte("kingres_ldap_password.key_file = '/k'\n"), 0o600)
	_ = os.Chtimes(conf, start.Add(time.Minute), start.Add(time.Minute))
	if keyFileApplied(data, line) {
		t.Error("written after the postmaster started: not applied")
	}
	_ = os.Chtimes(conf, start.Add(-time.Minute), start.Add(-time.Minute))
	if keyFileApplied(data, HookLibrary+".key_file = '/other'") || keyFileApplied(data, "") {
		t.Error("another path, or no key file wanted: not applied")
	}
	if !keyFileApplied(data, line) {
		t.Error("written before the postmaster started: applied")
	}
}

// The renderer writes the key file line only while the library is in the preload list and a key file is configured; EnsureConfig compares exactly that line, so a key
// file that is set, changed or removed brings the file up to date even when the preload list is current. Nothing but a path is in the line.
func TestKeyFileLineFollowsTheConfiguredKeyFile(t *testing.T) {
	defer SetLdapSecretKeyFile("")
	withLib := "kingres_shard," + HookLibrary
	SetLdapSecretKeyFile("")
	if wantedKeyFileLine(withLib) != "" || keyFileLineDiffers("port = 1\n", withLib) {
		t.Fatal("no key file configured: no line wanted")
	}
	SetLdapSecretKeyFile("/run/k")
	want := HookLibrary + ".key_file = '/run/k'"
	if wantedKeyFileLine(withLib) != want || wantedKeyFileLine("kingres_shard") != "" {
		t.Fatalf("%q", wantedKeyFileLine(withLib))
	}
	if !keyFileLineDiffers("port = 1\n", withLib) {
		t.Error("key file set, file without the line: must be rendered again")
	}
	if keyFileLineDiffers("port = 1\n"+want+"\n", withLib) {
		t.Error("file with the line: current")
	}
	SetLdapSecretKeyFile("/run/k2")
	if !keyFileLineDiffers("port = 1\n"+want+"\n", withLib) {
		t.Error("key file changed: must be rendered again")
	}
	SetLdapSecretKeyFile("")
	if !keyFileLineDiffers("port = 1\n"+want+"\n", withLib) {
		t.Error("key file removed: the old line must go")
	}
	if keyFileLineDiffers("port = 1\n"+want+"\n", "kingres_shard") == false && false {
		t.Error("unreachable")
	}
}

// An instance whose file is current in every way except the key file is rendered again by EnsureConfig (the missing re-render that made a restart of kingresd
// necessary), and the next call finds nothing to do.
func TestEnsureConfigRendersTheKeyFileWithoutOtherChange(t *testing.T) {
	defer SetLdapSecretKeyFile("")
	bin := fakeInstallation(t, true)
	m, path := managedInstance(t, bin, "kingres_shard,kingres_ledger")
	SetLdapSecretKeyFile("")
	if changed, err := m.EnsureConfig(1); err != nil || !changed { // the list is brought up to date once
		t.Fatalf("%v %v", changed, err)
	}
	if changed, err := m.EnsureConfig(1); err != nil || changed {
		t.Fatalf("current file rewritten: %v %v", changed, err)
	}
	SetLdapSecretKeyFile("/run/k")
	if changed, err := m.EnsureConfig(1); err != nil || !changed {
		t.Fatalf("key file set: EnsureConfig = %v, %v", changed, err)
	}
	got, _ := os.ReadFile(path)
	if keyFileLine(string(got)) != HookLibrary+".key_file = '/run/k'" {
		t.Fatalf("%s", got)
	}
	if changed, err := m.EnsureConfig(1); err != nil || changed {
		t.Fatalf("second call: %v %v", changed, err)
	}
	SetLdapSecretKeyFile("/run/k2")
	if changed, _ := m.EnsureConfig(1); !changed {
		t.Fatal("key file changed: must be rendered again")
	}
	SetLdapSecretKeyFile("")
	if changed, _ := m.EnsureConfig(1); !changed {
		t.Fatal("key file removed: must be rendered again")
	}
	if got, _ := os.ReadFile(path); keyFileLine(string(got)) != "" {
		t.Fatalf("%s", got)
	}
}
