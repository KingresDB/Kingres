// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A standby is copied for minutes. The preload task of the control plane writes the new list on the server while the copy runs, and does not restart this
// standby (it is not in the catalog yet), so the list that the standby starts with must be the one that is current when the copy is over, not the one that was
// current when it began.

// duringCopy makes the fake pg_basebackup change the extra preload list of the server, as the preload task does in the middle of a copy.
func duringCopy(t *testing.T, m *Manager, fs *fakeServer, libs []string) {
	t.Helper()
	m.runner = func(ctx context.Context, prog string, args ...string) (string, error) {
		if prog == "pg_basebackup" {
			if err := m.SetExtraPreload(libs); err != nil {
				t.Fatal(err)
			}
		}
		return fs.run(ctx, prog, args...)
	}
}

func preloadLineOf(t *testing.T, m *Manager, id int) string {
	t.Helper()
	data, _ := m.DataDir(id)
	b, err := os.ReadFile(filepath.Join(data, "kingres-managed.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "shared_preload_libraries") {
			return l
		}
	}
	t.Fatalf("no shared_preload_libraries in\n%s", b)
	return ""
}

func TestStandbyCreatedDuringAPreloadChangeGetsTheNewList(t *testing.T) {
	fs := &fakeServer{}
	m := newFakeManager(t, fs)
	duringCopy(t, m, fs, []string{"pgaudit"})
	spec := StandbySpec{ID: 101, Settings: standbySettings(57001), Conninfo: "host=x", Slot: "s"}
	if err := m.InitStandby(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if l := preloadLineOf(t, m, 101); !strings.Contains(l, "pgaudit") {
		t.Fatalf("the list changed during the copy did not reach the standby: %s", l)
	}
	// without a change in between the list is the fixed one (the test is not satisfied by a list that always has the library)
	fs2 := &fakeServer{}
	m2 := newFakeManager(t, fs2)
	if err := m2.InitStandby(context.Background(), StandbySpec{ID: 101, Settings: standbySettings(57001), Conninfo: "host=x", Slot: "s"}); err != nil {
		t.Fatal(err)
	}
	if l := preloadLineOf(t, m2, 101); strings.Contains(l, "pgaudit") {
		t.Fatalf("a list without the library has it: %s", l)
	}
}

func TestStandbyRebuiltDuringAPreloadChangeGetsTheNewList(t *testing.T) {
	fs := &fakeServer{}
	m := newFakeManager(t, fs)
	id := newStandbyDir(t, m, 57002, false)
	duringCopy(t, m, fs, []string{"pgaudit"})
	if err := m.RebaseStandby(context.Background(), id, StandbySpec{ID: id, Settings: standbySettings(57002), Conninfo: "host=x", Slot: "s"}); err != nil {
		t.Fatal(err)
	}
	if l := preloadLineOf(t, m, id); !strings.Contains(l, "pgaudit") {
		t.Fatalf("the list changed during the copy did not reach the rebuilt standby: %s", l)
	}
}
