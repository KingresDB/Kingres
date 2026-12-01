// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// lockRig is a manager over a directory with one instance (id 1) that has recorded settings; the PostgreSQL programs are not needed.
func lockRig(t *testing.T) (*Manager, string, string) {
	t.Helper()
	bin := t.TempDir()
	for _, e := range []string{"initdb", "pg_ctl", "initdb.exe", "pg_ctl.exe"} {
		if err := os.WriteFile(filepath.Join(bin, e), []byte("x"), 0o755); err != nil { //nolint:gosec // a test stand-in
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	m, err := New(Options{Root: root, BinDir: bin, AllowRoot: true})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "1")
	if err := os.MkdirAll(filepath.Join(dir, "pgdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	mk, _ := json.Marshal(Marker{NodeID: 1, Port: 5555, CreatedAt: time.Now(), Magic: markerMagic})
	if err := os.WriteFile(filepath.Join(dir, MarkerName), mk, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.WriteManaged(1, ManagedSettings{Port: 5555, Extra: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	return m, root, bin
}

// Many writers, on two managers over the same directory, each add a key of their own with Modify while WriteManaged runs beside them: no key is lost.
func TestConcurrentModifyKeepsEveryWritersChange(t *testing.T) {
	m, root, bin := lockRig(t)
	m2, err := New(Options{Root: root, BinDir: bin, AllowRoot: true})
	if err != nil {
		t.Fatal(err)
	}
	const n = 12
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		for _, w := range []string{"a", "b"} {
			wg.Add(1)
			mm := m
			if i%2 == 0 {
				mm = m2
			}
			go func(k string, mm *Manager) {
				defer wg.Done()
				if err := mm.Modify(1, func(s *ManagedSettings) error {
					c := map[string]string{}
					for a, b := range s.Extra {
						c[a] = b
					}
					c[k] = "1"
					s.Extra = c
					return nil
				}); err != nil {
					t.Error(err)
				}
			}(fmt.Sprintf("%s%d", w, i), mm)
		}
	}
	// WriteManaged of an unchanged copy racing with the writers above would drop keys without the lock only if it ran unlocked; it takes the lock like they do.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 6; i++ {
			if err := m.Modify(1, func(*ManagedSettings) error { return nil }); err != nil {
				t.Error(err)
			}
		}
	}()
	wg.Wait()
	s, err := m.Settings(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Extra) != 2*n {
		t.Fatalf("a change was lost: %d keys of %d", len(s.Extra), 2*n)
	}
}

// A manager made with a relative root and one made with the absolute root of the same directory share one lock.
func TestTheLockIsKeyedByTheAbsoluteDataDirectory(t *testing.T) {
	m, root, bin := lockRig(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, root)
	if err != nil {
		t.Skip("no relative path to the test directory")
	}
	m3, err := New(Options{Root: rel, BinDir: bin, AllowRoot: true})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := m3.DataDir(1)
	b, _ := m.DataDir(1)
	if a != b {
		t.Fatalf("the lock keys differ: %s and %s", a, b)
	}
}

// ModifyOrCreate starts from the base when no settings are recorded and from the record when there is one.
func TestModifyOrCreateStartsFromTheBaseOnlyWithoutARecord(t *testing.T) {
	m, _, _ := lockRig(t)
	dir, _ := m.Dir(1)
	base := ManagedSettings{Port: 6000, ClusterName: "fromBase"}
	if err := m.ModifyOrCreate(1, base, func(s *ManagedSettings) error { s.ListenAddresses = "x"; return nil }); err != nil {
		t.Fatal(err)
	}
	s, _ := m.Settings(1)
	if s.Port != 5555 || s.ClusterName == "fromBase" || s.ListenAddresses != "x" {
		t.Fatalf("a recorded instance started from the base: %+v", s)
	}
	if err := os.Remove(filepath.Join(dir, SettingsFile)); err != nil {
		t.Fatal(err)
	}
	if err := m.Modify(1, func(*ManagedSettings) error { return nil }); !os.IsNotExist(err) {
		t.Fatalf("Modify without a record: %v", err)
	}
	if err := m.ModifyOrCreate(1, base, func(s *ManagedSettings) error { s.ListenAddresses = "y"; return nil }); err != nil {
		t.Fatal(err)
	}
	s, err := m.Settings(1)
	if err != nil || s.ClusterName != "fromBase" || s.ListenAddresses != "y" {
		t.Fatalf("without a record: %+v, %v", s, err)
	}
}
