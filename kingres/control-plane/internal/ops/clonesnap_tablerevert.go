// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Going back to a snapshot of a table (phase 23, design section 15, build step 13): the table is emptied and refilled from the snapshot in one transaction, under a lock that is
// taken first, on every node. The table object, its structure and everything that depends on it are not touched.

// KindTableSnapshotRevert is the task kind of a going back of a table.
const KindTableSnapshotRevert = task.KindTableSnapshotRevert

// The names of the steps of table.snapshot.revert (15.4).
const (
	stepTRCheck  = "Check the request"
	stepTRBefore = "Make the table for the state before"
	stepTRReload = "Reload the table"
	stepTRVerify = "Check the table"
	stepTRRecord = "Record the going back"
)

// The speeds the plan assumes for the estimate of the lock (a plan has no measure of the table): a reload on one node is a local copy, a reload on a cluster may pass through the
// row router (15.3), which is slower. The plan says the estimate is an assumption.
const (
	reloadBytesPerSecondLocal   = 100 << 20
	reloadBytesPerSecondCluster = 25 << 20
	// reloadLockTimeoutMs is the wait of one attempt to take the lock: the task retries until tableSnapshots.lockWaitSeconds is over (15.3: no queueing while holding).
	reloadLockTimeoutMs = 1000
	// reloadRetryPause is the pause between two attempts.
	reloadRetryPause = 300 * time.Millisecond
)

// tableRevertInput is the input of table.snapshot.revert. Snapshot is the field the exclusion rules read (a delete of the snapshot is refused while a going back uses it, both
// ways). ReloadID names the transaction: the marker that it writes into the comment of the snapshot table is how a step that lost its leader knows it committed.
type tableRevertInput struct {
	Database    string   `json:"database"`
	Schema      string   `json:"schema"`
	Table       string   `json:"table"`
	TableClass  string   `json:"tableClass"`
	Snapshot    int64    `json:"snapshot"`
	KeepBefore  bool     `json:"keepBefore"`
	Before      int64    `json:"before"`
	BeforeNonce string   `json:"beforeNonce"`
	ReloadID    string   `json:"reloadId"`
	Acknowledge []string `json:"acknowledge,omitempty"`
	Actor       string   `json:"actor"`
}

func (in tableRevertInput) beforeInput() tableSnapInput {
	return tableSnapInput{Database: in.Database, Schema: in.Schema, Table: in.Table, TableClass: in.TableClass, Snapshot: in.Before, Nonce: in.BeforeNonce,
		Label: keptTableLabel(in.Snapshot), Note: "", Actor: in.Actor}
}

// keptTableLabel is the label of the snapshot that keeps the state before a going back (15.3).
func keptTableLabel(id int64) string { return "before going back to #" + strconv.FormatInt(id, 10) }

func trReloadMark(in tableRevertInput) string { return "reload-committed:" + in.ReloadID }

func (o *Ops) tableSnapshotRevertDefinition() task.Definition {
	return task.Definition{
		Kind: KindTableSnapshotRevert,
		Steps: []task.Step{
			{Name: stepTRCheck, Run: o.trStepCheck},
			{Name: stepTRBefore, Run: o.trStepBefore},
			// Not interruptible: once the TRUNCATE is sent the step waits for the outcome of the transaction (15.4).
			{Name: stepTRReload, Run: o.trStepReload},
			{Name: stepTRVerify, Run: o.trStepVerify},
			{Name: stepTRRecord, Run: o.trStepRecord},
		},
		OnFail: func(ctx context.Context, t task.Task) { o.trOnFail(ctx, t) },
		// Cancellable until the transaction has committed (15.4): the mark is the point of no return, and a cancel before it is a rollback.
		Cancellable: func(t task.Task) bool { return t.Mark == "" },
		Committed:   trCommittedNote,
	}
}

func trCommittedNote(t task.Task) (string, bool) {
	if t.Mark == "" {
		return "", false
	}
	in, _ := inputOf[tableRevertInput](t)
	state := " is reloaded and the task is not finished;"
	if t.Mark == task.MarkUnreadable {
		state = " may be reloaded (the task store could not be read) and the task is not finished;"
	}
	return "The reload of the table has committed; the task only goes forward. Resume it to finish, or cancel it to give it up. The table " + in.Schema + "." + in.Table + state +
		" nothing is undone, and going back to the snapshot before going back (snapshot " + strconv.FormatInt(in.Before, 10) + ") afterwards undoes it.", true
}

// ---------------------------------------------------------------- what the catalog says (15.2)

// trColumn is a column of a table as the reload needs it.
type trColumn struct {
	Name      string
	Type      string
	Generated bool
	Identity  bool // GENERATED ALWAYS AS IDENTITY: the reload needs OVERRIDING SYSTEM VALUE
}

// rowsQuerier is a session or a transaction that can run a query that returns rows.
type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readColumns(ctx context.Context, q rowsQuerier, schema, table string) ([]trColumn, error) {
	rows, err := q.Query(ctx, `SELECT a.attname::pg_catalog.text, pg_catalog.format_type(a.atttypid, a.atttypmod), a.attgenerated <> ''::pg_catalog."char", a.attidentity = 'a'::pg_catalog."char"
		FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1::pg_catalog.text AND c.relname = $2::pg_catalog.text AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []trColumn
	for rows.Next() {
		var c trColumn
		if err := rows.Scan(&c.Name, &c.Type, &c.Generated, &c.Identity); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// sameColumns says that two lists have the same columns in the same order with the same types, generation and identity.
func sameColumns(a, b []trColumn) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// columnDiff names what differs between the columns the snapshot has and the columns the table has now: added, dropped and retyped (15.2).
func columnDiff(snap, now []trColumn) []string {
	was := map[string]string{}
	for _, c := range snap {
		was[c.Name] = c.Type
	}
	has := map[string]string{}
	for _, c := range now {
		has[c.Name] = c.Type
	}
	var out []string
	for _, c := range now {
		if t, ok := was[c.Name]; !ok {
			out = append(out, "added column "+c.Name)
		} else if t != c.Type {
			out = append(out, fmt.Sprintf("column %s was %s and is %s", c.Name, t, c.Type))
		}
	}
	for _, c := range snap {
		if _, ok := has[c.Name]; !ok {
			out = append(out, "dropped column "+c.Name)
		}
	}
	return out
}

// trView is everything that the plan and the first step read of the database.
type trView struct {
	f, sf        tsFacts
	cols, scols  []trColumn
	referenced   []string
	triggers     int
	rules        int
	publications []string
	reach        string
	comment      snapshotComment
	hasComment   bool
}

func (o *Ops) readRevertView(ctx context.Context, db, schema, table string, row tableSnapshotRow) (trView, error) {
	var v trView
	err := o.asServiceRO(ctx, db, func(tx pgx.Tx) error {
		var err error
		if v.f, err = readTableFacts(ctx, tx, schema, table); err != nil {
			return err
		}
		if v.sf, err = readTableFacts(ctx, tx, SnapshotSchema, row.SnapshotTable); err != nil {
			return err
		}
		if v.sf.Exists {
			if v.scols, err = readColumns(ctx, tx, SnapshotSchema, row.SnapshotTable); err != nil {
				return err
			}
			var c string
			if err := tx.QueryRow(ctx, `SELECT coalesce(pg_catalog.obj_description($1::pg_catalog.oid, 'pg_class'), '')`, v.sf.Oid).Scan(&c); err != nil {
				return err
			}
			v.hasComment = json.Unmarshal([]byte(c), &v.comment) == nil && v.comment.ID == row.ID
		}
		if !v.f.Exists {
			return nil
		}
		if v.cols, err = readColumns(ctx, tx, schema, table); err != nil {
			return err
		}
		refs, err := tx.Query(ctx, `SELECT DISTINCT n.nspname::pg_catalog.text || '.' || c.relname::pg_catalog.text FROM pg_catalog.pg_constraint k JOIN pg_catalog.pg_class c ON c.oid = k.conrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE k.contype = 'f' AND k.confrelid = $1::pg_catalog.oid AND k.conrelid <> $1::pg_catalog.oid ORDER BY 1`, v.f.Oid)
		if err != nil {
			return err
		}
		for refs.Next() {
			var s string
			if err := refs.Scan(&s); err != nil {
				refs.Close()
				return err
			}
			v.referenced = append(v.referenced, s)
		}
		refs.Close()
		if err := refs.Err(); err != nil {
			return err
		}
		if v.triggers, v.rules, err = countTriggersRules(ctx, tx, v.f.Oid); err != nil {
			return err
		}
		pubs, err := tx.Query(ctx, `SELECT p.pubname::pg_catalog.text FROM pg_catalog.pg_publication p WHERE p.pubtruncate AND (p.puballtables
			OR EXISTS (SELECT 1 FROM pg_catalog.pg_publication_rel r WHERE r.prpubid = p.oid AND r.prrelid = $1::pg_catalog.oid)
			OR EXISTS (SELECT 1 FROM pg_catalog.pg_publication_namespace pn JOIN pg_catalog.pg_class c ON c.relnamespace = pn.pnnspid WHERE pn.pnpubid = p.oid AND c.oid = $1::pg_catalog.oid)) ORDER BY 1`, v.f.Oid)
		if err != nil {
			return err
		}
		for pubs.Next() {
			var s string
			if err := pubs.Scan(&s); err != nil {
				pubs.Close()
				return err
			}
			v.publications = append(v.publications, s)
		}
		pubs.Close()
		if err := pubs.Err(); err != nil {
			return err
		}
		if len(v.f.refusals(schema, table)) == 0 {
			// The reload runs as the service role: a domain or a default of the table that carries code of a role that is not a superuser would run as it (the walk of the import).
			v.reach, err = reachFinding(ctx, tx, qualifiedText(schema, table))
		}
		return err
	})
	return v, err
}

// countTriggersRules counts the triggers and the rules of a table that a reload would fire.
func countTriggersRules(ctx context.Context, tx pgx.Tx, oid uint32) (triggers, rules int, err error) {
	err = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM pg_catalog.pg_trigger t WHERE t.tgrelid = $1::pg_catalog.oid AND NOT t.tgisinternal)::pg_catalog.int4,
			(SELECT count(*) FROM pg_catalog.pg_rewrite r WHERE r.ev_class = $1::pg_catalog.oid AND r.rulename <> '_RETURN')::pg_catalog.int4`, oid).Scan(&triggers, &rules)
	return triggers, rules, err
}

// reloadCodeNow is the check of triggers, rules and untrusted code of 15.2, made in the transaction of the reload after the lock: it returns the refusal
// of the task, or nil.
func reloadCodeNow(ctx context.Context, tx pgx.Tx, schema, table string) error {
	name := schema + "." + table
	var oid uint32
	if err := tx.QueryRow(ctx, `SELECT $1::pg_catalog.text::pg_catalog.regclass::pg_catalog.oid`, sourceTableName(schema, table)).Scan(&oid); err != nil {
		return err
	}
	triggers, rules, err := countTriggersRules(ctx, tx, oid)
	if err != nil {
		return err
	}
	if triggers > 0 || rules > 0 {
		return closureErr(problem.TableHasCode, false, "%s has %d trigger(s) and %d rule(s): the reload runs as the service role and would fire them. Nothing was changed.", name, triggers, rules)
	}
	what, err := reachFinding(ctx, tx, qualifiedText(schema, table))
	if err != nil {
		return err
	}
	if what != "" {
		return closureErr(problem.TableHasCode, false, "%s reaches %s, which carries code that is not trusted: the reload runs as the service role. Nothing was changed.", name, what)
	}
	return nil
}

// ---------------------------------------------------------------- the plan and its refusals (15.2)

// tableRevertRefusals are the refusals of 15.2 for a snapshot and a table in the order of the design; each has the code of the problem list and says why.
func tableRevertRefusals(schema, table string, row tableSnapshotRow, v trView, ack []string) []api.GoBackNote {
	n := func(code problem.Code, detail string) api.GoBackNote {
		return api.GoBackNote{Code: string(code), Detail: detail}
	}
	name := schema + "." + table
	var out []api.GoBackNote
	if row.State != clonesnap.SnapshotReady {
		out = append(out, n(problem.SnapshotNotReady, fmt.Sprintf("snapshot %d is %s: only a snapshot that is ready can be gone back to.", row.ID, row.State)))
	}
	if !v.sf.Exists {
		out = append(out, n(problem.SnapshotNotReady, "the table of the snapshot is not in the schema "+SnapshotSchema+" any more."))
	}
	if row.Rows == nil {
		out = append(out, n(problem.SnapshotNotReady, "the snapshot has no recorded row count, so a reload could not be checked."))
	}
	if !v.f.Exists {
		return append(out, n(problem.TableChanged, "the table "+name+" does not exist any more: the snapshot can only be deleted."))
	}
	if r := v.f.refusals(schema, table); len(r) > 0 {
		return append(out, r...)
	}
	if v.f.planClass(schema) != row.TableClass {
		out = append(out, n(problem.TableChanged, fmt.Sprintf("%s is a %s table now and was a %s table when the snapshot was taken.", name, v.f.planClass(schema), row.TableClass)))
	}
	if v.f.Signature != row.signature {
		d := columnDiff(v.scols, v.cols)
		if len(d) == 0 {
			d = []string{"the null constraints, generation or collation of a column changed"}
		}
		out = append(out, n(problem.TableChanged, "the columns of "+name+" are not the columns the snapshot has ("+strings.Join(d, "; ")+"): the snapshot can only be deleted."))
	}
	if v.f.Oid != row.oid && !hasAck(ack, clonesnap.AckTableReplaced) {
		out = append(out, n(problem.TableChanged, name+" is not the table the snapshot was taken of (it was dropped and made again with the same columns). Acknowledge tableReplaced to go back to the snapshot anyway."))
	}
	switch row.TableClass {
	case tsClassDistributed:
		if v.sf.Exists && (v.sf.Class != tsClassDistributed || v.sf.Colocation != v.f.Colocation) {
			out = append(out, n(problem.LayoutChanged, "the table of the snapshot is not in the colocation group of "+name+" any more."))
		}
	case tsClassReference:
		if v.sf.Exists && v.sf.Class != tsClassReference {
			out = append(out, n(problem.LayoutChanged, "the table of the snapshot is not a reference table any more."))
		}
	}
	if len(v.referenced) > 0 {
		out = append(out, n(problem.TableReferenced, fmt.Sprintf("%s is referenced by a foreign key of %s: PostgreSQL does not truncate a table that others point to.", name, strings.Join(v.referenced, ", "))))
	}
	if v.triggers > 0 || v.rules > 0 {
		out = append(out, n(problem.TableHasCode, fmt.Sprintf("%s has %d trigger(s) and %d rule(s): the reload runs as the service role and would fire them.", name, v.triggers, v.rules)))
	}
	if v.reach != "" {
		out = append(out, n(problem.TableHasCode, fmt.Sprintf("%s reaches %s, which carries code that is not trusted: the reload runs as the service role.", name, v.reach)))
	}
	return out
}

func hasAck(list []string, a string) bool {
	for _, x := range list {
		if x == a {
			return true
		}
	}
	return false
}

// reloadEstimateSeconds is the estimate of the lock hold for a table of bytes: the reload, and the kept copy when it is made, at the assumed speed of the class.
func reloadEstimateSeconds(bytes int64, class string, keepBefore bool, rateOverride int64) int64 {
	rate := int64(reloadBytesPerSecondLocal)
	if class != tsClassOrdinary {
		rate = reloadBytesPerSecondCluster
	}
	if rateOverride > 0 {
		rate = rateOverride
	}
	copies := int64(1)
	if keepBefore {
		copies = 2
	}
	return (bytes*copies+rate-1)/rate + 1
}

// lockHoldRefusal is the refusal of a table that the lock would hold for longer than tableSnapshots.maxLockHoldSeconds (15.1): the plan says to take a snapshot of the database
// instead. A limit of 0 is no limit.
func lockHoldRefusal(estimatedSeconds int64, maxHoldSeconds int) *api.GoBackNote {
	if maxHoldSeconds <= 0 || estimatedSeconds <= int64(maxHoldSeconds) {
		return nil
	}
	return &api.GoBackNote{Code: string(problem.SnapshotLimit), Detail: fmt.Sprintf("the reload is estimated at %d seconds with every reader and writer of the table waiting, more than tableSnapshots.maxLockHoldSeconds (%d): take a snapshot of the database instead.", estimatedSeconds, maxHoldSeconds)}
}

// tableRevertPlanOf makes the plan of a going back: the view, the refusals, the estimate and what is lost. The caller that starts the task takes the first refusal.
func (o *Ops) tableRevertPlanOf(ctx context.Context, db, schema, table string, row tableSnapshotRow, s clonesnap.Settings, keepBefore bool, ack []string) (api.TableGoBackPlan, trView, error) {
	v, err := o.readRevertView(ctx, db, schema, table, row)
	if err != nil {
		return api.TableGoBackPlan{}, v, err
	}
	class := row.TableClass
	plan := api.TableGoBackPlan{Snapshot: row.TableSnapshot, TableClass: v.f.planClass(schema), Rows: v.f.Rows, Bytes: v.f.Total, SnapshotRows: row.Rows,
		Publications: []string{}, Lost: []string{}, Warnings: []string{}, Refusals: []api.GoBackNote{}}
	plan.Snapshot.CannotGoBackBecause = []string{}
	if !v.f.Exists {
		plan.TableClass = "other"
	}
	if row.State == clonesnap.SnapshotReady && v.f.Exists {
		// the state of the snapshot as the catalog says it now (14.5)
		rows := []tableSnapshotRow{row}
		o.readLiveState(ctx, db, schema, table, rows)
		plan.Snapshot = rows[0].TableSnapshot
	}
	plan.Snapshot.CanGoBack, plan.Snapshot.CannotGoBackBecause = false, []string{}
	plan.Publications = append(plan.Publications, v.publications...)
	plan.Refusals = append(plan.Refusals, tableRevertRefusals(schema, table, row, v, ack)...)
	scope := "local"
	if class != tsClassOrdinary {
		scope = "everywhere"
	}
	est := reloadEstimateSeconds(v.f.Total, class, keepBefore, o.reloadRateOverride)
	plan.Lock = api.TableGoBackLock{Scope: scope, EstimatedSeconds: est, MaxHoldSeconds: s.TableSnapshots.MaxLockHoldSeconds, WaitSeconds: s.TableSnapshots.LockWaitSeconds}
	plan.KeepBefore = api.TableGoBackKeep{Enabled: keepBefore}
	if keepBefore {
		plan.KeepBefore.ExtraBytes, plan.KeepBefore.ExtraSnapshots = v.f.Heap, 1
	}
	if len(plan.Refusals) == 0 {
		if r := lockHoldRefusal(est, s.TableSnapshots.MaxLockHoldSeconds); r != nil {
			plan.Refusals = append(plan.Refusals, *r)
		}
		if keepBefore && s.TableSnapshots.MaxPerTable > 0 {
			limits, err := o.tableSnapshotLimits(ctx, db, schema, table, s)
			if err != nil {
				return plan, v, err
			}
			if limits.Count >= s.TableSnapshots.MaxPerTable {
				plan.Refusals = append(plan.Refusals, api.GoBackNote{Code: string(problem.SnapshotLimit), Detail: fmt.Sprintf("the table has %d snapshots, the limit is tableSnapshots.maxPerTable (%d), and the state before is kept as one: delete a snapshot, or go back without keeping the state before.", limits.Count, s.TableSnapshots.MaxPerTable)})
			}
		}
		if class != tsClassOrdinary {
			n, err := o.shardVersionFinding(ctx, db, needLock)
			if err != nil {
				return plan, v, err
			}
			if n != nil {
				plan.Refusals = append(plan.Refusals, *n)
			}
		}
		if keepBefore {
			refusals, warnings, _ := o.tableDiskCheck(ctx, db, v.f, class)
			plan.Refusals = append(plan.Refusals, refusals...)
			plan.Warnings = append(plan.Warnings, warnings...)
		}
		if rec, err := o.readClosure(ctx, db); err != nil {
			return plan, v, err
		} else if rec != nil {
			plan.Refusals = append(plan.Refusals, api.GoBackNote{Code: string(problem.DatabaseClosed), Detail: fmt.Sprintf("the database is closed by task %d.", rec.Task)})
		}
	}
	for _, r := range plan.Refusals {
		plan.Snapshot.CannotGoBackBecause = append(plan.Snapshot.CannotGoBackBecause, r.Code)
	}
	plan.Snapshot.CanGoBack = len(plan.Refusals) == 0
	plan.Lost = tableRevertLost(schema, table, row, keepBefore, scope, est, v.publications)
	if class != tsClassOrdinary {
		plan.Warnings = append(plan.Warnings, "the reload is one statement that every group runs on its own rows when the extension can ship it whole, and passes through the row router, which is slower, when it cannot (a column of a type that it does not know); the estimate of the lock uses the slower speed.")
	}
	if v.hasComment && v.f.Exists && v.comment.PartDigest != "" && v.f.PartDigest != v.comment.PartDigest {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("the partitions of the table have changed since the snapshot (it had %d, it has %d): the rows are loaded through the table, so each goes to the partition that takes it now, and a row for which no partition exists stops the going back with the table as it was (restore_violates_constraints).", v.comment.PartCount, v.f.PartCount))
	}
	if v.f.Exists && v.f.Total > 0 && v.f.Rows == nil {
		plan.Warnings = append(plan.Warnings, "the table was not analyzed: its row count and its size are estimates.")
	}
	return plan, v, nil
}

// tableRevertLost is what the going back does, in the words of the confirmation (15.3, "what the statements do and do not do").
func tableRevertLost(schema, table string, row tableSnapshotRow, keepBefore bool, scope string, est int64, publications []string) []string {
	name := schema + "." + table
	var out []string
	when := "the snapshot was taken"
	if row.TakenAt != nil {
		when = "the snapshot was taken, " + row.TakenAt.UTC().Format("2006-01-02 15:04:05") + " UTC"
	}
	out = append(out, fmt.Sprintf("Every change made to %s since %s is gone: rows added, changed and deleted. The rows of the snapshot take their place.", name, when))
	where := "on this node"
	if scope == "everywhere" {
		where = "on every node"
	}
	out = append(out, fmt.Sprintf("From the TRUNCATE to the commit the table is locked against every reader and writer %s, for about %d seconds; they wait, and the lock is given up if it is not got in time.", where, est))
	if keepBefore {
		out = append(out, "The state before is kept as a snapshot of this table, "+keptTableLabel(row.ID)+", that never expires by itself and holds a full copy of the rows until it is deleted; going back to it undoes this.")
	} else {
		out = append(out, "The state before is not kept: nothing can bring back the rows that are replaced.")
	}
	out = append(out, "Identity and serial sequences are not rewound: the next value stays above every value that was used, so none is used for a different row. Generated columns are computed again.")
	out = append(out, "The statistics are rebuilt (ANALYZE) and the pages of the table are cold in memory afterwards.")
	if len(publications) > 0 {
		out = append(out, "A publication that publishes TRUNCATE sends the TRUNCATE and the rows to its subscribers: "+strings.Join(publications, ", ")+".")
	}
	return out
}

// TableSnapshotGoBackPlan is getTableSnapshotGoBackPlan: the checks of 15.2, what is lost, the lock and its estimate. It writes nothing.
func (o *Ops) TableSnapshotGoBackPlan(ctx context.Context, db, schema, table string, id int64, keepBefore bool) (api.TableGoBackPlan, error) {
	s, err := o.tableSnapshotsEnabled(ctx)
	if err != nil {
		return api.TableGoBackPlan{}, err
	}
	if err := o.requireDatabase(ctx, db); err != nil {
		return api.TableGoBackPlan{}, err
	}
	row, err := o.tableSnapshotRow(ctx, db, schema, table, id)
	if err != nil {
		return api.TableGoBackPlan{}, err
	}
	plan, _, err := o.tableRevertPlanOf(ctx, db, schema, table, row, s, keepBefore, nil)
	return plan, err
}

// RevertTableToSnapshot is revertTableToSnapshot (POST .../snapshots/{id}/go-back): the checks in the order of the answers they give, then the task table.snapshot.revert.
func (o *Ops) RevertTableToSnapshot(ctx context.Context, req clonesnap.TableGoBackRequest, actor string) (task.Task, error) {
	s, err := o.tableSnapshotsEnabled(ctx)
	if err != nil {
		return task.Task{}, err
	}
	if err := o.requireDatabase(ctx, req.Database); err != nil {
		return task.Task{}, err
	}
	row, err := o.tableSnapshotRow(ctx, req.Database, req.Schema, req.Table, req.Snapshot)
	if err != nil {
		return task.Task{}, err
	}
	var bad []problem.FieldError
	if req.Confirm != req.Schema+"."+req.Table {
		bad = append(bad, field("/confirm", "must be the name of the table, schema.table", "invalid"))
	}
	for _, a := range req.Acknowledge {
		if a != clonesnap.AckTableReplaced {
			bad = append(bad, field("/acknowledge", "the only acknowledgement is tableReplaced", "invalid"))
		}
	}
	if len(bad) > 0 {
		return task.Task{}, problem.Validation("The request is invalid.", bad...)
	}
	keep := req.KeepBefore == nil || *req.KeepBefore
	plan, v, err := o.tableRevertPlanOf(ctx, req.Database, req.Schema, req.Table, row, s, keep, req.Acknowledge)
	if err != nil {
		return task.Task{}, err
	}
	// The reload runs as the service role: the one check that stops a role from emptying a table it could not change.
	if v.f.Exists {
		var allowed bool
		if err := o.asServiceRO(ctx, req.Database, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT coalesce((SELECT r.rolsuper OR (pg_catalog.has_table_privilege(r.oid, $2::pg_catalog.oid, 'SELECT') AND pg_catalog.has_table_privilege(r.oid, $2::pg_catalog.oid, 'INSERT')
				AND pg_catalog.has_table_privilege(r.oid, $2::pg_catalog.oid, 'UPDATE') AND pg_catalog.has_table_privilege(r.oid, $2::pg_catalog.oid, 'DELETE') AND pg_catalog.has_table_privilege(r.oid, $2::pg_catalog.oid, 'TRUNCATE'))
				FROM pg_catalog.pg_roles r WHERE r.rolname = $1::pg_catalog.text), false)`, actor, v.f.Oid).Scan(&allowed)
		}); err != nil {
			return task.Task{}, err
		}
		if !allowed {
			return task.Task{}, problem.New(problem.Forbidden, "The role cannot read, insert into, update, delete from and truncate the table, so it cannot have it reloaded.")
		}
	}
	if len(plan.Refusals) > 0 {
		r := plan.Refusals[0]
		return task.Task{}, problem.New(problem.Code(r.Code), r.Detail)
	}
	reload, err := newNonce()
	if err != nil {
		return task.Task{}, err
	}
	in := tableRevertInput{Database: req.Database, Schema: req.Schema, Table: req.Table, TableClass: row.TableClass, Snapshot: row.ID, KeepBefore: keep, ReloadID: reload,
		Acknowledge: req.Acknowledge, Actor: actor}
	if keep {
		if in.BeforeNonce, err = newNonce(); err != nil {
			return task.Task{}, err
		}
		if in.Before, err = o.nextTableSnapshotID(ctx); err != nil {
			return task.Task{}, err
		}
	}
	return o.StartTask(ctx, KindTableSnapshotRevert, "table", tableSubject(req.Database, req.Schema, req.Table), in, actor)
}

// ---------------------------------------------------------------- the steps of table.snapshot.revert (15.4)

func (o *Ops) trInputOf(env *task.Env) (tableRevertInput, error) { return o.trInputOfTask(env.Task) }

func (o *Ops) trInputOfTask(t task.Task) (tableRevertInput, error) {
	in, err := inputOf[tableRevertInput](t)
	if err != nil {
		return in, err
	}
	bad := !dbNameRE.MatchString(in.Database) || protectedDB[in.Database] || in.Schema == "" || in.Table == "" || in.Snapshot < 1 || !nonceFormat(in.ReloadID) ||
		(in.TableClass != tsClassOrdinary && in.TableClass != tsClassReference && in.TableClass != tsClassDistributed) ||
		(in.KeepBefore && (in.Before < 1 || !nonceFormat(in.BeforeNonce)))
	if bad {
		return in, closureErr(problem.ValidationFailed, false, "the task input names no table that can be gone back")
	}
	return in, nil
}

// trMarkerCommitted reads the marker of the reload from the comment of the snapshot table: the transaction wrote it as its last statement, so it is there if and only if the
// reload committed.
func (o *Ops) trMarkerCommitted(ctx context.Context, in tableRevertInput, snapTable string) (bool, error) {
	var comment string
	err := o.asServiceRO(ctx, in.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT coalesce((SELECT pg_catalog.obj_description(c.oid, 'pg_class') FROM pg_catalog.pg_class c WHERE c.relnamespace = $1::pg_catalog.text::pg_catalog.regnamespace AND c.relname = $2::pg_catalog.text), '')`,
			SnapshotSchema, snapTable).Scan(&comment)
	})
	if err != nil {
		return false, err
	}
	var d snapshotComment
	return json.Unmarshal([]byte(comment), &d) == nil && d.ReloadedBy == in.ReloadID, nil
}

func (o *Ops) trSnapshotRow(ctx context.Context, in tableRevertInput) (tableSnapshotRow, error) {
	return o.tableSnapshotRow(ctx, in.Database, in.Schema, in.Table, in.Snapshot)
}

// trStepCheck is "Check the request": the refusals again, because the world may have changed since the request was made. A reload that has already committed (a task that
// is resumed) has nothing to check.
func (o *Ops) trStepCheck(ctx context.Context, env *task.Env) error {
	in, err := o.trInputOf(env)
	if err != nil {
		return err
	}
	row, err := o.trSnapshotRow(ctx, in)
	if err != nil {
		return closureErr(problem.NotFound, false, "the snapshot %d of %s.%s does not exist", in.Snapshot, in.Schema, in.Table)
	}
	if done, err := o.trMarkerCommitted(ctx, in, row.SnapshotTable); err != nil {
		return err
	} else if done {
		return env.SetDetail(ctx, "the reload has already committed")
	}
	s, err := o.tableSnapshotsEnabled(ctx)
	if err != nil {
		return closureErr(problem.CloneSnapshotDisabled, false, "snapshots of tables are turned off")
	}
	if err := o.requireDatabase(ctx, in.Database); err != nil {
		return closureErr(problem.NotFound, false, "the database %s does not exist", in.Database)
	}
	// A resumed task counts the row of its own kept state: that is not a refusal of the limit.
	resumed := in.KeepBefore && o.tsRowExists(ctx, in.Before)
	plan, _, err := o.tableRevertPlanOf(ctx, in.Database, in.Schema, in.Table, row, s, in.KeepBefore, in.Acknowledge)
	if err != nil {
		return err
	}
	for _, r := range plan.Refusals {
		if resumed && (r.Code == string(problem.SnapshotLimit) || r.Code == string(problem.InsufficientDisk)) {
			continue
		}
		return closureErr(problem.Code(r.Code), false, "%s", r.Detail)
	}
	return env.SetDetail(ctx, fmt.Sprintf("%s.%s is %d bytes; the lock is about %d seconds", in.Schema, in.Table, plan.Bytes, plan.Lock.EstimatedSeconds))
}

// trStepBefore is "Make the table for the state before": the row and the empty table of the kept state, made before the transaction and filled inside it (15.3). A table that was
// made by an earlier run is left as it is.
func (o *Ops) trStepBefore(ctx context.Context, env *task.Env) error {
	in, err := o.trInputOf(env)
	if err != nil {
		return err
	}
	if !in.KeepBefore {
		return env.SetDetail(ctx, "the state before is not kept")
	}
	row, err := o.trSnapshotRow(ctx, in)
	if err != nil {
		return closureErr(problem.NotFound, false, "the snapshot %d does not exist", in.Snapshot)
	}
	if done, err := o.trMarkerCommitted(ctx, in, row.SnapshotTable); err != nil {
		return err
	} else if done {
		return nil
	}
	if err := o.tsMake(ctx, in.beforeInput(), env.Task.ID); err != nil {
		return err
	}
	return env.SetDetail(ctx, "the state before goes to "+SnapshotSchema+"."+tableSnapshotName(in.Before, in.BeforeNonce))
}

// reloadSQL are the statements of the transaction (15.3) for a table, made from the columns the table has now.
type reloadSQL struct {
	src, snap, before string
	cols              []trColumn // the columns the statements were made from
	keep              string     // the columns of the kept copy: every column, a generated one holds its value
	load              string     // the columns of the reload: none that is generated
	overriding        string
}

func buildReloadSQL(in tableRevertInput, snapTable string, cols []trColumn) reloadSQL {
	q := reloadSQL{src: sourceTableName(in.Schema, in.Table), snap: snapshotTableName(snapTable)}
	if in.KeepBefore {
		q.before = snapshotTableName(tableSnapshotName(in.Before, in.BeforeNonce))
	}
	var all, load []string
	for _, c := range cols {
		id := pgx.Identifier{c.Name}.Sanitize()
		all = append(all, id)
		if !c.Generated {
			load = append(load, id)
		}
		if c.Identity {
			q.overriding = " OVERRIDING SYSTEM VALUE"
		}
	}
	q.cols = cols
	q.keep, q.load = strings.Join(all, ", "), strings.Join(load, ", ")
	return q
}

// safeCause says why a statement failed without leaking what firstSentence hides: the message and the SQLSTATE of the server (never its detail, which names the values of a
// row), or a word for an error that is not the server's.
func safeCause(err error) string {
	var pe *pgconn.PgError
	switch {
	case errors.As(err, &pe):
		return fmt.Sprintf("%s (SQLSTATE %s)", pe.Message, pe.Code)
	case errors.Is(err, context.DeadlineExceeded):
		return "a time limit passed"
	case errors.Is(err, context.Canceled):
		return "the request was cancelled"
	}
	return "the connection to the server failed"
}

func lockBusy(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "55P03"
}

// reloadError turns the error of a statement of the transaction into the error of the task (15.3): a constraint that the old rows violate is restore_violates_constraints, a hold
// that ran past the limit is a stop with the table as it was, anything else may be tried again because the transaction rolled back.
func reloadError(err error, holdOver bool, maxHold int) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		if strings.HasPrefix(pe.Code, "23") {
			// the message of the server, never its detail (the detail names the values of the row)
			return closureErr(problem.RestoreViolatesConstraints, false, "the rows of the snapshot do not fit the table now, and nothing was changed: %s", pe.Message)
		}
		if pe.Code == "57014" && holdOver {
			return closureErr(problem.Unprocessable, false, "the reload ran longer than tableSnapshots.maxLockHoldSeconds (%d) and was stopped; the table is as it was", maxHold)
		}
	}
	if holdOver {
		return closureErr(problem.Unprocessable, false, "the reload ran longer than tableSnapshots.maxLockHoldSeconds (%d) and was stopped; the table is as it was", maxHold)
	}
	var ce *closureError
	if errors.As(err, &ce) {
		return err
	}
	return closureErr(problem.Unprocessable, true, "the table could not be reloaded and was not changed: %s", safeCause(err))
}

// reloadOnce is one attempt of the transaction of 15.3: the lock first, the marker, the kept copy, the TRUNCATE, the reload, the check of the count, the marker, the commit. It returns
// done = true when the marker says that an earlier run committed (nothing is changed then), and a retryable lockBusy error when the lock was not got in time.
func (o *Ops) reloadOnce(ctx context.Context, c *pgx.Conn, in tableRevertInput, row tableSnapshotRow, q reloadSQL, s clonesnap.Settings) (done bool, err error) {
	maxHold := s.TableSnapshots.MaxLockHoldSeconds
	if o.reloadHook != nil {
		o.reloadHook("beforeLock")
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		return false, closureErr(problem.ServerUnreachable, true, "the service role cannot start a transaction now")
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL lock_timeout = '%dms'`, reloadLockTimeoutMs)); err != nil {
		return false, err
	}
	if maxHold > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`SET LOCAL statement_timeout = '%ds'`, maxHold)); err != nil {
			return false, err
		}
	}
	// The lock, first (15.3): a copy made before it would miss the row that is committed while the copy is read.
	if in.TableClass == tsClassOrdinary {
		_, err = tx.Exec(ctx, `LOCK TABLE `+q.src+` IN ACCESS EXCLUSIVE MODE`)
	} else {
		_, err = tx.Exec(ctx, `SELECT kingres.lock_table_everywhere($1::pg_catalog.text::pg_catalog.regclass, 200)`, q.src)
	}
	if err != nil {
		return false, err
	}
	// From here the hold is bounded as a whole, not by the timer of each statement.
	hold := ctx
	if maxHold > 0 {
		var cancel context.CancelFunc
		hold, cancel = context.WithTimeout(ctx, time.Duration(maxHold)*time.Second)
		defer cancel()
	}
	if o.reloadHook != nil {
		o.reloadHook("locked")
	}
	fail := func(err error) (bool, error) {
		return false, reloadError(err, hold.Err() != nil && ctx.Err() == nil, maxHold)
	}
	var comment string
	if err := tx.QueryRow(hold, `SELECT coalesce(pg_catalog.obj_description($1::pg_catalog.text::pg_catalog.regclass, 'pg_class'), '')`, q.snap).Scan(&comment); err != nil {
		return fail(err)
	}
	var doc snapshotComment
	if err := json.Unmarshal([]byte(comment), &doc); err != nil || doc.ID != in.Snapshot {
		return false, closureErr(problem.SnapshotNotReady, false, "the comment of the table of the snapshot does not name snapshot %d", in.Snapshot)
	}
	if doc.ReloadedBy == in.ReloadID {
		return true, nil // an earlier run committed: the table is reloaded, and this transaction ends with a rollback of nothing
	}
	// The statements were made from the columns that were read before the lock: a column added or changed in between would be reset, or lost from the kept copy.
	if now, err := readColumns(hold, tx, in.Schema, in.Table); err != nil {
		return fail(err)
	} else if !sameColumns(q.cols, now) {
		return false, closureErr(problem.TableChanged, false, "the columns of %s.%s changed while the going back waited for the lock (%s): nothing was changed", in.Schema, in.Table, strings.Join(columnDiff(q.cols, now), "; "))
	}
	// The triggers, rules and code of the table again: what was checked before the lock may have changed.
	if err := reloadCodeNow(hold, tx, in.Schema, in.Table); err != nil {
		return fail(err)
	}
	if in.KeepBefore {
		var n0, n1 int64
		if err := tx.QueryRow(hold, `SELECT count(*)::pg_catalog.int8 FROM `+q.src).Scan(&n0); err != nil {
			return fail(err)
		}
		if _, err := tx.Exec(hold, `INSERT INTO `+q.before+` (`+q.keep+`) SELECT `+q.keep+` FROM `+q.src); err != nil {
			return fail(err)
		}
		if err := tx.QueryRow(hold, `SELECT count(*)::pg_catalog.int8 FROM `+q.before).Scan(&n1); err != nil {
			return fail(err)
		}
		if n0 != n1 {
			return false, closureErr(problem.RestoreCountMismatch, false, "the kept copy holds %d rows and the table %d: nothing was changed", n1, n0)
		}
	}
	if _, err := tx.Exec(hold, `TRUNCATE TABLE `+q.src); err != nil {
		return fail(err)
	}
	if _, err := tx.Exec(hold, `INSERT INTO `+q.src+` (`+q.load+`)`+q.overriding+` SELECT `+q.load+` FROM `+q.snap); err != nil {
		return fail(err)
	}
	var got int64
	if err := tx.QueryRow(hold, `SELECT count(*)::pg_catalog.int8 FROM `+q.src).Scan(&got); err != nil {
		return fail(err)
	}
	if row.Rows == nil || got != *row.Rows {
		want := int64(-1)
		if row.Rows != nil {
			want = *row.Rows
		}
		return false, closureErr(problem.RestoreCountMismatch, false, "the table holds %d rows after the reload and the snapshot recorded %d: nothing was changed", got, want)
	}
	doc.ReloadedBy = in.ReloadID
	marked, _ := json.Marshal(doc)
	if _, err := tx.Exec(hold, `COMMENT ON TABLE `+q.snap+` IS `+quoteLiteral(string(marked))); err != nil {
		return fail(err)
	}
	if o.reloadHook != nil {
		o.reloadHook("beforeCommit")
	}
	if hold.Err() != nil {
		return fail(hold.Err())
	}
	committed = true
	if err := tx.Commit(ctx); err != nil {
		// The outcome is unknown: the marker of the next run tells (it reads the comment after it has the lock).
		return false, closureErr(problem.Unprocessable, true, "the transaction of the reload ended without an answer: %s", safeCause(err))
	}
	return false, nil
}

// trStepReload is "Reload the table": the transaction, tried again while the lock is busy until tableSnapshots.lockWaitSeconds is over. The mark that follows the commit is the
// point of no return.
func (o *Ops) trStepReload(ctx context.Context, env *task.Env) error {
	in, err := o.trInputOf(env)
	if err != nil {
		return err
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return err
	}
	row, err := o.trSnapshotRow(ctx, in)
	if err != nil {
		return closureErr(problem.NotFound, false, "the snapshot %d does not exist", in.Snapshot)
	}
	if o.Service == nil {
		return errors.New("this server has no managed instance")
	}
	c, err := o.Service.ServiceConn(ctx, in.Database)
	if err != nil {
		return closureErr(problem.ServerUnreachable, true, "the service role cannot connect to the database now")
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	cols, err := readColumns(ctx, c, in.Schema, in.Table)
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		return closureErr(problem.TableChanged, false, "the table %s.%s has no columns or does not exist", in.Schema, in.Table)
	}
	q := buildReloadSQL(in, row.SnapshotTable, cols)
	deadline := time.Now().Add(time.Duration(s.TableSnapshots.LockWaitSeconds) * time.Second)
	for {
		// done (an earlier run committed) and a fresh commit are the same for what follows: the table is reloaded.
		if _, err := o.reloadOnce(ctx, c, in, row, q, s); err == nil {
			break
		} else if lockBusy(err) {
			if time.Now().After(deadline) {
				return closureErr(problem.SourceBusy, false, "the table could not be locked within tableSnapshots.lockWaitSeconds (%d): %s", s.TableSnapshots.LockWaitSeconds, safeCause(err))
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(reloadRetryPause):
			}
		} else {
			return err
		}
	}
	if err := env.SetMark(ctx, trReloadMark(in)); err != nil {
		return err
	}
	// Statistics of the new rows, best effort: a table that is busy again does not fail the going back.
	ac, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	_, _ = c.Exec(ac, `ANALYZE `+q.src)
	return env.SetDetail(ctx, "the table is reloaded from snapshot "+strconv.FormatInt(in.Snapshot, 10))
}

// trStepVerify is "Check the table": the marker is there and the rows are the rows of the snapshot.
func (o *Ops) trStepVerify(ctx context.Context, env *task.Env) error {
	in, err := o.trInputOf(env)
	if err != nil {
		return err
	}
	row, err := o.trSnapshotRow(ctx, in)
	if err != nil {
		return closureErr(problem.NotFound, false, "the snapshot %d does not exist", in.Snapshot)
	}
	ok, err := o.trMarkerCommitted(ctx, in, row.SnapshotTable)
	if err != nil {
		return err
	}
	if !ok {
		return closureErr(problem.Unprocessable, false, "the reload has no mark in the snapshot table: it did not commit")
	}
	var got int64
	if err := o.asServiceRO(ctx, in.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*)::pg_catalog.int8 FROM `+sourceTableName(in.Schema, in.Table)).Scan(&got)
	}); err != nil {
		return err
	}
	if row.Rows != nil && got != *row.Rows {
		// Writers may have come back since the commit; the count of the transaction was the check, so this is a note and not a failure.
		return env.SetDetail(ctx, fmt.Sprintf("the table holds %d rows now (the snapshot has %d: writers have come back)", got, *row.Rows))
	}
	return env.SetDetail(ctx, fmt.Sprintf("the table holds %d rows", got))
}

// trFinalizeBefore makes the kept state a snapshot: its rows and bytes are read, the comment is the finished document, the row is ready. It is idempotent.
func (o *Ops) trFinalizeBefore(ctx context.Context, in tableRevertInput, taskID int64) error {
	if !in.KeepBefore {
		return nil
	}
	b := in.beforeInput()
	phys := b.physical()
	var state string
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state FROM kingres_cp.table_snapshot WHERE id = $1`, in.Before).Scan(&state)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || state == clonesnap.SnapshotReady {
		return err
	}
	var rows, bytes int64
	snap := snapshotTableName(phys)
	if err := o.asServiceRO(ctx, in.Database, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*)::pg_catalog.int8 FROM `+snap).Scan(&rows); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT CASE WHEN c.relkind = 'p' THEN (SELECT coalesce(sum(pg_catalog.pg_total_relation_size(t.relid)), 0) FROM pg_catalog.pg_partition_tree(c.oid) t WHERE t.isleaf)
			ELSE pg_catalog.pg_total_relation_size(c.oid) END::pg_catalog.int8 FROM pg_catalog.pg_class c WHERE c.oid = $1::pg_catalog.text::pg_catalog.regclass`, snap).Scan(&bytes)
	}); err != nil {
		return err
	}
	var sig string
	var oid uint32
	if err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT signature, bound_table_oid::pg_catalog.oid FROM kingres_cp.table_snapshot WHERE id = $1`, in.Before).Scan(&sig, &oid)
	}); err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Second)
	was, err := o.snapshotCommentOf(ctx, in.Database, phys)
	if err != nil {
		return err
	}
	doc, _ := json.Marshal(snapshotComment{ID: in.Before, Schema: in.Schema, Table: in.Table, Label: b.Label, Class: in.TableClass, Signature: sig, BoundOid: oid, TakenAt: &now, TakenBy: in.Actor, Rows: &rows, Bytes: &bytes,
		Layout: was.Layout, PartDigest: was.PartDigest, PartCount: was.PartCount})
	if err := o.asService(ctx, in.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `COMMENT ON TABLE `+snap+` IS `+quoteLiteral(string(doc)))
		return err
	}); err != nil {
		return err
	}
	return o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.table_snapshot SET state = 'ready', rows_total = $2, bytes_total = $3, taken_at = $4 WHERE id = $1`, in.Before, rows, bytes, now)
		return err
	})
}

// trStepRecord is "Record the going back": the kept state is a snapshot, and the audit event of the end.
func (o *Ops) trStepRecord(ctx context.Context, env *task.Env) error {
	in, err := o.trInputOf(env)
	if err != nil {
		return err
	}
	if err := o.trFinalizeBefore(ctx, in, env.Task.ID); err != nil {
		return err
	}
	o.auditEnd(ctx, "revertTableToSnapshot", "table", tableSubject(in.Database, in.Schema, in.Table), in.Actor, env.Task.ID, true,
		map[string]any{"database": in.Database, "table": in.Schema + "." + in.Table, "snapshot": in.Snapshot, "before": in.Before, "phase": "finished"})
	if in.KeepBefore {
		return env.SetDetail(ctx, fmt.Sprintf("%s.%s is back at snapshot %d; the state before is snapshot %d", in.Schema, in.Table, in.Snapshot, in.Before))
	}
	return env.SetDetail(ctx, fmt.Sprintf("%s.%s is back at snapshot %d", in.Schema, in.Table, in.Snapshot))
}

// trOnFail is the OnFail hook: a going back that did not commit leaves the table as it was, and the table of the kept state is dropped with its row; a going back that did
// commit keeps the kept state (it is the only copy of what was replaced).
func (o *Ops) trOnFail(ctx context.Context, t task.Task) {
	in, err := o.trInputOfTask(t)
	if err != nil {
		return
	}
	bg := context.WithoutCancel(ctx)
	committed := t.Mark != ""
	unknown := false // the marker could not be read: the outcome is not known, as with task.MarkUnreadable
	if t.Mark == task.MarkUnreadable {
		unknown = true
	}
	if !committed {
		if row, err := o.trSnapshotRow(bg, in); err != nil {
			unknown = true
		} else if ok, err := o.trMarkerCommitted(bg, in, row.SnapshotTable); err != nil {
			unknown = true
		} else if ok {
			committed = true
		}
	}
	o.auditEnd(bg, "revertTableToSnapshot", "table", tableSubject(in.Database, in.Schema, in.Table), in.Actor, t.ID, committed,
		map[string]any{"database": in.Database, "table": in.Schema + "." + in.Table, "snapshot": in.Snapshot, "before": in.Before, "phase": "finished"})
	if !in.KeepBefore {
		return
	}
	if unknown && !committed {
		// Neither kept nor dropped: the kept copy may be the only copy of what was replaced. The row stays (creating) and the table stays; an administrator decides.
		if o.Log != nil {
			o.Log.Error("the outcome of a going back of a table is not known: its kept state is left as it is", "task", t.ID, "database", in.Database)
		}
		// The remedy is said on the row, where the console shows it: the task is over, so the delete of the snapshot (confirmed with its label) settles it.
		_ = o.asService(bg, sysdb.Database, func(tx pgx.Tx) error {
			_, err := tx.Exec(bg, `UPDATE kingres_cp.table_snapshot SET note = $2 WHERE id = $1 AND state = 'creating'`, in.Before,
				"The outcome of the going back that made this copy is not known (the task could not read it). The copy may hold the rows that were replaced: check the table, then delete this snapshot (it is not counted as finished and counts toward the limit until you do).")
			return err
		})
		return
	}
	if committed {
		if err := o.trFinalizeBefore(bg, in, t.ID); err != nil && o.Log != nil {
			o.Log.Error("the kept state of a going back could not be recorded", "task", t.ID, "database", in.Database, "error", err)
		}
		return
	}
	if err := o.dropSnapshotTable(bg, in.Database, tableSnapshotName(in.Before, in.BeforeNonce)); err != nil {
		if o.Log != nil {
			o.Log.Error("the table of the kept state of a failed going back could not be dropped", "task", t.ID, "database", in.Database, "error", err)
		}
		return
	}
	_ = o.asService(bg, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(bg, `DELETE FROM kingres_cp.table_snapshot WHERE id = $1 AND state = 'creating'`, in.Before)
		return err
	})
}
