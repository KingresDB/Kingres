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
	if !keyFileApplied(data) {
		t.Error("an instance that is not running counts as applied")
	}
	start := time.Now().Add(-time.Hour).Truncate(time.Second)
	_ = os.WriteFile(filepath.Join(data, "postmaster.pid"), []byte(fmt.Sprintf("4242\n%s\n%d\n", data, start.Unix())), 0o600)
	conf := filepath.Join(data, "kingres-managed.conf")
	if keyFileApplied(data) {
		t.Error("no managed file: not applied")
	}
	_ = os.WriteFile(conf, []byte("port = 5432\n"), 0o600)
	if keyFileApplied(data) {
		t.Error("a managed file without the setting: not applied")
	}
	_ = os.WriteFile(conf, []byte("kingres_ldap_password.key_file = '/k'\n"), 0o600)
	_ = os.Chtimes(conf, start.Add(time.Minute), start.Add(time.Minute))
	if keyFileApplied(data) {
		t.Error("written after the postmaster started: not applied")
	}
	_ = os.Chtimes(conf, start.Add(-time.Minute), start.Add(-time.Minute))
	if !keyFileApplied(data) {
		t.Error("written before the postmaster started: applied")
	}
}
