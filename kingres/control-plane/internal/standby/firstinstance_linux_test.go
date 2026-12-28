// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package standby

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// standbyInFirstInstance is the rig after a failover or a switchover: the old primary in directory 1 has been rebuilt
// and is the standby of group 1. The calls it took to get there are forgotten.
func standbyInFirstInstance(t *testing.T) *formerRig {
	t.Helper()
	r := newFormerRig(t)
	if _, err := r.a.rebuild(context.Background(), r.e, true, 3); err != nil {
		t.Fatal(err)
	}
	r.a.AskRecovery = func(context.Context, int) (bool, error) { return true, nil }
	if err := os.Remove(filepath.Join(r.root, "calls.log")); err != nil {
		t.Fatal(err)
	}
	r.drops = 0
	return r
}

// whole says whether directory 1 is a complete standby that runs.
func (r *formerRig) whole(t *testing.T) {
	t.Helper()
	if !r.m.Exists(1) || r.m.CopyUnfinished(1) {
		t.Fatalf("instance 1 exists %v, unfinished %v", r.m.Exists(1), r.m.CopyUnfinished(1))
	}
	data, _ := r.m.DataDir(1)
	for _, f := range []string{"standby.signal", "postmaster.pid"} {
		if _, err := os.Stat(filepath.Join(data, f)); err != nil {
			t.Errorf("no %s", f)
		}
	}
	if r.m.Exists(instance.StandbyDirID(1)) {
		t.Error("a second directory was made for the standby")
	}
	if m, err := r.a.metaOf(1); err != nil || m.ID != r.e.ID {
		t.Errorf("record of the standby: %+v %v", m, err)
	}
}

// A standby that lost its slot (diverged=false) and is in the first instance of the server is copied where it is:
// removed, it could never be made again.
func TestAStandbyInTheFirstInstanceThatFellBehindIsCopiedInPlace(t *testing.T) {
	r := standbyInFirstInstance(t)
	r.e.Generation = 2
	res, err := r.a.rebuild(context.Background(), r.e, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.InstanceID != 1 || res.OldPrimary != nil {
		t.Errorf("answer %+v", res)
	}
	c := r.calls()
	if !strings.Contains(c, "pg_basebackup") || strings.Contains(c, "pg_rewind") {
		t.Errorf("calls:\n%s", c)
	}
	if r.drops != 1 {
		t.Errorf("the lost slot was dropped %d times", r.drops)
	}
	r.whole(t)
}

// A copy that fails (no space, the primary gone) or is cut off leaves the instance, and the next call finishes it,
// whether it is the rebuild again or the create with which the leader resumes.
func TestACutOffCopyOfTheFirstInstanceIsFinishedByTheNextCall(t *testing.T) {
	ctx := context.Background()
	for name, again := range map[string]func(r *formerRig) error{
		"rebuild": func(r *formerRig) error { _, err := r.a.rebuild(ctx, r.e, false, 0); return err },
		"create":  func(r *formerRig) error { _, err := r.a.Create(ctx, r.e); return err },
		"create without the directory in the entry": func(r *formerRig) error {
			e := r.e
			e.InstanceID = 0
			_, err := r.a.Create(ctx, e)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := standbyInFirstInstance(t)
			r.e.Generation = 2
			writeRoot(t, r, "fail-basebackup", "")
			for range 2 {
				if _, err := r.a.rebuild(ctx, r.e, false, 0); err == nil || !strings.Contains(err.Error(), "No space") {
					t.Fatalf("the failing copy: %v", err)
				}
				if !r.m.Exists(1) || !r.m.CopyUnfinished(1) {
					t.Fatalf("instance 1 exists %v, unfinished %v", r.m.Exists(1), r.m.CopyUnfinished(1))
				}
			}
			if err := os.Remove(filepath.Join(r.root, "fail-basebackup")); err != nil {
				t.Fatal(err)
			}
			if err := again(r); err != nil {
				t.Fatal(err)
			}
			r.whole(t)
		})
	}
}

// A standby that the list no longer names is released from the first instance, not deleted with it.
func TestRemovingTheStandbyOfTheFirstInstanceKeepsTheInstance(t *testing.T) {
	r := standbyInFirstInstance(t)
	if err := r.a.Remove(context.Background(), r.e); err != nil {
		t.Fatal(err)
	}
	if !r.m.Exists(1) {
		t.Fatal("instance 1 was deleted")
	}
	data, _ := r.m.DataDir(1)
	if _, err := os.Stat(filepath.Join(data, "standby.signal")); err != nil {
		t.Error("the data are gone")
	}
	if _, err := r.a.metaOf(1); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the record of the standby is still there: %v", err)
	}
	s, err := r.m.Settings(1)
	if err != nil || s.Extra["primary_conninfo"] != "" {
		t.Errorf("settings %+v %v", s.Extra, err)
	}
	// The group gets a standby on this server again: the first instance is copied in place.
	r.e.InstanceID = 1
	if _, err := r.a.Create(context.Background(), r.e); err != nil {
		t.Fatal(err)
	}
	r.whole(t)
}

// A server that lost its first instance (possible up to 0.5.6) is told the way out, and no other standby of it is
// deleted on the way to a refusal.
func TestWithoutItsFirstInstanceAServerDeletesNothing(t *testing.T) {
	ctx := context.Background()
	r := standbyInFirstInstance(t)
	id := instance.StandbyDirID(2)
	other := Entry{ID: 20, Group: 2, Server: "s1", PrimaryServer: "s3", PrimaryPort: 5434, Generation: 1, InstanceID: id}
	dir, _ := r.m.Dir(id)
	data, _ := r.m.DataDir(id)
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	mk, err := os.ReadFile(filepath.Join(r.root, "instances", "1", instance.MarkerName))
	if err != nil {
		t.Fatal(err)
	}
	writeRoot(t, r, filepath.Join("instances", filepath.Base(dir), instance.MarkerName), strings.Replace(string(mk), `"nodeId":1`, `"nodeId":102`, 1))
	if err := r.m.WriteRole(id, instance.Role{Group: 2, Role: instance.RoleStandby, Origin: instance.OriginCopy}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "standby.signal"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.a.writeMeta(id, other); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Remove(ctx, 1); err != nil {
		t.Fatal(err)
	}
	other.Generation = 2
	for name, call := range map[string]func() error{
		"rebuild of another standby":   func() error { _, err := r.a.rebuild(ctx, other, false, 0); return err },
		"rebuild of the lost instance": func() error { _, err := r.a.rebuild(ctx, r.e, false, 0); return err },
		"create":                       func() error { _, err := r.a.Create(ctx, r.e); return err },
	} {
		if err := call(); !errors.Is(err, ErrNoFirstInstance) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !r.m.Exists(id) {
		t.Error("the other standby was deleted")
	}
}
