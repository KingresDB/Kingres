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

// A standby that the list no longer names stays as it is in the first instance, also with a cut off copy: the removal
// succeeds, so that the task of the other groups goes on, and nothing of the instance changes.
func TestRemovingTheStandbyOfTheFirstInstanceKeepsTheInstance(t *testing.T) {
	for name, cut := range map[string]bool{"complete": false, "cut off": true} {
		t.Run(name, func(t *testing.T) {
			r := standbyInFirstInstance(t)
			if cut {
				writeRoot(t, r, "fail-basebackup", "")
				r.e.Generation = 2
				if _, err := r.a.rebuild(context.Background(), r.e, false, 0); err == nil {
					t.Fatal("the failing copy succeeded")
				}
				r.drops = 0
				if err := os.Remove(filepath.Join(r.root, "fail-basebackup")); err != nil {
					t.Fatal(err)
				}
			}
			before, err := r.m.Settings(1)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.a.Remove(context.Background(), r.e); err != nil {
				t.Fatal(err)
			}
			after, err := r.m.Settings(1)
			if err != nil || !r.m.Exists(1) || r.drops != 0 || after.Extra["primary_conninfo"] != before.Extra["primary_conninfo"] || after.Extra["primary_slot_name"] == "" {
				t.Fatalf("instance 1 exists %v, drops %d, settings %+v, %v", r.m.Exists(1), r.drops, after.Extra, err)
			}
			// The group gets a standby on this server again, under a new record as the leader writes it: the first instance
			// is used and the answer says so.
			r.e = Entry{ID: 99, Group: 1, Server: "s1", PrimaryServer: "s2", PrimaryPort: 5434, InstanceID: instance.StandbyDirID(1)}
			res, err := r.a.Create(context.Background(), r.e)
			if err != nil || res.InstanceID != 1 {
				t.Fatalf("%+v %v", res, err)
			}
			r.whole(t)
		})
	}
}

// A rebuild that failed before anything was changed is done by the create with which the leader resumes: the data as
// they were are not reported as the new standby.
func TestACreateAfterARebuildThatDidNotHappenCopies(t *testing.T) {
	ctx := context.Background()
	r := standbyInFirstInstance(t)
	r.e.Generation = 2
	drop := r.a.DropSlot
	r.a.DropSlot = func(context.Context, Entry, string) error { return errors.New("the primary cannot be reached") }
	if _, err := r.a.rebuild(ctx, r.e, false, 0); err == nil {
		t.Fatal("the rebuild succeeded without its slot")
	}
	if r.m.CopyUnfinished(1) {
		t.Fatal("the mark was written although nothing was changed")
	}
	r.a.DropSlot = drop
	if _, err := r.a.Create(ctx, r.e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.calls(), "pg_basebackup") {
		t.Errorf("no copy:\n%s", r.calls())
	}
	r.whole(t)
}

// The mark alone (kingresd killed right after it) keeps the first instance from being started as it is.
func TestTheMarkAloneOnTheFirstInstanceIsACutOffCopy(t *testing.T) {
	r := standbyInFirstInstance(t)
	if err := r.m.MarkCopyUnfinished(1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.Create(context.Background(), r.e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.calls(), "pg_basebackup") {
		t.Errorf("no copy:\n%s", r.calls())
	}
	r.whole(t)
}

// A former primary that is asked for without "diverged" is copied, not rewound.
func TestAFormerPrimaryThatOnlyFellBehindIsCopied(t *testing.T) {
	r := newFormerRig(t)
	if _, err := r.a.rebuild(context.Background(), r.e, false, 3); err != nil {
		t.Fatal(err)
	}
	if c := r.calls(); !strings.Contains(c, "pg_basebackup") || strings.Contains(c, "pg_rewind") {
		t.Errorf("calls:\n%s", c)
	}
}

// The server-level values of the instance are its own after a copy in place, also when the first attempt failed after
// the data directory was gone.
func TestTheCopyInPlaceKeepsTheConfigurationOfTheInstance(t *testing.T) {
	ctx := context.Background()
	for name, fails := range map[string]bool{"at once": false, "after a failed copy": true} {
		t.Run(name, func(t *testing.T) {
			r := standbyInFirstInstance(t)
			data, _ := r.m.DataDir(1)
			conf := filepath.Join(data, instance.ConfigFileName)
			if err := os.WriteFile(conf, []byte("work_mem = '7MB'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			writeRoot(t, r, "primary-config", "work_mem = '99MB'\n")
			r.e.Generation = 2
			if fails {
				writeRoot(t, r, "fail-basebackup", "")
				if _, err := r.a.rebuild(ctx, r.e, false, 0); err == nil {
					t.Fatal("the failing copy succeeded")
				}
				if err := os.Remove(filepath.Join(r.root, "fail-basebackup")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.a.rebuild(ctx, r.e, false, 0); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(conf); err != nil || string(b) != "work_mem = '7MB'\n" {
				t.Errorf("configuration %q, %v", b, err)
			}
		})
	}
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
		"create of a new standby": func() error {
			_, err := r.a.Create(ctx, Entry{ID: 30, Group: 3, Server: "s1", PrimaryServer: "s3", PrimaryPort: 5434})
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrNoFirstInstance) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !r.m.Exists(id) {
		t.Error("the other standby was deleted")
	}
}

// The list that does not name the standby of the first instance removes nothing: it goes on being looked after.
func TestSuperviseKeepsTheFirstInstanceThatTheListDoesNotName(t *testing.T) {
	ctx := context.Background()
	r := standbyInFirstInstance(t)
	if err := r.a.Plan(ctx, PlanRequest{Version: 7}); err != nil {
		t.Fatal(err)
	}
	// It is down (a restart of the server): it is started like every standby.
	if err := r.m.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	r.a.superviseStandbys(ctx)
	r.whole(t)
}

// A first instance that was promoted keeps the metadata of its standby: the create does not answer for it.
func TestAPromotedFirstInstanceIsNotTakenForAStandby(t *testing.T) {
	r := standbyInFirstInstance(t)
	r.a.AskRecovery = func(context.Context, int) (bool, error) { return false, nil }
	if res, err := r.a.Create(context.Background(), r.e); !errors.Is(err, ErrNotProvedStandby) {
		t.Fatalf("%+v %v", res, err)
	}
}
