// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contracttest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// op is one step of a scenario of the exclusion rules of clone and snapshot.
type op struct {
	// do is "create" (a task is made: want is the code of the refusal, "" for accepted), "state" (task number n gets the state), "closure" (task number n has, or has
	// not, a closure row).
	do      string
	kind    string
	subject string // "type/id"
	input   string // JSON, "" for {}
	want    string
	n       int
	state   string
	closed  bool
}

func create(kind, subject, input, want string) op {
	return op{do: "create", kind: kind, subject: subject, input: input, want: want}
}
func setState(n int, state string) op { return op{do: "state", n: n, state: state} }
func closure(n int, closed bool) op   { return op{do: "closure", n: n, closed: closed} }

// scenarios of section 5.4. The numbers of the tasks are the order of the accepted creates, from 1.
var p23Scenarios = []struct {
	name string
	ops  []op
}{
	{"a closing task against the layout set, both ways", []op{
		create("rebalance", "rebalance/all", "", ""),
		create("database.clone", "database/b", `{"database":"b","source":"a"}`, "KX017"),
		create("database.snapshot.create", "database/a", `{"database":"a"}`, "KX017"),
		create("database.snapshot.revert", "database/a", `{"database":"a","snapshot":"1"}`, "KX017"),
		create("database.reopen", "database/a", `{"database":"a"}`, "KX017"),
		create("table.snapshot.revert", "table/a/public.t", `{"database":"a"}`, "KX017"),
		create("table.snapshot.create", "table/a/public.t", `{"database":"a","tableClass":"distributed"}`, "KX017"),
		create("table.snapshot.create", "table/a/public.r", `{"database":"a","tableClass":"reference"}`, "KX017"),
		// a snapshot of an ordinary table closes nothing and lives beside a rebalance
		create("table.snapshot.create", "table/a/public.o", `{"database":"a","tableClass":"ordinary"}`, ""),
		setState(1, "done"),
		setState(2, "done"),
		create("database.clone", "database/b", `{"database":"b","source":"a"}`, ""),
		create("rebalance", "rebalance/all", "", "KX018"),
		create("server.add", "server/9", "", "KX018"),
		create("schema.move", "schema/a", `{"database":"a"}`, "KX018"),
		create("cluster.upgrade", "cluster/upgrade", "", "KX018"),
		create("wal.move", "walmove/1", "", "KX018"),
		create("backup.run", "cluster/backup", "", "KX018"),
		create("backup.restore.cluster", "cluster/backup-restore", "", "KX018"),
		create("backup.restore.rollback", "cluster/backup-restore-rollback", "", "KX018"),
		setState(3, "failed"),
		create("rebalance", "rebalance/all", "", ""),
	}},
	{"a restore of a table or of a database acts in the database of its plan, though its subject is the cluster", []op{
		create("backup.restore.table", "cluster/backup-restore", `{"restoreId":1,"plan":{"request":{"kind":"table","database":"a","table":"public.t"}}}`, ""),
		create("database.snapshot.revert", "database/a", `{"database":"a","snapshot":"1"}`, "KX019"),
		create("database.clone", "database/b", `{"database":"b","source":"a"}`, "KX019"),
		create("database.reopen", "database/a", `{"database":"a"}`, "KX019"),
		create("table.snapshot.revert", "table/a/public.u", `{"database":"a"}`, "KX019"),
		// a closing task of another database lives beside it
		create("database.snapshot.revert", "database/c", `{"database":"c","snapshot":"2"}`, ""),
		setState(1, "done"),
		create("database.reopen", "database/a", `{"database":"a"}`, ""),
		// and the other way round: a closing task of a database refuses a restore of a database that loads into it
		create("backup.restore.database", "cluster/backup-restore", `{"restoreId":2,"plan":{"request":{"kind":"database","database":"a","newName":"z"}}}`, "KX019"),
		setState(3, "done"),
		create("backup.restore.database", "cluster/backup-restore", `{"restoreId":2,"plan":{"request":{"kind":"database","database":"q","newName":"c"}}}`, "KX019"),
	}},
	{"a failover, a planned switchover, a restart and a configuration restart are never refused", []op{
		create("database.clone", "database/b", `{"database":"b","source":"a"}`, ""),
		create("server.failover", "server/1", "", ""),
		create("instance.restart", "instance/1", "", ""),
		create("instance.stop", "instance/2", "", ""),
		create("config.restart", "cluster/config", "", ""),
	}},
	{"a paused closing task refuses the layout set only while its closure row exists", []op{
		create("database.snapshot.create", "database/a", `{"database":"a"}`, ""),
		setState(1, "paused"),
		create("server.add", "server/9", "", ""),
		setState(2, "done"),
		closure(1, true),
		create("server.add", "server/10", "", "KX018"),
		create("rebalance", "rebalance/all", "", "KX018"),
		closure(1, false),
		create("rebalance", "rebalance/all", "", ""),
	}},
	{"the removal of a server that is down is in no row", []op{
		create("database.clone", "database/b", `{"database":"b","source":"a"}`, ""),
		create("server.remove", "server/3", `{"serverDown":true}`, ""),
		create("server.leave", "server/4", `{"serverDown":true}`, ""),
		create("server.remove", "server/5", `{"serverDown":false}`, "KX018"),
		create("server.remove", "server/6", "", "KX018"),
	}},
	{"the same database: a closing task and the tasks that act in it", []op{
		create("database.clone", "database/b", `{"database":"b","source":"a"}`, ""),
		create("database.update", "database/a", `{"database":"a"}`, "KX019"),
		create("database.update", "dbop/b", `{"database":"b"}`, "KX019"),
		create("database.drop", "database/a", "", "KX019"),
		create("table.setStorage", "table/a/public.t", `{"database":"a"}`, "KX019"),
		create("table.export", "table/a/public.t", "", "KX019"),
		create("extension.install", "extension/a/pgvector", "", "KX019"),
		create("partition.maintain", "table/a/public.p", `{"database":"a"}`, "KX019"),
		create("ledger.verify", "database/a", "", "KX019"),
		create("backup.restore.table", "backup/a", `{"database":"a"}`, "KX019"),
		create("transfer.out.prepare", "transfer/a", "", "KX019"),
		create("database.snapshot.create", "database/a", `{"database":"a"}`, "KX019"),
		create("table.snapshot.create", "table/a/public.o", `{"database":"a","tableClass":"ordinary"}`, "KX019"),
		// another database, and tasks that act in none, are not held
		create("database.update", "database/c", `{"database":"c"}`, ""),
		create("table.setStorage", "table/c/public.t", "", ""),
		create("certificate.renew", "cluster/cert", "", ""),
		setState(1, "done"),
		create("database.update", "database/a", `{"database":"a"}`, ""),
	}},
	{"a clone is refused while another task acts in its source", []op{
		create("database.update", "database/a", `{"database":"a"}`, ""),
		create("database.clone", "database/b", `{"database":"b","source":"a"}`, "KX019"),
		create("database.clone", "database/anew", `{"database":"a","source":"x"}`, "KX019"),
		create("database.clone", "database/d", `{"database":"d","source":"c"}`, ""),
	}},
	{"an ordinary table snapshot is refused only by a closing task", []op{
		create("database.update", "dbop/a", `{"database":"a"}`, ""),
		create("table.snapshot.create", "table/a/public.o", `{"database":"a","tableClass":"ordinary"}`, ""),
		create("database.snapshot.create", "database/a", `{"database":"a"}`, "KX019"),
		create("table.setStorage", "table/a/public.o2", "", ""),
	}},
	{"the delete of a snapshot and the tasks that use it", []op{
		create("database.snapshot.revert", "database/a", `{"database":"a","snapshot":"7"}`, ""),
		create("database.snapshot.delete", "snapshot/db:7", `{"database":"a","snapshot":"7"}`, "KX019"),
		create("database.snapshot.delete", "snapshot/db:8", `{"database":"a","snapshot":"8"}`, ""),
		create("database.clone", "database/b", `{"database":"b","source":"c","snapshot":"8"}`, "KX019"),
		create("database.clone", "database/e", `{"database":"e","source":"c","snapshot":"9"}`, ""),
		create("database.snapshot.delete", "snapshot/db:9", `{"database":"c","snapshot":"9"}`, "KX019"),
		create("table.snapshot.delete", "snapshot/table:7", `{"database":"a","snapshot":"7"}`, ""),
		create("table.snapshot.revert", "table/f/public.t", `{"database":"f","snapshot":"7"}`, "KX019"),
	}},
}

type storeUnderTest interface {
	create(t *testing.T, o op) (id int64, code string, other string)
	setState(t *testing.T, id int64, state string)
	closure(t *testing.T, id int64, closed bool)
}

type memUnderTest struct{ m *task.MemStore }

func splitSubject(s string) (string, string) {
	typ, id, _ := strings.Cut(s, "/")
	return typ, id
}

func (u *memUnderTest) create(t *testing.T, o op) (int64, string, string) {
	typ, id := splitSubject(o.subject)
	in := o.input
	if in == "" {
		in = "{}"
	}
	tk, err := u.m.Create(context.Background(), task.Task{Kind: o.kind, State: task.Pending, SubjectType: typ, SubjectID: id, Input: json.RawMessage(in), CreatedBy: "test"})
	var x *task.ExcludedError
	switch {
	case errors.As(err, &x):
		return 0, "refused", x.Other
	case errors.Is(err, task.ErrSubjectBusy):
		t.Fatalf("the scenario made a task for a subject that is busy: %s", o.subject)
	case err != nil:
		t.Fatalf("%s: %v", o.kind, err)
	}
	return tk.ID, "", ""
}

func (u *memUnderTest) setState(t *testing.T, id int64, state string) {
	t.Helper()
	// the memory store has no direct state write; it is reached through the Store methods that the engine uses
	u.m.ForceState(id, task.State(state))
}

func (u *memUnderTest) closure(t *testing.T, id int64, closed bool) { u.m.SetClosure(id, closed) }

type pgUnderTest struct{ c *pgx.Conn }

func (u *pgUnderTest) create(t *testing.T, o op) (int64, string, string) {
	typ, id := splitSubject(o.subject)
	in := o.input
	if in == "" {
		in = "{}"
	}
	var tid int64
	err := u.c.QueryRow(context.Background(), `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, created_by) VALUES ($1, 'pending', $2, $3, $4::jsonb, 'test') RETURNING id`,
		o.kind, typ, id, in).Scan(&tid)
	var pe *pgconn.PgError
	switch {
	case errors.As(err, &pe) && task.IsExclusionCode(pe.Code):
		return 0, pe.Code, pe.Detail
	case err != nil:
		t.Fatalf("%s %s: %v", o.kind, o.subject, err)
	}
	return tid, "", ""
}

func (u *pgUnderTest) setState(t *testing.T, id int64, state string) {
	t.Helper()
	// a direct write of the state of a task that is not claimed: lease columns cleared as the other exclusion tests do; going from paused to pending is the resume that
	// the trigger checks again, so the tests of the sequences only move a task to paused or to an end state
	if _, err := u.c.Exec(context.Background(), `UPDATE kingres_cp.task SET state = $2, lease_holder = NULL, lease_expires_at = NULL WHERE id = $1`, id, state); err != nil {
		t.Fatal(err)
	}
}

func (u *pgUnderTest) closure(t *testing.T, id int64, closed bool) {
	t.Helper()
	ctx := context.Background()
	if closed {
		if _, err := u.c.Exec(ctx, `INSERT INTO kingres_cp.db_closure (database_name, task_id, reason, deadline_at, stage) VALUES ('a', $1, 'clone', now() + interval '30 minutes', 'copying')`, id); err != nil {
			t.Fatal(err)
		}
		return
	}
	if _, err := u.c.Exec(ctx, `DELETE FROM kingres_cp.db_closure WHERE task_id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

func runScenario(t *testing.T, u storeUnderTest, ops []op, wantCodes bool) (log []string) {
	t.Helper()
	var ids []int64
	for i, o := range ops {
		switch o.do {
		case "create", "":
			id, code, other := u.create(t, o)
			if code == "" {
				ids = append(ids, id)
				log = append(log, "accepted "+o.kind)
				if o.want != "" {
					t.Errorf("step %d: %s %s was accepted, want %s", i, o.kind, o.subject, o.want)
				}
				continue
			}
			log = append(log, "refused "+o.kind) // which of several tasks is named is not decided: both stores take the first they find
			if o.want == "" {
				t.Errorf("step %d: %s %s was refused (%s by %s), want accepted", i, o.kind, o.subject, code, other)
			} else if wantCodes && code != o.want {
				t.Errorf("step %d: %s %s was refused with %s, want %s", i, o.kind, o.subject, code, o.want)
			}
		case "state", "closure":
			if o.n < 1 || o.n > len(ids) {
				t.Fatalf("step %d: there is no task number %d (a step before it was decided differently); the log so far: %q", i, o.n, log)
			}
			if o.do == "closure" {
				u.closure(t, ids[o.n-1], o.closed)
				continue
			}
			u.setState(t, ids[o.n-1], o.state)
		}
	}
	return log
}

// TestP23ExclusionTriggerMatchesTheMemoryStore runs every scenario against the trigger of migration 0055 (with the codes) and against the memory store, and the two
// must make the same decisions (which of several other tasks is named is not part of the comparison).
func TestP23ExclusionTriggerMatchesTheMemoryStore(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	for _, sc := range p23Scenarios {
		t.Run(sc.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, `TRUNCATE kingres_cp.db_closure_group, kingres_cp.db_closure; DELETE FROM kingres_cp.task`); err != nil {
				t.Fatal(err)
			}
			pgLog := runScenario(t, &pgUnderTest{conn}, sc.ops, true)
			memLog := runScenario(t, &memUnderTest{task.NewMemStore()}, sc.ops, false)
			if !reflect.DeepEqual(pgLog, memLog) {
				t.Errorf("the database and the memory store decided differently:\n db: %q\nmem: %q", pgLog, memLog)
			}
		})
	}
}

// The resume of a paused task is checked again by the trigger (a task that becomes active), and the delete of a paused snapshot task is not a resume.
func TestP23ResumeOfAPausedClosingTaskIsCheckedAgain(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	u := &pgUnderTest{conn}
	clone, _, _ := u.create(t, create("database.clone", "database/b", `{"database":"b","source":"a"}`, ""))
	u.setState(t, clone, "paused")
	// with no closure row the layout set may start
	reb, code, _ := u.create(t, create("rebalance", "rebalance/all", "", ""))
	if code != "" {
		t.Fatalf("a rebalance beside a paused clone with no closure row: %s", code)
	}
	// the clone is resumed while the rebalance is unfinished: refused (KX017), and it stays paused
	_, err := conn.Exec(ctx, `UPDATE kingres_cp.task SET state = 'pending' WHERE id = $1`, clone)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != task.CodeClosureAgainstLayout {
		t.Fatalf("the resume of the clone while a rebalance is unfinished: %v", err)
	}
	u.setState(t, reb, "done")
	if _, err := conn.Exec(ctx, `UPDATE kingres_cp.task SET state = 'pending' WHERE id = $1`, clone); err != nil {
		t.Fatalf("the resume once the rebalance is done: %v", err)
	}
}

// task_databases in the database and TaskDatabases in Go return the same databases.
func TestP23TaskDatabasesAgreeWithTheDatabaseFunction(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "CREATE DATABASE kingres_system"); err != nil {
		t.Fatal(err)
	}
	conn := in.Connect(t, "kingres_system")
	if _, err := sysdb.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	cases := []task.Task{
		{Kind: "database.clone", SubjectType: "database", SubjectID: "b", Input: json.RawMessage(`{"database":"b","source":"a"}`)},
		{Kind: "table.alter", SubjectType: "table", SubjectID: "shop/public.orders", Input: json.RawMessage(`{}`)},
		{Kind: "extension.install", SubjectType: "extension", SubjectID: "shop/pgvector", Input: json.RawMessage(`{}`)},
		{Kind: "transfer.out.prepare", SubjectType: "transfer", SubjectID: "shop", Input: json.RawMessage(`{"database":"shop"}`)},
		{Kind: "database.snapshot.delete", SubjectType: "snapshot", SubjectID: "db:7", Input: json.RawMessage(`{"database":"shop","snapshot":"7"}`)},
		{Kind: "rebalance", SubjectType: "rebalance", SubjectID: "all", Input: json.RawMessage(`{}`)},
		{Kind: "database.update", SubjectType: "database", SubjectID: "x", Input: json.RawMessage(`{"database":"","source":null}`)},
		{Kind: "database.update", SubjectType: "database", SubjectID: "shop", Input: json.RawMessage(`{"database":"shop","source":"shop"}`)},
		{Kind: "backup.restore.table", SubjectType: "cluster", SubjectID: "backup-restore", Input: json.RawMessage(`{"plan":{"request":{"kind":"table","database":"shop","table":"public.t"}}}`)},
		{Kind: "backup.restore.database", SubjectType: "cluster", SubjectID: "backup-restore", Input: json.RawMessage(`{"plan":{"request":{"kind":"database","database":"shop","newName":"copy"}}}`)},
		{Kind: "backup.restore.cluster", SubjectType: "cluster", SubjectID: "backup-restore", Input: json.RawMessage(`{"plan":{"request":{"database":"shop"}}}`)},
	}
	for i, c := range cases {
		var got []string
		// a task that is already done is accepted by every trigger, so the row can be made and the function read on it
		err := conn.QueryRow(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, created_by) VALUES ($1, 'done', $2, $3, $4::jsonb, 'test') RETURNING kingres_cp.task_databases(task)`,
			c.Kind, c.SubjectType, c.SubjectID, string(c.Input)).Scan(&got)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		want := task.TaskDatabases(c)
		sort.Strings(got)
		if want == nil {
			want = []string{}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("case %d (%s %s/%s): database %v, Go %v", i, c.Kind, c.SubjectType, c.SubjectID, got, want)
		}
	}
}

func TestIsExclusionCodeIsTheClassKXAndThreeDigits(t *testing.T) {
	for _, c := range []string{"KX001", "KX009", "KX010", "KX017", "KX018", "KX019", "KX029", "KX999"} {
		if !task.IsExclusionCode(c) {
			t.Errorf("%s is an exclusion code", c)
		}
	}
	for _, c := range []string{"", "KX", "KX01", "KX0100", "kx001", "KY001", "KX00A", "23505", "KE001", "KS010", " KX001"} {
		if task.IsExclusionCode(c) {
			t.Errorf("%q is not an exclusion code", c)
		}
	}
}

// The kinds of the contract are classified: each kind that acts in a database, is in the layout set, or neither, is named in one of these lists. A kind that a later
// phase adds to the contract fails this test until it is put in a list on purpose (section 5.4 of the design, test T10): a kind that acts in a database and is
// missing from the set would run beside a closure of that database and be killed by it.
func TestP23EveryTaskKindOfTheContractIsClassified(t *testing.T) {
	doc := contracttest.Load(t)
	kinds := doc.EnumOf("TaskKind")
	if len(kinds) == 0 {
		t.Fatal("no task kinds in the contract")
	}
	neither := map[string]string{
		"cluster.init": "no database", "cluster.join": "no database", "server.failover": "never refused for these tasks", "instance.start": "an instance start is never refused",
		"instance.stop": "never refused", "instance.restart": "never refused", "replication.restorePreferredPrimaries": "never refused", "networkAccess.apply": "no database",
		"replicate.apply": "no database", "certificate.renew": "no database", "certificate.revoke": "no database", "standby.reconcile": "no database",
		"config.apply": "never refused (a configuration restart)", "config.restart": "never refused",
		"ledger.key.create": "cluster keys, not a database", "ledger.key.rotate": "cluster keys", "ledger.key.retire": "cluster keys", "ledger.key.revoke": "cluster keys",
		"ledger.key.distribute": "cluster keys", "archive.validate": "an upload, no database", "preload.update": "the preload list, no database", "preload.check": "the preload list, no database",
		"ldapSecret.stage": "the sealed password store, no database", "ldapSecret.activate": "the sealed password store, no database", "ldapSecret.delete": "the sealed password store, no database",
		"upgrade.fetch": "a download of release files, no database", "memory.run": "a calculation, nothing changes",
		"secret.rekey":  "the sealed secret store of one server (credential store), no database",
		"backup.expire": "deletes backups of the repository, no database", "backup.repository.probe": "asks a repository, no database", "backup.repository.credentials": "a credential of a repository, no database",
		"backup.catalog.rebuild": "reads the repository into the catalogue, no database", "backup.enable": "settings of the archive (a restart is a separate step), no database", "backup.disable": "settings of the archive, no database",
		"backup.restorepoint": "takes the barrier, which the closure retries around (design 24.1, barrier_contended); not refused", "backup.restore.cleanup": "removes what a restore left, no database",
		"memory.apply": "never refused (a configuration restart, as config.apply)", "warmup.install": "the pg_prewarm extension: an install into a closed database is refused by the closure itself",
		task.KindDatabaseSnapshotDelete: "choice 9: a delete is related only to the going back and the clone that use the snapshot",
		task.KindTableSnapshotDelete:    "choice 9: a delete is related only to the table going back that uses the snapshot",
	}
	// phase 25: the tasks of a mirror are in no row (rule C14); what a mirror record refuses is the trigger of migration 0061, tested with cdcnames.Refuses
	for _, k := range []string{"cdc.preflight", "cdc.prepare", "cdc.snapshot.table", "cdc.stop", "cdc.guard.repair", "cdc.resumeAfterRestore", "cdc.release", "cdc.abandon", "cdc.cutover.plan", "cdc.cutover", "cdc.cutover.cancel", "cdc.finish"} {
		neither[k] = "a task of a mirror: in no row of clone and snapshot (C14)"
	}
	var missing []string
	for _, k := range kinds {
		_, isNeither := neither[k]
		inD, inS := task.ActsInDatabase(k), task.InLayoutSet(k, nil)
		if !inD && !inS && !isNeither {
			missing = append(missing, k)
		}
		if isNeither && (inD || inS) {
			t.Errorf("%s is listed as acting in no database and not in the layout set, and is in one", k)
		}
	}
	if len(missing) > 0 {
		t.Errorf("task kinds with no decision for the exclusion rules of clone and snapshot (add each to actsInDatabase, layoutSet or this test): %v", missing)
	}
	for _, k := range []string{task.KindDatabaseClone, task.KindDatabaseReopen, task.KindDatabaseSnapshotCreate, task.KindDatabaseSnapshotRevert, task.KindTableSnapshotCreate, task.KindTableSnapshotRevert} {
		if !task.ActsInDatabase(k) {
			t.Errorf("%s acts in a database", k)
		}
	}
	_ = time.Second
}
