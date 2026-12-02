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

// A copy that was cut off has the directory of its instance with the marks, and no data directory at all (pg_basebackup removes its own target when it ends
// on SIGTERM, and a copy can be cut off before the first file). pg_ctl answers "not a database cluster directory" (exit 4) for such a directory, and the answer
// used to be read as "the instance cannot be asked", which refused the removal of the unfinished copy for ever: every create of the standby failed with
// not_a_standby and the record stayed in the state creating.
func TestAnUnfinishedCopyWithoutADataDirectoryIsThrownAway(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		run  func(a *Agent, e Entry) error
	}{
		{"remove", func(a *Agent, e Entry) error { return a.Remove(ctx, e) }},
		{"create again", func(a *Agent, e Entry) error { _, err := a.Create(ctx, e); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, m, e, data := fakeAgent(t)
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
			if err := os.RemoveAll(data); err != nil {
				t.Fatal(err)
			}
			if up, err := m.Running(ctx, id); err != nil || up {
				t.Errorf("Running of a directory without a data directory = %v, %v; want false, nil", up, err)
			}
			err := tc.run(a, e)
			if errors.Is(err, ErrNotProvedStandby) {
				t.Errorf("%v: an unfinished copy without a data directory is refused", err)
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
