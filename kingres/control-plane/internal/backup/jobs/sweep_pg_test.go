// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// leftover puts the objects of a backup that never got its complete marker into the repository, written at the time given.
func leftover(t *testing.T, st *repo.MemStore, l repo.Lineage, label string, at time.Time) {
	t.Helper()
	st.Now = func() time.Time { return at }
	defer func() { st.Now = nil }()
	for _, rel := range []string{"base/1/1", "base/1/2"} {
		if _, err := st.Put(context.Background(), repo.BackupDataKey(l, label, rel), bytes.NewReader([]byte("x")), repo.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func objectsOf(t *testing.T, st *repo.MemStore, l repo.Lineage, label string) int {
	t.Helper()
	o, err := st.List(context.Background(), strings.TrimSuffix(repo.BackupPrefix(l, label), "/"))
	if err != nil {
		t.Fatal(err)
	}
	return len(o)
}

// A backup that failed leaves its objects behind when the process that wrote them died. The run sweeps them when it ends, but only those that nothing has written to for a
// while: a backup that a job still writes (a job that the task lost sight of) is never swept under the hand of its writer; a complete backup is never touched.
func TestARunSweepsTheLeftoversOfFailedBackupsButNotWhatIsStillWritten(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a", 1: "b"})
	initFake(t, r, fake)
	st := fake.Store(r.workers["a"].repository(r.spec))
	l := repo.Lineage{GroupID: 0, SystemIdentifier: "7000"}
	now := time.Now()
	old, fresh := "20261201T000000Z-F", "20261201T090000Z-F"
	leftover(t, st, l, old, now.Add(-5*time.Hour))
	leftover(t, st, l, fresh, now.Add(-10*time.Minute))

	tk := r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0, 1}, Trigger: "manual"})
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if n := objectsOf(t, st, l, old); n != 0 {
		t.Fatalf("the leftovers of a backup that was abandoned five hours ago are still there: %d objects", n)
	}
	if n := objectsOf(t, st, l, fresh); n != 2 {
		t.Fatalf("a backup that was written to ten minutes ago was swept: %d objects", n)
	}
	// the backups that this run took are complete and untouched
	for _, sid := range []string{"7000", "7001"} {
		if recs, _, err := repo.ListBackups(context.Background(), st, repo.Lineage{GroupID: int(sid[3] - '0'), SystemIdentifier: sid}); err != nil || len(recs) != 1 {
			t.Fatalf("the complete backup of %s: %d %v", sid, len(recs), err)
		}
	}
	// the run says what it swept
	var run []byte
	if err := r.sys.QueryRow(context.Background(), `SELECT totals FROM kingres_cp.backup_run WHERE task_id = $1`, tk.ID).Scan(&run); err != nil {
		t.Fatal(err)
	}
	var totals struct {
		Swept []engine.Swept `json:"swept"`
	}
	if err := json.Unmarshal(run, &totals); err != nil || len(totals.Swept) != 1 || totals.Swept[0].Label != old || totals.Swept[0].GroupID != 0 {
		t.Fatalf("%s %v", run, err)
	}

	// a later run, when the young one has become old, sweeps it as well
	r.tasks.Now = func() time.Time { return now.Add(3 * time.Hour) }
	tk = r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0}, Trigger: "manual"})
	if tk.State != task.Done || objectsOf(t, st, l, fresh) != 0 {
		t.Fatalf("%s %+v, %d objects", tk.State, tk.Error, objectsOf(t, st, l, fresh))
	}
}

// A run that fails or is cancelled ends with the same sweep (OnFail), and the expiry starts with it.
func TestAFailedRunAndAnExpirySweepToo(t *testing.T) {
	fake := engine.NewFake()
	fake.Clock = steppingClock()
	r := newRig(t, fake, fake, fake, map[int]string{0: "a"})
	initFake(t, r, fake)
	st := fake.Store(r.workers["a"].repository(r.spec))
	l := repo.Lineage{GroupID: 0, SystemIdentifier: "7000"}
	old := "20261201T000000Z-F"
	leftover(t, st, l, old, time.Now().Add(-5*time.Hour))
	fake.FailOn["Backup(0,"] = engine.Errorf(engine.CodeWALMissing, "the end segment never came")

	tk := r.run(KindRun, SubjectRun, RunSubjectID, RunInput{RepositoryID: r.repoID, Kind: "full", Groups: []int{0}, Trigger: "manual"})
	if tk.State != task.Failed {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if n := objectsOf(t, st, l, old); n != 0 {
		t.Fatalf("a failed run left the leftovers of an older failure: %d objects", n)
	}

	leftover(t, st, l, old, time.Now().Add(-5*time.Hour))
	ex := r.run(KindExpire, SubjectExpire, "1", ExpireInput{RepositoryID: r.repoID})
	if ex.State != task.Done || objectsOf(t, st, l, old) != 0 || !strings.Contains(ex.Detail, "swept the objects of 1 incomplete backups") {
		t.Fatalf("%s %+v %q, %d objects", ex.State, ex.Error, ex.Detail, objectsOf(t, st, l, old))
	}
}
