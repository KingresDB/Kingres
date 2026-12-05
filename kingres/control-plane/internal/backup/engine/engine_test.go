// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// R8: the password of an instance is never printed, in any format.
func TestSecretNeverPrints(t *testing.T) {
	inst := InstanceRef{ID: 1, Role: "primary", Host: "127.0.0.1", Port: 5432, User: "kingresd", Password: "canary-secret-7f3a"}
	b, _ := json.Marshal(inst)
	for name, out := range map[string]string{
		"%v": fmt.Sprintf("%v", inst), "%+v": fmt.Sprintf("%+v", inst), "%#v": fmt.Sprintf("%#v", inst), "%s": fmt.Sprintf("%s", inst), "json": string(b),
		"password %v": fmt.Sprintf("%v", inst.Password), "password %#v": fmt.Sprintf("%#v", inst.Password), "error": Errorf("x", "%v", inst).Error(),
	} {
		if strings.Contains(out, "canary-secret") {
			t.Errorf("%s prints the secret: %s", name, out)
		}
	}
	if inst.Password.Value() != "canary-secret-7f3a" {
		t.Fatal("Value must give the secret to the one place that uses it")
	}
}

func TestArchiveCommandLines(t *testing.T) {
	a, r, ok := ArchiveCommandLines("/opt/kingres/bin/kingres-backup", "", 3)
	if !ok || a != "/opt/kingres/bin/kingres-backup push --instance 3 %p" || r != "/opt/kingres/bin/kingres-backup fetch --restore 3 %f %p" {
		t.Fatalf("%q %q %v", a, r, ok)
	}
	a, r, ok = ArchiveCommandLines("/opt/kingres/bin/kingres-backup", "/var/lib/kingres", 101)
	if !ok || !strings.Contains(a, "--data-dir /var/lib/kingres") || !strings.Contains(r, "--data-dir /var/lib/kingres") {
		t.Fatalf("%q %q", a, r)
	}
	// nothing that a shell would read as more than a path is ever put in a line (K1: the line has no text of a user)
	for _, bad := range []string{"", "relative/helper", "/opt/x;rm -rf /", "/opt/x y", "/opt/$(id)", "/opt/`id`", "/opt/x'y", "/opt/x\ny", "/opt/x&&y", "/opt/x|y", "/opt/x>y"} {
		if _, _, ok := ArchiveCommandLines(bad, "", 1); ok {
			t.Errorf("helper %q was accepted", bad)
		}
		if _, _, ok := ArchiveCommandLines("/opt/kingres/bin/kingres-backup", bad, 1); ok && bad != "" {
			t.Errorf("data directory %q was accepted", bad)
		}
	}
	if _, _, ok := ArchiveCommandLines("/opt/h", "", -1); ok {
		t.Error("a negative instance id")
	}
}

func TestFakeKeepsThePromisesOfTheRealEngine(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	ts := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	f.Clock = func() time.Time { return ts }
	r := Repository{Name: "r1", Kind: "directory", Directory: "/x", ClusterID: "c1"}
	lin := Lineage{Repository: r, GroupID: 0, SystemIdentifier: "42"}
	inst := InstanceRef{ID: 1, Role: "primary"}

	// a backup needs an adopted repository
	if _, err := f.Backup(ctx, inst, lin, Full, BackupOpts{}); err == nil {
		t.Fatal("a backup into a repository that has no identity")
	}
	if err := f.RepositoryInit(ctx, r, Identity{ClusterID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if err := f.RepositoryInit(ctx, r, Identity{ClusterID: "other"}); !errors.Is(err, repo.ErrBelongsToAnotherCluster) {
		t.Fatalf("another cluster: %v", err)
	}
	// an incremental needs a parent
	var e *Error
	if _, err := f.Backup(ctx, inst, lin, Incremental, BackupOpts{}); !errors.As(err, &e) || e.Code != CodeNoParent {
		t.Fatalf("an incremental without a parent: %v", err)
	}
	full, err := f.Backup(ctx, inst, lin, Full, BackupOpts{})
	if err != nil {
		t.Fatal(err)
	}
	inc, err := f.Backup(ctx, inst, lin, Incremental, BackupOpts{})
	if err != nil || inc.Label == full.Label {
		t.Fatalf("%+v %v", inc, err)
	}
	recs, err := f.List(ctx, lin)
	if err != nil || len(recs) != 2 || recs[1].ParentLabel != full.Label || recs[0].Kind != "full" {
		t.Fatalf("%+v %v", recs, err)
	}
	// a lineage of another group lists nothing
	if recs, _ := f.List(ctx, Lineage{Repository: r, GroupID: 1, SystemIdentifier: "42"}); len(recs) != 0 {
		t.Fatalf("%v", recs)
	}
	// the calls that later steps build
	if _, err := f.Expire(ctx, lin, RetentionPlan{}); !errors.Is(err, ErrNotImplemented) {
		t.Fatal(err)
	}
	if err := f.Restore(ctx, lin, full, RecoveryTarget{}, "", RestoreOpts{}); !errors.Is(err, ErrNotImplemented) {
		t.Fatal(err)
	}
	if _, err := f.Verify(ctx, lin, full, 1); !errors.Is(err, ErrNotImplemented) {
		t.Fatal(err)
	}
	// calls are recorded and a failure can be injected for the unit tests of the tasks
	f.FailOn["Backup(0,full)"] = errors.New("boom")
	if _, err := f.Backup(ctx, inst, lin, Full, BackupOpts{}); err == nil || err.Error() != "boom" {
		t.Fatalf("%v", err)
	}
	if len(f.Calls) < 5 {
		t.Fatalf("%v", f.Calls)
	}
	a, rs := f.ArchiveCommand(inst, lin)
	if !strings.Contains(a, "push --instance 1 %p") || !strings.Contains(rs, "fetch --restore 1 %f %p") {
		t.Fatalf("%q %q", a, rs)
	}
	st, err := f.ArchiveStatus(ctx, lin)
	if err != nil || st.HasGap || len(st.Timelines) != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	if res, err := f.RepositoryProbe(ctx, r, repo.ProbeOptions{Server: "s1", ClusterID: "c1"}); err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
}
