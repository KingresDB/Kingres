// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A directory of a standby that is being copied: the marker is there, the data directory (or the managed configuration in it) is not.
func newCopyDir(t *testing.T, m *Manager, id, port int, withData bool) {
	t.Helper()
	dir, _ := m.Dir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if withData {
		if err := os.MkdirAll(filepath.Join(dir, "pgdata"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mk, _ := json.Marshal(Marker{NodeID: id, Port: port, CreatedAt: time.Now().UTC(), Magic: markerMagic})
	if err := os.WriteFile(filepath.Join(dir, MarkerName), mk, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The write of the preload list met an instance directory without its managed configuration (a standby whose copy had begun) and failed with "no such file":
// the task ended retryable:false although nothing had been changed for good. Such an instance is skipped; the others are written.
func TestEnsureAllConfigsSkipsACopyInProgress(t *testing.T) {
	fs := &fakeServer{}
	m := newFakeManager(t, fs)
	ready := newStandbyDir(t, m, 57010, false) // 101: a complete standby with its managed configuration
	newCopyDir(t, m, 102, 57011, false)        // no data directory yet
	newCopyDir(t, m, 103, 57012, true)         // a data directory, no managed configuration yet, and the mark of an unfinished copy
	if d, _ := m.Dir(103); true {
		if err := os.WriteFile(filepath.Join(d, CopyUnfinishedMarker), []byte("started"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.SetExtraPreload([]string{"pgaudit"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{102, 103} {
		if !m.CopyInProgress(id) {
			t.Errorf("instance %d is a copy in progress", id)
		}
		if _, present, err := m.ManagedPreload(id); err != nil || present {
			t.Errorf("instance %d has no managed configuration: present=%v err=%v", id, present, err)
		}
	}
	if m.CopyInProgress(ready) {
		t.Fatal("a complete standby is not a copy in progress")
	}
	if err := m.EnsureAllConfigs(); err != nil {
		t.Fatalf("a copy in progress must not fail the write: %v", err)
	}
	libs, present, err := m.ManagedPreload(ready)
	if err != nil || !present || !containsStr(libs, "pgaudit") {
		t.Fatalf("the complete instance was written: %v %v %v", libs, present, err)
	}
	// After the copy the configuration is there and the next write reaches it.
	if err := m.WriteManaged(103, standbySettings(57012)); err != nil {
		t.Fatal(err)
	}
	if d, _ := m.Dir(103); true {
		_ = os.Remove(filepath.Join(d, CopyUnfinishedMarker)) // the copy ended: the mark goes last
	}
	if m.CopyInProgress(103) {
		t.Fatal("103 has its configuration now")
	}
	if err := m.EnsureAllConfigs(); err != nil {
		t.Fatal(err)
	}
	if libs, _, _ := m.ManagedPreload(103); !containsStr(libs, "pgaudit") {
		t.Fatalf("the instance that was copied has the list after the next write: %v", libs)
	}
}

func containsStr(l []string, x string) bool {
	for _, y := range l {
		if y == x {
			return true
		}
	}
	return false
}

// A data directory without its managed configuration and without the mark of an unfinished copy is damaged, not a copy: it is not skipped, the write fails at once
// (as it did before the copies were told apart), and it is not waited for.
func TestAStandbyWithoutItsConfigurationAndWithoutTheMarkIsNotACopy(t *testing.T) {
	fs := &fakeServer{}
	m := newFakeManager(t, fs)
	newCopyDir(t, m, 104, 57013, true)
	if m.CopyInProgress(104) {
		t.Fatal("a data directory without the mark is not a copy in progress")
	}
	if err := m.SetExtraPreload([]string{"pgaudit"}); err != nil {
		t.Fatal(err)
	}
	if err := m.EnsureAllConfigs(); err == nil {
		t.Fatal("the write passed over a damaged instance")
	}
}
