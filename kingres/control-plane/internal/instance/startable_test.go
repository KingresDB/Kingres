// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Issue 120: an interrupted rebuild of an old primary leaves a directory whose role file says standby, with the mark of an unfinished copy and no
// standby.signal. No lease and no start gate looks at it (it is a standby), and pg_ctl would bring it up as a writable primary on the old history.
func TestADirectoryThatWouldStartAsAPrimaryByMistakeIsNotStartable(t *testing.T) {
	standby := Role{Group: 0, Role: RoleStandby, Origin: OriginCopy, Term: 1}
	primary := Role{Group: 0, Role: RolePrimary, Origin: OriginOwn}
	for _, c := range []struct {
		name   string
		role   Role
		marked bool
		files  []string
		ok     bool
	}{
		{"interrupted rebuild of an old primary", standby, true, nil, false},
		{"unfinished copy that has its standby.signal", standby, true, []string{"standby.signal"}, false},
		{"standby without standby.signal", standby, false, nil, false},
		{"complete standby", standby, false, []string{"standby.signal"}, true},
		{"standby in recovery for a restore", standby, false, []string{"recovery.signal"}, true},
		{"primary", primary, false, nil, true},
		{"primary with an unfinished mark", primary, true, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newTestManager(t)
			data, err := m.DataDir(1)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(data, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, f := range c.files {
				writeFile(t, filepath.Join(data, f), "")
			}
			if err := m.WriteRole(1, c.role); err != nil {
				t.Fatal(err)
			}
			if c.marked {
				if err := m.MarkCopyUnfinished(1); err != nil {
					t.Fatal(err)
				}
			}
			err = m.startableData(1)
			if c.ok != (err == nil) {
				t.Fatalf("startable = %v, want %v", err, c.ok)
			}
			if err != nil && !errors.Is(err, ErrLeaseRequired) {
				t.Fatalf("the refusal must hold the instance back like the lease does: %v", err)
			}
		})
	}
}

// The start itself refuses, so that no caller (the start of kingresd, an operator, the supervisor) can bring the directory up.
func TestStartRefusesAnInterruptedRebuild(t *testing.T) {
	fs := &fakeServer{}
	m := newFakeManager(t, fs)
	id := newStandbyDir(t, m, 5440, false)
	data, _ := m.DataDir(id)
	_ = os.Remove(filepath.Join(data, "standby.signal"))
	if err := m.WriteRole(id, Role{Group: 1, Role: RoleStandby, Origin: OriginCopy, Term: 1}); err != nil {
		t.Fatal(err)
	}
	if err := m.MarkCopyUnfinished(id); err != nil {
		t.Fatal(err)
	}
	if err := m.Start(context.Background(), id); !errors.Is(err, ErrLeaseRequired) {
		t.Fatalf("Start = %v, want a refusal", err)
	}
	for _, e := range fs.events {
		if e == "start" {
			t.Fatal("pg_ctl start was run")
		}
	}
}
