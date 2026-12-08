// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorepoint"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fakePoints is the PointTaker of the tests: it records a point in the catalogue the way the real one does, or fails with the error it is given.
type fakePoints struct {
	r     *rig
	err   error
	calls []string
	n     int
}

func (f *fakePoints) Take(ctx context.Context, repositoryID int64, trigger string, scheduleID int64) (restorepoint.Point, error) {
	f.calls = append(f.calls, trigger)
	if f.err != nil {
		return restorepoint.Point{Waited: 3 * time.Second}, f.err
	}
	f.n++
	p := restorepoint.Point{Name: fmt.Sprintf("kingres-rp-c1-%d", f.n), TakenAt: time.Now().UTC(), Trigger: trigger, State: "taken", Nodes: []restorepoint.Node{}}
	_, err := catalog.UpsertRestorePoint(ctx, f.r.sys, catalog.RestorePoint{Name: p.Name, TakenAt: p.TakenAt, Trigger: trigger, State: "taken", RepositoryID: &repositoryID, Nodes: []byte(`[]`)}, "t")
	return p, err
}

func section(t *testing.T, r *rig, taskID int64, name string) pointDoc {
	t.Helper()
	run, err := catalog.RunOfTask(context.Background(), r.sys, taskID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := catalog.RunSection(context.Background(), r.sys, run.ID, name)
	if err != nil || len(raw) == 0 {
		t.Fatalf("the run has no %s: %v", name, err)
	}
	var d pointDoc
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func failures(t *testing.T, r *rig) int {
	t.Helper()
	n, err := catalog.GetStateInt(context.Background(), r.sys, "restorepoint.failures")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A run takes a restore point before and after it (design 11.2), and goes on when one cannot be taken: it says so, and says what a backup without a point after it is.
func TestARunTakesARestorePointBeforeAndAfterAndGoesOnWithoutOne(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a"})
	initFake(t, r, fake)
	pts := &fakePoints{r: r}
	r.tasks.Points = pts
	in := RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0}, Trigger: "manual"}

	tk := r.run(KindRun, SubjectRun, RunSubjectID, in)
	if tk.State != task.Done || strings.Join(pts.calls, ",") != "beforeRun,afterRun" {
		t.Fatalf("%s %+v calls %v", tk.State, tk.Error, pts.calls)
	}
	if b, a := section(t, r, tk.ID, "restorePointBefore"), section(t, r, tk.ID, "restorePointAfter"); b.State != "taken" || a.State != "taken" || b.Name == a.Name {
		t.Fatalf("%+v %+v", b, a)
	}
	run, _ := catalog.RunOfTask(context.Background(), r.sys, tk.ID)
	row, err := catalog.GetRun(context.Background(), r.sys, run.ID)
	if err != nil || row.RestorePointID == nil {
		t.Fatalf("the run does not name its restore point: %+v %v", row, err)
	}
	if failures(t, r) != 0 {
		t.Fatal("a point that was taken is counted as a failure")
	}

	// the point cannot be taken: the run goes on and is complete, and the backup is not claimed to be usable as the base of a cluster restore
	pts.err = restorepoint.ErrMovesSwitching
	tk = r.run(KindRun, SubjectRun, RunSubjectID, in)
	if tk.State != task.Done {
		t.Fatalf("a run was stopped by a restore point: %s %+v", tk.State, tk.Error)
	}
	b, a := section(t, r, tk.ID, "restorePointBefore"), section(t, r, tk.ID, "restorePointAfter")
	if b.State != "failed" || !strings.Contains(b.Error, "switch") || !strings.Contains(b.Note, "no restore point before") || b.WaitedSeconds != 3 {
		t.Fatalf("%+v", b)
	}
	if a.State != "failed" || !strings.Contains(a.Note, "not usable as the base of a cluster restore") {
		t.Fatalf("%+v", a)
	}
	if failures(t, r) != 0 {
		t.Fatalf("a busy moment is not a fault: %d failures", failures(t, r))
	}
	// a fault is counted, in a row
	pts.err = errors.New("the barrier did not hold")
	r.run(KindRun, SubjectRun, RunSubjectID, in)
	if failures(t, r) != 2 {
		t.Fatalf("the failures in a row: %d", failures(t, r))
	}
	if runRow := r.backups(); len(runRow) != 3 {
		t.Fatalf("every run took its backup: %d", len(runRow))
	}

	// a point that works again resets the count
	pts.err = nil
	tk = r.run(KindRun, SubjectRun, RunSubjectID, in)
	if tk.State != task.Done || failures(t, r) != 0 {
		t.Fatalf("%s, %d failures", tk.State, failures(t, r))
	}

	// a server that cannot take points at all (no sharding extension) is a note, not a failure
	pts.err = restorepoint.ErrNoSharding
	tk = r.run(KindRun, SubjectRun, RunSubjectID, in)
	if s := section(t, r, tk.ID, "restorePointBefore"); tk.State != task.Done || s.State != "skipped" || failures(t, r) != 0 {
		t.Fatalf("%s %+v %d", tk.State, s, failures(t, r))
	}
	r.tasks.Points = nil
	tk = r.run(KindRun, SubjectRun, RunSubjectID, in)
	if s := section(t, r, tk.ID, "restorePointAfter"); tk.State != task.Done || s.State != "skipped" {
		t.Fatalf("%s %+v", tk.State, s)
	}
}

// The task of a restore point ends with the code of the reason, so that a schedule and the console can tell a busy moment from a fault.
func TestTheRestorePointTaskEndsWithTheCodeOfItsReason(t *testing.T) {
	fake := engine.NewFake()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a"})
	initFake(t, r, fake)
	pts := &fakePoints{r: r}
	r.tasks.Points = pts
	in := PointInput{RepositoryID: r.repoID, Trigger: "manual"}

	tk := r.run(KindRestorePoint, SubjectPointType, SubjectPointID, in)
	if tk.State != task.Done || !strings.Contains(tk.Detail, "kingres-rp-c1-1") {
		t.Fatalf("%s %+v %q", tk.State, tk.Error, tk.Detail)
	}
	for err, code := range map[error]string{
		restorepoint.ErrMovesSwitching:           "moves_switching",
		restorepoint.ErrGateBusy:                 "barrier_gate",
		restorepoint.ErrGateCapped:               "barrier_gate",
		restorepoint.ErrIncomplete:               "point_incomplete",
		restorepoint.ErrNotArchived:              "point_not_archived",
		restorepoint.ErrNoSharding:               "no_sharding",
		errors.New("the connection was refused"): "restorepoint_failed",
	} {
		pts.err = fmt.Errorf("wrapped: %w", err)
		tk = r.run(KindRestorePoint, SubjectPointType, SubjectPointID, in)
		if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != code {
			t.Errorf("%v: %s %+v, want %s", err, tk.State, tk.Error, code)
		}
	}
}

// The control files of every server are written to the repository, the keys are not, and a server that cannot be reached is reported without failing the run.
func TestTheControlFilesOfEveryServerAreWrittenAndNoKeyIsAmongThem(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a", 1: "b"})
	initFake(t, r, fake)
	for rel, body := range map[string]string{"pki/ca.crt": "cert", "pki/ca.key": "SECRET", "failover/journal.json": "{}", "ledger/keys/set.json": "sealed"} {
		p := filepath.Join(r.dataDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	in := RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0, 1}, Trigger: "manual", ControlServers: []string{"a", "b"}}
	tk := r.run(KindRun, SubjectRun, RunSubjectID, in)
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	run, _ := catalog.RunOfTask(context.Background(), r.sys, tk.ID)
	row, err := catalog.GetRun(context.Background(), r.sys, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	var cf map[string]struct {
		Server string
		Error  string
		Report struct {
			Key      string
			Included []string
			Left     []struct{ Path, Reason string }
		}
	}
	if err := json.Unmarshal(row.ControlFiles, &cf); err != nil || len(cf) != 2 {
		t.Fatalf("%s %v", row.ControlFiles, err)
	}
	st := fake.Store(r.workers["a"].repository(r.spec))
	for _, s := range []string{"a", "b"} {
		rep := cf[s].Report
		if cf[s].Error != "" || !strings.HasPrefix(rep.Key, "control/"+s+"/") || len(rep.Included) != 3 {
			t.Fatalf("%s: %+v", s, cf[s])
		}
		rc, _, err := st.Get(context.Background(), rep.Key)
		if err != nil {
			t.Fatalf("the tar of %s is not in the repository: %v", s, err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		tr := tar.NewReader(bytes.NewReader(b))
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			body, _ := io.ReadAll(tr)
			if strings.HasSuffix(h.Name, ".key") || strings.Contains(string(body), "SECRET") {
				t.Fatalf("a key is in the tar of %s: %s", s, h.Name)
			}
		}
		if !leftOut(rep.Left, "pki/ca.key") {
			t.Fatalf("the key that was left out is not in the report of %s: %+v", s, rep.Left)
		}
	}

	// a server that cannot be reached: the run is complete and the report says so
	r.down["b"] = true
	tk = r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0}, Trigger: "manual", ControlServers: []string{"a", "b"}})
	run, _ = catalog.RunOfTask(context.Background(), r.sys, tk.ID)
	row, _ = catalog.GetRun(context.Background(), r.sys, run.ID)
	_ = json.Unmarshal(row.ControlFiles, &cf)
	if tk.State != task.Done || cf["a"].Error != "" || cf["b"].Error == "" {
		t.Fatalf("%s %+v", tk.State, cf)
	}

	// with no server named (the setting is off) nothing is written and nothing is reported
	before := len(mustList(t, st, "control/"))
	tk = r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0}, Trigger: "manual"})
	run, _ = catalog.RunOfTask(context.Background(), r.sys, tk.ID)
	row, _ = catalog.GetRun(context.Background(), r.sys, run.ID)
	if after := len(mustList(t, st, "control/")); after != before || len(row.ControlFiles) != 0 && string(row.ControlFiles) != "null" {
		t.Fatalf("%d -> %d objects, report %s", before, after, row.ControlFiles)
	}
}

func leftOut(l []struct{ Path, Reason string }, path string) bool {
	for _, x := range l {
		if x.Path == path {
			return true
		}
	}
	return false
}

func mustList(t *testing.T, st repo.Store, prefix string) []repo.ObjectInfo {
	t.Helper()
	o, err := st.List(context.Background(), strings.TrimSuffix(prefix, "/"))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// The rebuild reads the repository: the rows of the backups and of the restore points come back after they were lost, and a backup that the repository no longer has
// is marked expired.
func TestTheCatalogRebuildBringsBackBackupsAndRestorePointsFromTheRepository(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a"})
	initFake(t, r, fake)
	tk := r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0}, Trigger: "manual"})
	if tk.State != task.Done || len(r.backups()) != 1 {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	st := fake.Store(r.workers["a"].repository(r.spec))
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if _, err := repo.WriteCatalog(context.Background(), st, at, "restorepoint", "kingres-rp-c1-x", restorepoint.Point{Name: "kingres-rp-c1-x", TakenAt: at, Trigger: "manual", State: "taken",
		Nodes: []restorepoint.Node{{NodeID: 1, GroupID: 0, RestoreLSN: "0/4000028", Timeline: 1, WALArrived: true}}}); err != nil {
		t.Fatal(err)
	}
	// the cache is lost
	for _, q := range []string{`UPDATE kingres_cp.backup_run SET restore_point_id = NULL`, `DELETE FROM kingres_cp.backup_backup`, `DELETE FROM kingres_cp.backup_lineage`} {
		if _, err := r.sys.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	rb := r.run(KindCatalogRebuild, SubjectRebuildType, SubjectRebuildID, RebuildInput{RepositoryID: r.repoID})
	if rb.State != task.Done || !strings.Contains(rb.Detail, "1 lineages, 1 backups and 1 restore points") {
		t.Fatalf("%s %+v %q", rb.State, rb.Error, rb.Detail)
	}
	if len(r.backups()) != 1 {
		t.Fatalf("the backup did not come back: %d", len(r.backups()))
	}
	if pts, _ := catalog.ListRestorePoints(context.Background(), r.sys); len(pts) != 1 || pts[0].Name != "kingres-rp-c1-x" || pts[0].State != "taken" {
		t.Fatalf("%+v", pts)
	}
	// a repository that does not exist ends the task
	if x := r.run(KindCatalogRebuild, SubjectRebuildType, SubjectRebuildID, RebuildInput{RepositoryID: 99}); x.State != task.Failed || x.Error == nil || x.Error.Code != "not_found" {
		t.Fatalf("%s %+v", x.State, x.Error)
	}
}
