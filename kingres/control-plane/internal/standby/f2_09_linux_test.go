// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package standby

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// A copy that was cut off has the directory of its instance with the marks, and a data directory that is missing or empty (pg_basebackup removes its own target when
// it ends on SIGTERM, and a copy can be cut off before the first file). pg_ctl answers "not a database cluster directory" (exit 4) for such a directory, and the
// answer used to be read as "the instance cannot be asked", which refused the removal of the unfinished copy for ever: every create of the standby failed with
// not_a_standby and the record stayed in the state creating. Only a directory that carries the positive mark of an unfinished copy is read so.
func TestAnUnfinishedCopyWithoutAUsableDataDirectoryIsThrownAway(t *testing.T) {
	ctx := context.Background()
	for _, data := range []string{"missing", "empty"} {
		for _, tc := range []struct {
			name string
			run  func(a *Agent, e Entry) error
		}{
			{"remove", func(a *Agent, e Entry) error { return a.Remove(ctx, e) }},
			{"create again", func(a *Agent, e Entry) error { _, err := a.Create(ctx, e); return err }},
		} {
			t.Run(data+"/"+tc.name, func(t *testing.T) {
				a, m, e, dataDir := fakeAgent(t)
				const id = 101
				dir, _ := m.Dir(id)
				if err := m.WriteRole(id, instance.Role{Group: 1, Role: instance.RoleStandby, Origin: instance.OriginCopy}); err != nil {
					t.Fatal(err)
				}
				if err := m.MarkCopyUnfinished(id); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(dir, metaFile)); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(dataDir); err != nil {
					t.Fatal(err)
				}
				if data == "empty" {
					if err := os.MkdirAll(dataDir, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				if up, err := m.RunningOrUnfinishedCopy(ctx, id); err != nil || up {
					t.Fatalf("RunningOrUnfinishedCopy of an unfinished copy with a %s data directory = %v, %v; want false, nil", data, up, err)
				}
				err := tc.run(a, e)
				if errors.Is(err, ErrNotProvedStandby) {
					t.Errorf("%v: an unfinished copy with a %s data directory is refused", err, data)
				}
				if err != nil {
					t.Log("the slot of the fake setup cannot be dropped or made:", err) // only the directory matters here
				}
				if tc.name == "remove" && m.Exists(id) {
					t.Fatal("the unfinished copy was not removed")
				}
			})
		}
	}
}

// Without the mark of an unfinished copy the answer of Running is unchanged: a missing or empty data directory is an error (an unmounted volume at the boot of a
// primary, the old primary of a failover), and the directory is not touched by the removal of a standby.
func TestAMissingOrEmptyDataDirectoryWithoutTheMarkStaysAnError(t *testing.T) {
	ctx := context.Background()
	for _, data := range []string{"missing", "empty"} {
		t.Run(data, func(t *testing.T) {
			a, m, e, dataDir := fakeAgent(t)
			const id = 101
			if err := m.WriteRole(id, instance.Role{Group: 1, Role: instance.RoleStandby, Origin: instance.OriginCopy}); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(dataDir); err != nil {
				t.Fatal(err)
			}
			if data == "empty" {
				if err := os.MkdirAll(dataDir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if up, err := m.Running(ctx, id); err == nil || up {
				t.Errorf("Running = %v, %v; want an error", up, err)
			}
			if up, err := m.RunningOrUnfinishedCopy(ctx, id); err == nil || up {
				t.Errorf("RunningOrUnfinishedCopy without the mark = %v, %v; want an error", up, err)
			}
			if err := a.Remove(ctx, e); !errors.Is(err, ErrNotProvedStandby) {
				t.Errorf("Remove without the mark = %v, want ErrNotProvedStandby", err)
			}
			if !m.Exists(id) {
				t.Fatal("the directory was deleted")
			}
		})
	}
}
