// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/crypt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Cluster tests of backup and restore (phase 22, design 26 and 28). WRITTEN, NOT RUN: they were compiled (go vet GOOS=linux) and have never run against
// PostgreSQL; the first run will show timing and shape errors. Each says which rule or finding of the design or of the review of 2026-12-02 it holds.

// T3, T22. Backup is switched on, a group is handed to its standby while writers run, and the archive goes on: the lineage of the group has no gap, and a
// full backup after the switchover covers every group.
func TestBackupEnableArchivesAcrossAFailover(t *testing.T) {
	e := bkCluster(t)
	leader := e.leader
	g, old, nw := foVictim(t, e.c)
	waitFacts(t, leader, g)
	w := startFoWriters(e.c.Nodes, e.port, e.pool)
	defer w.Stop()
	until(t, time.Minute, "rows before the switchover", func() bool { return w.count() > 40 })
	id := swRequest(t, leader, old, nw, g)
	leader.WaitTaskDone(id, 10*time.Minute)
	until(t, 5*time.Minute, "a segment of the new timeline in the archive", func() bool {
		for lin, n := range bkArchiveTimelines(e.dir) {
			if strings.HasPrefix(lin, fmt.Sprintf("%d-", g)) {
				return n >= 2
			}
		}
		return false
	})
	bkRun(t, e, "full")
	for _, b := range bkBackups(t, leader) {
		if b["state"] != "complete" {
			t.Fatalf("a backup is not complete after the run: %v", b)
		}
	}
	// After the first backup the catalogue knows the lineages, and the archive of the group has no gap across the switchover.
	a := leader.Expect(200, "GET", "/backup/archive", nil)
	ls, _ := a["lineages"].([]any)
	if len(ls) < len(e.c.Nodes) {
		t.Fatalf("the archive lists %d lineages, want at least %d: %v", len(ls), len(e.c.Nodes), a)
	}
	for _, l := range ls {
		if m, _ := l.(map[string]any); m["hasGap"] != false {
			t.Fatalf("a lineage of the archive has a gap: %v", m)
		}
	}
}

// T6, T17. An incremental backup names the full backup it follows, and the verification of the chain ends well.
func TestIncrementalChainIsRecordedAndVerifies(t *testing.T) {
	e := bkCluster(t)
	bkInsert(t, e.leader, 1, 200)
	full := bkRun(t, e, "full")
	bkInsert(t, e.leader, 200, 400)
	inc := bkRun(t, e, "incremental")
	var seen bool
	var id int64
	for _, b := range bkBackups(t, e.leader) {
		if b["label"] == inc {
			seen = true
			id = bkN(b["id"])
			if b["kind"] != "incremental" {
				t.Fatalf("the backup %s is %v, want incremental", inc, b["kind"])
			}
			if p, _ := b["parentLabel"].(string); p == "" {
				t.Fatalf("the incremental backup %s names no parent (the full backup is %s): %v", inc, full, b)
			}
		}
	}
	if !seen {
		t.Fatalf("the incremental backup %s is not listed", inc)
	}
	st, body := e.leader.DoThroughRestart("POST", fmt.Sprintf("/backup/backups/%d/verify", id), map[string]any{"level": "restore"}, nil)
	if st != 202 {
		t.Fatalf("verifying the chain: %d %v", st, body)
	}
	bkWaitTask(t, e.leader, clustertest.TaskID(body), 20*time.Minute)
}

// R-INT-3, T18. Two restore points asked at once are both answered: the barrier gate serialises them, and both end (or one is refused with a reason that
// names the gate), and every point that is listed as taken has its nodes.
func TestTwoRestorePointsAtOnceAreSerialised(t *testing.T) {
	e := bkCluster(t)
	var wg sync.WaitGroup
	ids := make([]any, 2)
	codes := make([]int, 2)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, b := e.leader.DoThroughRestart("POST", "/backup/restore-points", map[string]any{"repositoryId": e.repo}, nil)
			codes[i] = st
			if st == 202 {
				ids[i] = clustertest.TaskID(b)
			}
		}(i)
	}
	wg.Wait()
	ok := 0
	for i, st := range codes {
		switch st {
		case 202:
			bkWaitState(t, e.leader, ids[i], 5*time.Minute, "done", "failed")
			ok++
		case 409:
		default:
			t.Fatalf("a restore point answered %d", st)
		}
	}
	if ok == 0 {
		t.Fatal("neither restore point was accepted")
	}
	for _, p := range bkItems(e.leader.Expect(200, "GET", "/backup/restore-points", nil)) {
		if p["state"] == "taken" {
			if nodes, _ := p["nodes"].([]any); len(nodes) == 0 {
				t.Fatalf("a restore point that was taken has no nodes: %v", p)
			}
		}
	}
}

// Table restore: the rows of a table come back under a new name and the live table is not touched.
func TestRestoreTableComesBackUnderANewName(t *testing.T) {
	e := bkCluster(t)
	// The restore of a distributed table (a scratch of every group and the catalogue at the point) is not built (work log: what is not built), so the table here is a local
	// table of group 0, the group of the leader's instance.
	bkLocal(t, e.leader, "fo", "loc", 1, 300)
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	bkLocal(t, e.leader, "fo", "loc", 300, 500)
	req := map[string]any{"kind": "table", "database": "fo", "table": "public.loc", "newName": "loc_old", "groupId": 0, "repositoryId": e.repo,
		"target": map[string]any{"type": "restorePoint", "restorePointId": pid}}
	plan := bkPlan(t, e.leader, req)
	st, body := bkStart(e.leader, req, plan, map[string]any{"word": "restore"})
	if st != 202 {
		t.Fatalf("starting the restore of the table: %d %v", st, body)
	}
	bkWaitTask(t, e.leader, clustertest.TaskID(body), 20*time.Minute)
	if got := bkRowsIn(t, e.leader, "fo", "loc_old"); got != 299 {
		t.Fatalf("the restored table has %d rows, want the 299 of the restore point", got)
	}
	if got := bkRowsIn(t, e.leader, "fo", "loc"); got != 499 {
		t.Fatalf("the live table has %d rows, want 499 (a table restore never touches it)", got)
	}
}

// Database restore: the database comes back under a new name.
func TestRestoreDatabaseComesBackUnderANewName(t *testing.T) {
	e := bkCluster(t)
	mkDB(t, e.leader, "locdb")
	bkLocal(t, e.leader, "locdb", "loc", 1, 100)
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	req := map[string]any{"kind": "database", "database": "locdb", "newName": "locdb_back", "groupId": 0, "repositoryId": e.repo,
		"target": map[string]any{"type": "restorePoint", "restorePointId": pid}}
	plan := bkPlan(t, e.leader, req)
	st, body := bkStart(e.leader, req, plan, map[string]any{"word": "restore"})
	if st != 202 {
		t.Fatalf("starting the restore of the database: %d %v", st, body)
	}
	bkWaitTask(t, e.leader, clustertest.TaskID(body), 30*time.Minute)
	e.leader.Expect(200, "GET", "/databases/locdb_back", nil)
	if got := bkRowsIn(t, e.leader, "locdb_back", "loc"); got != 99 {
		t.Fatalf("the restored database has %d rows in loc, want 99", got)
	}
}

// M8, N5. A person who is not kingres_admin may restore a table only when the role can read the live table: without SELECT the task fails with
// forbidden before the backup is read; with SELECT it passes; a table with row-level security is refused again.
func TestARestoreOfATableOrDatabaseNeedsTheRightToReadWhatIsRestored(t *testing.T) {
	e := bkCluster(t)
	leader := e.leader
	mkRole(t, leader, "bkops", "Bk-Ops-Pass-1", "kingres_ops")
	bkLocal(t, leader, "fo", "loc", 1, 100)
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	req := map[string]any{"kind": "table", "database": "fo", "table": "public.loc", "newName": "loc_ops", "groupId": 0, "repositoryId": e.repo,
		"target": map[string]any{"type": "restorePoint", "restorePointId": pid}}
	run := func() map[string]any {
		var out map[string]any
		bkAsRole(t, leader, "bkops", "Bk-Ops-Pass-1", func() {
			plan := bkPlan(t, leader, req)
			st, body := bkStart(leader, req, plan, map[string]any{"word": "restore"})
			if st != 202 {
				t.Fatalf("starting the restore as an ordinary role: %d %v", st, body)
			}
			out = bkWaitState(t, leader, clustertest.TaskID(body), 20*time.Minute, "done", "failed")
		})
		return out
	}
	if r := run(); r["state"] != "failed" || !strings.Contains(fmt.Sprint(r["error"]), "forbidden") {
		t.Fatalf("a role without SELECT must be refused with forbidden: %v", r)
	}
	ctx := context.Background()
	sc := leader.ServicePG("fo")
	defer func() { _ = sc.Close(ctx) }()
	// The role also needs the right to create in the target (the restore loads under the right of the person who asked): the public schema of PostgreSQL 15 and later does not give it.
	if _, err := sc.Exec(ctx, `GRANT USAGE, CREATE ON SCHEMA public TO bkops`); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Exec(ctx, `GRANT SELECT ON loc TO bkops`); err != nil {
		t.Fatal(err)
	}
	if r := run(); r["state"] != "done" {
		t.Fatalf("a role with SELECT may restore the table: %v", r)
	}
	if _, err := sc.Exec(ctx, `DROP TABLE IF EXISTS loc_ops`); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.Exec(ctx, `ALTER TABLE loc ENABLE ROW LEVEL SECURITY`); err != nil {
		t.Fatal(err)
	}
	if r := run(); r["state"] != "failed" || !strings.Contains(fmt.Sprint(r["error"]), "forbidden") {
		t.Fatalf("a table under row-level security is for the administrator (N5): %v", r)
	}
}

// Restore of one instance to the end of its WAL: the typed confirmation names the group and the end of what survives; the group answers afterwards.
func TestRestoreInstanceToTheEndOfItsWal(t *testing.T) {
	e := bkCluster(t)
	g, _, _ := foVictim(t, e.c)
	bkInsert(t, e.leader, 1, 100)
	bkRun(t, e, "full")
	req := map[string]any{"kind": "instance", "groupId": g, "target": map[string]any{"type": "latest"}, "repositoryId": e.repo}
	plan := bkPlan(t, e.leader, req)
	groups, _ := plan["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("the plan of an instance restore names %d groups: %v", len(groups), plan)
	}
	gp, _ := groups[0].(map[string]any)
	at, _ := gp["lastArchivedAt"].(string)
	if at == "" {
		at, _ = gp["lastArchivedSegment"].(string)
	}
	st, body := bkStart(e.leader, req, plan, map[string]any{"word": "restore", "groupId": g, "lastArchivedTime": at})
	if st != 202 {
		t.Fatalf("starting the restore of the instance: %d %v", st, body)
	}
	bkWaitTask(t, e.leader, clustertest.TaskID(body), 40*time.Minute)
	bkRelogin(t, e.c)
	if got := bkRows(t, e.leader, "items"); got < 99 {
		t.Fatalf("the table has %d rows after the restore of group %d, want at least the 99 that were archived", got, g)
	}
}

// The restore of the cluster in place: what was written before the point is there, what was written after it is gone, and (M1) a client is refused for as
// long as the restored instances are not open.
func TestRestoreClusterInPlaceKeepsWhatWasBeforeThePoint(t *testing.T) {
	e := bkCluster(t)
	bkInsert(t, e.leader, 1, 200)
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	bkInsert(t, e.leader, 200, 400)
	task, _ := bkClusterRestore(t, e, pid)
	// M1. While the clusters instances are stopped, swapped and replayed no client gets in: a connection that works in the middle of the restore is a failure.
	var leaked string
	for end := time.Now().Add(40 * time.Minute); time.Now().Before(end); time.Sleep(2 * time.Second) {
		tk := bkTask(e.leader, task)
		if s, _ := tk["state"].(string); s == "done" || s == "failed" {
			break
		}
		if _, ok := tk["state"]; !ok {
			// the restored system database holds the sessions of the restore point: a task that cannot be read is read again after a sign-in
			_ = e.leader.Login(clustertest.AdminUser, clustertest.AdminPass)
		}
		// The part of the restore in which the system database is stopped cannot be read through the API: the journal on the disk says that it is on. After it the
		// task is readable again, and the clients stay out until the last step opens the cluster.
		done := bkJournalDone(e.leader)
		inWindow := done["stop"] && !done["reconciled"]
		afterWindow := bkStep(tk, "Stop every instance") == "done" && bkStep(tk, "Open the cluster") == "pending"
		if inWindow || afterWindow {
			c, err := e.leader.PGAt(context.Background(), e.port, foUser, foPass, "fo")
			if err == nil {
				_ = c.Close(context.Background())
				leaked = fmt.Sprint(tk["steps"])
			}
		}
	}
	if leaked != "" {
		t.Fatalf("a client connected while the restore held the cluster (M1): %s", leaked)
	}
	bkWaitTask(t, e.leader, task, 5*time.Minute)
	bkRelogin(t, e.c)
	if got := bkRows(t, e.leader, "items"); got != 199 {
		t.Fatalf("the cluster has %d rows after the restore, want the 199 of the restore point", got)
	}
}

// M6, N1. After a cluster restore every sequence hands out values above what the clients had been given: one that counts down goes down, one that was
// unused at the point and used since is raised, and one that nobody used is left at its start.
func TestSequencesAreRaisedInTheirOwnDirectionAfterAClusterRestore(t *testing.T) {
	e := bkCluster(t)
	ctx := context.Background()
	sc := e.leader.ServicePG("fo")
	for _, q := range []string{`CREATE SEQUENCE bk_up`, `CREATE SEQUENCE bk_down INCREMENT -1 MINVALUE 1 MAXVALUE 1000000 START 1000000`,
		`CREATE SEQUENCE bk_late`, `CREATE SEQUENCE bk_never`} {
		if _, err := sc.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	var up, down, late int64
	for i := 0; i < 5000; i++ {
		_ = sc.QueryRow(ctx, `SELECT nextval('bk_up'), nextval('bk_down'), nextval('bk_late')`).Scan(&up, &down, &late)
	}
	_ = sc.Close(ctx)
	task, _ := bkClusterRestore(t, e, pid)
	bkWaitTask(t, e.leader, task, 60*time.Minute)
	bkRelogin(t, e.c)
	bkLogWatchdogs(t, e.c)
	sc = e.leader.ServicePG("fo")
	defer func() { _ = sc.Close(ctx) }()
	var nu, nd, nl, nn int64
	if err := sc.QueryRow(ctx, `SELECT nextval('bk_up'), nextval('bk_down'), nextval('bk_late'), nextval('bk_never')`).Scan(&nu, &nd, &nl, &nn); err != nil {
		t.Fatal(err)
	}
	if nu <= up {
		t.Fatalf("bk_up gave %d after the restore, it had given %d", nu, up)
	}
	if nd >= down {
		t.Fatalf("bk_down gave %d after the restore, it had given %d and counts down (M6)", nd, down)
	}
	if nl <= late {
		t.Fatalf("bk_late (unused at the point, used since) gave %d, it had given %d (N1)", nl, late)
	}
	if nn != 1 {
		t.Fatalf("bk_never was never used and starts at 1, it gave %d", nn)
	}
}

// H2. A restore that runs cannot be rolled back, and a restore that is over cannot either: the rollback answers 409 and changes nothing.
func TestARollbackOfARunningOrFinishedRestoreIsRefused(t *testing.T) {
	e := bkCluster(t)
	bkInsert(t, e.leader, 1, 50)
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	task, _ := bkClusterRestore(t, e, pid)
	r := bkRestoreOf(t, e.leader, task)
	rid := bkN(r["id"])
	st, body := e.leader.DoThroughRestart("POST", fmt.Sprintf("/backup/restores/%d/rollback", rid), map[string]any{"confirm": "rollback"}, nil)
	if st != 409 {
		t.Fatalf("a rollback of a running restore answered %d %v, want 409", st, body)
	}
	bkWaitTask(t, e.leader, task, 60*time.Minute)
	bkRelogin(t, e.c)
	st, body = e.leader.DoThroughRestart("POST", fmt.Sprintf("/backup/restores/%d/rollback", rid), map[string]any{"confirm": "rollback"}, nil)
	if st != 409 {
		t.Fatalf("a rollback of a finished restore answered %d %v, want 409", st, body)
	}
	if got := bkRows(t, e.leader, "items"); got != 49 {
		t.Fatalf("the refused rollbacks changed the data: %d rows", got)
	}
}

// H2, design 13.3. The executor is killed after the stop of the instances, while the system database is stopped: no task can be read and nothing can pause it. When
// kingresd is started again it goes on from its journal, and the restore ends with the data of the restore point (the rollback of this part is not offered through the API:
// there is no system database to ask).
func TestAKilledExecutorGoesOnFromItsJournalAfterTheStop(t *testing.T) {
	e := bkCluster(t)
	bkInsert(t, e.leader, 1, 100)
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	bkInsert(t, e.leader, 100, 200)
	task, _ := bkClusterRestore(t, e, pid)
	executor := e.leader
	until(t, 20*time.Minute, "the restore to stop every instance", func() bool {
		d := bkJournalDone(executor)
		return d["stop"] && !d["promote"]
	})
	// before the promotion: the step that restores the chains is the one that is cut
	executor.Kill()
	executor.Start()
	other := e.c.Nodes[1]
	bkWaitTask(t, other, task, 60*time.Minute)
	bkRelogin(t, e.c)
	if got := bkRows(t, e.leader, "items"); got != 99 {
		t.Fatalf("after the restore that was continued from the journal the cluster has %d rows, want the 99 of the restore point", got)
	}
}

// H2. The executor is killed after the system database is back (the restore's own task is in it): the restore holds the map group, so no other server leads until the
// executor is back; the task is then paused or already taken over, a paused one is resumed by a person, and the restore ends with the data of the restore point.
func TestAKilledExecutorAfterTheSystemDatabaseIsBackLeavesARestoreThatEnds(t *testing.T) {
	e := bkCluster(t)
	bkInsert(t, e.leader, 1, 100)
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	bkInsert(t, e.leader, 100, 150)
	task, _ := bkClusterRestore(t, e, pid)
	executor := e.leader
	until(t, 20*time.Minute, "the restore to write its task into the restored system database", func() bool { return bkJournalDone(executor)["reconciled"] })
	executor.Kill()
	executor.Start()
	other := e.c.Nodes[1]
	until(t, 5*time.Minute, "another server to answer", func() bool { return other.Login(clustertest.AdminUser, clustertest.AdminPass) })
	seen := bkWaitState(t, other, task, 10*time.Minute, "paused", "running", "done")
	if seen["state"] == "paused" {
		t.Logf("the restore task is paused: %v", seen["detail"])
		// a restore is resumed by its own request (the generic task resume is only for the preload list and the WAL move, and answers 422 for a restore); the
		// leader's resumer may have resumed a taken-over task in between, which the request answers with 409
		rid := bkN(bkRestoreOf(t, other, task)["id"])
		if st, body := other.DoThroughRestart("POST", fmt.Sprintf("/backup/restores/%d/resume", rid), nil, nil); st != 202 && st != 200 && st != 409 {
			t.Fatalf("the resume of the paused restore %d answered %d %v", rid, st, body)
		}
	}
	bkWaitTask(t, other, task, 60*time.Minute)
	bkRelogin(t, e.c)
	bkLogWatchdogs(t, e.c)
	if got := bkRows(t, e.leader, "items"); got != 99 {
		t.Fatalf("after the restore the cluster has %d rows, want the 99 of the restore point", got)
	}
	// the feature is as the point had it: on
	if st, ov := e.leader.Do("GET", "/backup", nil, nil); st != 200 || ov["enabled"] != true {
		t.Fatalf("after the restore the overview of backup answers %d %v, want enabled", st, ov)
	}
}

// M9, N2. A server that is down when the restore is asked for: the restore is refused or stops before the point of no return, nothing is promoted, and the
// cluster still has the data it had.
func TestAClusterRestoreWithAServerDownChangesNothing(t *testing.T) {
	e := bkCluster(t)
	bkInsert(t, e.leader, 1, 100)
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	bkInsert(t, e.leader, 100, 150)
	e.c.Nodes[2].Kill()
	req := map[string]any{"kind": "cluster", "target": map[string]any{"type": "restorePoint", "restorePointId": pid}, "repositoryId": e.repo}
	st, plan := e.leader.DoThroughRestart("POST", "/backup/restores/plan", req, nil)
	if st == 200 {
		name, _ := plan["restorePoint"].(string)
		st, body := bkStart(e.leader, req, plan, map[string]any{"word": "restore", "clusterName": "multi", "restorePoint": name})
		if st == 202 {
			tk := bkWaitState(t, e.leader, clustertest.TaskID(body), 10*time.Minute, "done", "failed", "paused")
			if bkStep(tk, "Stop every instance") == "done" {
				t.Fatalf("the restore passed its point of no return with a server down: %v", tk["steps"])
			}
		}
	}
	if got := bkRows(t, e.leader, "items"); got != 149 {
		t.Fatalf("the cluster has %d rows, want the 149 it had (nothing changed)", got)
	}
}

// M7. A repository that is encrypted to a public key cannot be expired or verified: 409 credentials_missing before anything changes.
func TestAPublicKeyRepositoryRefusesTheOperationsThatReadItsBackups(t *testing.T) {
	e := bkCluster(t)
	_, pub, err := crypt.KeyPairText()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.dir+"-pk", 0o700); err != nil {
		t.Fatal(err)
	}
	st, repo := e.leader.DoThroughRestart("POST", "/backup/repositories", map[string]any{"name": "pk", "kind": "directory", "directory": e.dir + "-pk",
		"acknowledgePlainDirectory": true, "encryption": "public-key", "publicKey": pub}, nil)
	if st != 201 {
		t.Fatalf("creating the public-key repository: %d %v", st, repo)
	}
	id := bkN(repo["id"])
	st, body := e.leader.DoThroughRestart("POST", fmt.Sprintf("/backup/repositories/%d/expire", id), map[string]any{"dryRun": true}, nil)
	if st != 409 || body["code"] != "credentials_missing" {
		t.Fatalf("the expiry of a public-key repository answered %d %v, want 409 credentials_missing", st, body)
	}
}

// T19, section 15.5 and design 16. A cluster restore with a ledger database says, in the report of the restore, how many entries each chain lost and which
// acknowledgements are open. OWED: the cluster hooks do not implement jobs.LedgerHooks yet (the reader of the published log sizes is not built), so the report
// has no ledger part; the test skips with that reason until the adapter exists, and must then be run.
func TestRestoreReportsTheLedgerEntriesThatWentBack(t *testing.T) {
	t.Skip("the cluster hooks have no LedgerHooks adapter yet (jobs.LedgerHooks, design 16, step 16): the report has no ledger part")
	e := bkCluster(t)
	mkDBLedger(t, e.leader, "bkl")
	bkRun(t, e, "full")
	pid, _ := bkPoint(t, e)
	task, _ := bkClusterRestore(t, e, pid)
	bkWaitTask(t, e.leader, task, 60*time.Minute)
	bkRelogin(t, e.c)
	rep, _ := bkRestoreOf(t, e.leader, task)["report"].(map[string]any)
	if _, ok := rep["ledger"].(map[string]any); !ok {
		t.Fatalf("the report of the restore has no ledger part: %v", rep)
	}
}
