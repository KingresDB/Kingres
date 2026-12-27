// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The end of an incoming transfer (design section 11, "Level, the cutover and the finish"): the steps of transfer.in.cutover and transfer.in.finish.

// detailLevel is the state detail of a cutover that has reached the level: the runtime stops the receiver and the applier while it is set.
const detailLevel = "level"

// detailRenaming is the detail from the start of the rename of the private database on the servers; detailRenamed when it is done on all of them.
const detailRenaming = "renaming"

// cutoverPoll is how long the wait for the level sleeps between two readings.
var cutoverPoll = 2 * time.Second

func (s liveInSteps) flushLSN(ctx context.Context, r liveInRecord) (uint64, error) {
	sc, _, err := s.src.openSQL(ctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return 0, err
	}
	defer func() { _ = sc.Close(context.WithoutCancel(ctx)) }()
	var t string
	if err := sc.QueryRow(ctx, `SELECT pg_current_wal_flush_lsn()::text`).Scan(&t); err != nil {
		return 0, err
	}
	l, err := pgoutput.ParseLSN(t)
	return uint64(l), err
}

func (s liveInSteps) appliedLSN(ctx context.Context, id int64, priv string) (uint64, error) {
	c, err := s.o.IncomingServiceConn(ctx, priv)
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var t string
	if err := c.QueryRow(ctx, `SELECT commit_lsn::text FROM kingres_transfer.progress WHERE transfer_id = $1`, id).Scan(&t); err != nil {
		return 0, err
	}
	l, err := pgoutput.ParseLSN(t)
	return uint64(l), err
}

// CutLevel implements InSteps: the state becomes cutover (the stream goes on), the position F of the source is read, and the step waits until the progress row has
// reached it (a heartbeat of the stream moves the row on a quiet source) and F, read again, is reached too. Then the stream is stopped.
func (s liveInSteps) CutLevel(ctx context.Context, id int64, _ livetransfer.TaskInput) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	if err := s.requireTarget(ctx, id, priv); err != nil {
		return err
	}
	switch r.State {
	case livetransfer.StateStreaming:
		if moved, err := s.rec.Move(ctx, id, livetransfer.StateStreaming, livetransfer.StateCutover, ""); err != nil || !moved {
			if err != nil {
				return err
			}
			return livetransfer.ErrNotStreaming
		}
	case livetransfer.StateCutover:
		// asked again (after a failed verification, or a cancel): the stream is started again; the detail is cleared in the same statement that checks the state (review, CutLevel)
		if err := setCutoverDetail(ctx, s.rec, id, ""); err != nil {
			return err
		}
	default:
		return livetransfer.ErrNotStreaming
	}
	set, err := s.settings(ctx)
	if err != nil {
		return err
	}
	wait := time.Duration(set.CutoverWaitMinutes) * time.Minute
	if wait <= 0 {
		wait = 30 * time.Minute
	}
	deadline := time.Now().Add(wait)
	var lag int64
	for {
		f, err := s.flushLSN(ctx, r)
		if err != nil {
			return err
		}
		got, err := s.appliedLSN(ctx, id, priv)
		if err != nil {
			return err
		}
		if got >= f {
			// read again: a write that reached the source after F shows up as a later position
			f2, err := s.flushLSN(ctx, r)
			if err != nil {
				return err
			}
			if got2, err := s.appliedLSN(ctx, id, priv); err == nil && got2 >= f2 {
				break
			}
		} else {
			lag = int64(f - got)
		}
		if time.Now().After(deadline) {
			return problem.New(problem.CutoverNotLevel, fmt.Sprintf("The stream did not reach the position of the source in time; the lag is %d bytes.", lag))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(cutoverPoll):
		}
	}
	// the level: the applier stops
	if err := setCutoverDetail(ctx, s.rec, id, detailLevel); err != nil {
		return err
	}
	if s.rt != nil {
		return s.rt.waitStopped(ctx, id, 90*time.Second)
	}
	return nil
}

// setCutoverDetail changes the detail of a transfer in the state cutover in ONE statement that holds the state (a Move from cutover to cutover): an abandon or a pause that came in
// meanwhile is not overwritten, and there is no moment between a clearing of the detail and a move in which a stopped run could find the transfer half changed.
func setCutoverDetail(ctx context.Context, rec interface {
	Move(ctx context.Context, id int64, from, to, detail string) (bool, error)
}, id int64, detail string) error {
	moved, err := rec.Move(ctx, id, livetransfer.StateCutover, livetransfer.StateCutover, detail)
	if err != nil {
		return err
	}
	if !moved {
		return livetransfer.ErrNotStreaming
	}
	return nil
}

var fkRe = regexp.MustCompile(`(?is)^\s*ALTER\s+TABLE\s+(?:ONLY\s+)?((?:"(?:[^"]|"")+"|[^\s".]+)(?:\.(?:"(?:[^"]|"")+"|[^\s".]+))?)\s+ADD\s+CONSTRAINT\s+("(?:[^"]|"")+"|[A-Za-z_][A-Za-z0-9_$]*)\s+FOREIGN\s+KEY`)

// CutKeys implements InSteps: every foreign key is made NOT VALID (the rows were copied at different instants and the applier ran as origin), then validated one at a
// time, as the requesting role through the router. A violation names the constraint and stops the cutover; the stream is restarted when the cutover is asked again.
func (s liveInSteps) CutKeys(ctx context.Context, id int64, in livetransfer.TaskInput) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if len(r.Progress.Structure.ForeignKeys) == 0 {
		return nil
	}
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	if err := s.requireTarget(ctx, id, priv); err != nil {
		return err
	}
	conn, err := s.o.IncomingRoleConn(ctx, priv, r.Options.Role)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	type fk struct {
		table, name, sql string
		sourceNotValid   bool // the source itself had the key NOT VALID: it stays so (review M7)
	}
	var fks []fk
	for _, st := range r.Progress.Structure.ForeignKeys {
		m := fkRe.FindStringSubmatch(st)
		if m == nil {
			return errors.New("a foreign key of the structure is not understood")
		}
		sql := strings.TrimRight(strings.TrimSpace(st), "; \n")
		nv := strings.HasSuffix(strings.ToUpper(sql), "NOT VALID")
		if !nv {
			sql += "\n NOT VALID"
		}
		fks = append(fks, fk{m[1], m[2], sql, nv})
	}
	var all []string
	for _, f := range fks {
		all = append(all, f.sql)
	}
	if _, err := s.o.IncomingRunStatements(ctx, conn, priv, "foreign keys", strings.Join(all, ";\n")+";\n", nil, true); err != nil {
		return err
	}
	var left []string
	for _, f := range fks {
		if f.sourceNotValid {
			continue
		}
		if _, err := conn.Exec(ctx, "ALTER TABLE "+f.table+" VALIDATE CONSTRAINT "+f.name); err != nil {
			code := "foreign_key_not_valid"
			var pe interface{ SQLState() string }
			isViolation := errors.As(err, &pe) && pe.SQLState() == "23503"
			if isViolation {
				code = "foreign_key_violation"
			}
			// The administrator may accept the violation of one named key (design section 13): the key stays NOT VALID, new rows are still checked against it.
			if isViolation && acknowledgedNotValid(in.Acknowledge, f.name) {
				left = append(left, unquoteIdent(f.name))
				continue
			}
			_ = s.rec.SetDetail(context.WithoutCancel(ctx), id, code+": "+f.name)
			msg := fmt.Sprintf("The foreign key %s of %s cannot be validated (%s); fix the rows, abandon the transfer", f.name, f.table, code)
			if isViolation {
				msg += " or ask for the cutover again with the acknowledgement " + notValidPrefix + unquoteIdent(f.name)
			}
			return problem.New(problem.Conflict, msg+".")
		}
	}
	return s.rec.SetNotValid(ctx, id, left)
}

// notValidPrefix starts the acknowledgement of a foreign key that stays NOT VALID.
const notValidPrefix = "not_valid_constraints:"

func unquoteIdent(n string) string {
	if len(n) >= 2 && n[0] == '"' && n[len(n)-1] == '"' {
		return strings.ReplaceAll(n[1:len(n)-1], `""`, `"`)
	}
	return n
}

func acknowledgedNotValid(acks []string, name string) bool {
	want := notValidPrefix + unquoteIdent(name)
	for _, a := range acks {
		if a == want {
			return true
		}
	}
	return false
}

var sessionFormats = []string{"SET DateStyle = 'ISO'", "SET IntervalStyle = 'postgres'", "SET extra_float_digits = 3", "SET bytea_output = 'hex'", "SET TimeZone = 'UTC'"}

// tableDigest is the count and, for checksums, the sum of the hash of every row as text under the fixed formats.
func tableDigest(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, schema, name string, cols []string, checksums bool) (int64, string, error) {
	tbl, err := sqlx.QualifiedIdent(schema, name)
	if err != nil {
		return 0, "", err
	}
	sum := "'0'"
	if checksums {
		var cl []string
		for _, c := range cols {
			id, err := sqlx.NewIdent(c)
			if err != nil {
				return 0, "", err
			}
			cl = append(cl, id.String())
		}
		sum = "coalesce(sum(hashtextextended(ROW(" + strings.Join(cl, ", ") + ")::text, 0)), 0)::text"
	}
	var n int64
	var h string
	err = q.QueryRow(ctx, "SELECT count(*)::int8, "+sum+" FROM "+tbl.String()).Scan(&n, &h)
	return n, h, err
}

// CutVerify implements InSteps: the counts (and, in the mode checksums, the checksums) of every table on the source and in the cluster. There is no way to skip it.
func (s liveInSteps) CutVerify(ctx context.Context, id int64, in livetransfer.TaskInput) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	if err := s.requireTarget(ctx, id, priv); err != nil {
		return err
	}
	mode := in.Verification
	if mode != livetransfer.VerifyChecksums {
		mode = livetransfer.VerifyCounts
	}
	sc, _, err := s.src.openSQL(ctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return err
	}
	defer func() { _ = sc.Close(context.WithoutCancel(ctx)) }()
	tc, err := s.o.IncomingRoleConn(ctx, priv, r.Options.Role)
	if err != nil {
		return err
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	for _, q := range sessionFormats {
		if _, err := sc.Exec(ctx, q); err != nil {
			return err
		}
		if _, err := tc.Exec(ctx, q); err != nil {
			return err
		}
	}
	if _, err := sc.Exec(ctx, "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY"); err != nil {
		return err
	}
	var differ []string
	for _, t := range r.Tables {
		q := t.Schema + "." + t.Name
		cols := r.Progress.Columns[q]
		sn, sh, err := tableDigest(ctx, sc, t.Schema, t.Name, cols, mode == livetransfer.VerifyChecksums)
		if err != nil {
			return err
		}
		tn, th, err := tableDigest(ctx, tc, t.Schema, t.Name, cols, mode == livetransfer.VerifyChecksums)
		if err != nil {
			return err
		}
		if sn != tn || sh != th {
			differ = append(differ, q)
		}
	}
	_, _ = sc.Exec(context.WithoutCancel(ctx), "ROLLBACK")
	if len(differ) > 0 {
		sort.Strings(differ)
		_ = s.rec.SetDetail(context.WithoutCancel(ctx), id, "verification_failed")
		return problem.New(problem.Conflict, "verification_failed: the tables differ: "+strings.Join(differ, ", ")+". The writers of the source can be started again; ask for the cutover again or abandon the transfer.")
	}
	if err := s.requireTarget(ctx, id, priv); err != nil {
		return err
	}
	if moved, err := s.rec.Move(ctx, id, livetransfer.StateCutover, livetransfer.StateFinishing, ""); err != nil {
		return err
	} else if !moved {
		return problem.New(problem.TransferNotReady, "The transfer is not in the cutover any more.")
	}
	return nil
}

// quietVerdict says what the quiet re-check found: pending is the number of transactions of the published tables that committed on the source above the level, open the
// number of transactions that are open on the source database and wrote (they would commit after the slot is gone). back is true when the transfer must go back to the
// cutover so that the stream applies what is pending; a transaction that is only open is waited for (the administrator stops the writer, the finish is asked again).
func quietVerdict(pending, open int64) (refuse, back bool, reason string) {
	switch {
	case pending > 0:
		return true, true, fmt.Sprintf("writers_active: %d transaction(s) of the published tables committed on the source after the level that the cutover proved. The stream will apply them; stop every writer of the source and ask for the cutover again, or abandon the transfer.", pending)
	case open > 0:
		return true, false, fmt.Sprintf("writers_active: %d transaction(s) that wrote are open on the source database. Stop or end them; the finish is tried again by itself, or abandon the transfer.", open)
	}
	return false, false, ""
}

// sourceQuiet reads, on a fresh connection, what happened on the source above level: the commits that the slot has not delivered (a peek does not move the slot) and the open
// writers.
func (s liveInSteps) sourceQuiet(ctx context.Context, r liveInRecord, level uint64) (pending, open int64, err error) {
	sc, _, err := s.src.openSQL(ctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = sc.Close(context.WithoutCancel(ctx)) }()
	slot, _ := livetransfer.SourceMainSlot(r.ID)
	lvl := livetransfer.LSN(level).String()
	// a commit message (C) carries the end of its commit as lsn; the transfer proved the level at the end of the last commit it applied
	q := "SELECT count(*) FROM pg_catalog.pg_logical_slot_peek_binary_changes($1, NULL, NULL, 'proto_version', '1', 'publication_names', $2) WHERE get_byte(data, 0) = 67 AND lsn > $3::pg_catalog.pg_lsn"
	pubs := strings.Join(r.publicationNames(), ",")
	for i := 0; ; i++ {
		err = sc.QueryRow(ctx, q, slot, pubs, lvl).Scan(&pending)
		var pe interface{ SQLState() string }
		if err == nil || !errors.As(err, &pe) || pe.SQLState() != "55006" || i >= 20 {
			break // 55006: the slot is still held by the stopping walsender
		}
		select {
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if err != nil {
		return 0, 0, err
	}
	// an open writer holds the exclusive lock of its transaction id and a lock on a relation of this database; pg_locks, unlike pg_stat_activity, shows every session to every role
	err = sc.QueryRow(ctx, `SELECT (SELECT count(DISTINCT t.pid) FROM pg_catalog.pg_locks t JOIN pg_catalog.pg_locks r ON r.pid = t.pid AND r.locktype = 'relation' AND r.database = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database())
			WHERE t.locktype = 'transactionid' AND t.mode = 'ExclusiveLock' AND t.granted AND t.pid <> pg_backend_pid())
		+ (SELECT count(*) FROM pg_catalog.pg_prepared_xacts WHERE database = current_database())`).Scan(&open)
	return pending, open, err
}

// FinQuiet implements InSteps: the first step of the finish, while the progress row still exists. The transfer proved the level at the cutover, and the verification and the
// finish come minutes later; a writer that was not stopped, or a transaction that was open, would be lost when the slot goes. Nothing is final before this step passes.
func (s liveInSteps) FinQuiet(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if err := s.requireTarget(ctx, id, priv); err != nil {
		return err
	}
	if r.Progress.Quiet != "" {
		return nil // passed in an earlier try of the finish
	}
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	level, err := s.appliedLSN(ctx, id, priv)
	if err != nil {
		return err
	}
	pending, open, err := s.sourceQuiet(ctx, r, level)
	if err != nil {
		return err
	}
	if refuse, back, reason := quietVerdict(pending, open); refuse {
		_ = s.rec.SetDetail(context.WithoutCancel(ctx), id, "writers_active")
		if back {
			// the stream runs again in the cutover and applies what is pending; the cutover is asked for again after the writers are stopped
			_, _ = s.rec.Move(context.WithoutCancel(ctx), id, livetransfer.StateFinishing, livetransfer.StateCutover, "writers_active")
		}
		return problem.New(problem.CutoverNotLevel, reason)
	}
	return s.rec.SetQuiet(ctx, id, livetransfer.LSN(level).String())
}

// FinSequences implements InSteps: for every sequence of the private database, setval(seq, greatest(the source's last_value, max(owning column))) on every node.
func (s liveInSteps) FinSequences(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	if err := s.requireTarget(ctx, id, priv); err != nil {
		return err
	}
	sc, _, err := s.src.openSQL(ctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return err
	}
	rows, err := sc.Query(ctx, `SELECT schemaname::text, sequencename::text, last_value::int8, increment_by < 0, cycle FROM pg_sequences`)
	if err != nil {
		_ = sc.Close(context.WithoutCancel(ctx))
		return err
	}
	type srcSeq struct {
		last        *int64
		desc, cycle bool
	}
	src := map[string]srcSeq{}
	for rows.Next() {
		var sch, nm string
		var q srcSeq
		if err := rows.Scan(&sch, &nm, &q.last, &q.desc, &q.cycle); err != nil {
			rows.Close()
			_ = sc.Close(context.WithoutCancel(ctx))
			return err
		}
		src[sch+"."+nm] = q
	}
	rows.Close()
	_ = sc.Close(context.WithoutCancel(ctx))
	c, err := s.o.IncomingServiceConn(ctx, priv)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	trs, err := c.Query(ctx, `SELECT n.nspname::text, c.relname::text, coalesce(tn.nspname || '.' || t.relname, ''), coalesce(a.attname::text, '')
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_catalog.pg_depend d ON d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid = c.oid AND d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.deptype IN ('a', 'i')
		LEFT JOIN pg_catalog.pg_class t ON t.oid = d.refobjid
		LEFT JOIN pg_catalog.pg_namespace tn ON tn.oid = t.relnamespace
		LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid = t.oid AND a.attnum = d.refobjsubid
		WHERE c.relkind = 'S' AND n.nspname !~ '^(pg_|kingres$|kingres_|information_schema$)' ORDER BY 1, 2`)
	if err != nil {
		return err
	}
	var items []ops.IncomingSeq
	for trs.Next() {
		var it ops.IncomingSeq
		if err := trs.Scan(&it.Schema, &it.Name, &it.Table, &it.Column); err != nil {
			trs.Close()
			return err
		}
		q, known := src[it.Schema+"."+it.Name]
		switch {
		case known && q.last == nil:
			it.NeverCalled = true
		case known:
			it.Source = *q.last
		}
		it.Descending, it.Cycle = q.desc, q.cycle
		items = append(items, it)
	}
	trs.Close()
	if err := trs.Err(); err != nil {
		return err
	}
	return s.o.IncomingSequences(ctx, priv, r.Options.Role, items)
}

// FinViews implements InSteps: the materialized views that were made WITH NO DATA are filled as the requesting role, and the schema of the progress row goes (it is
// never carried to the final database).
func (s liveInSteps) FinViews(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	if err := s.requireTarget(ctx, id, priv); err != nil {
		return err
	}
	conn, err := s.o.IncomingRoleConn(ctx, priv, r.Options.Role)
	if err != nil {
		return err
	}
	rows, err := conn.Query(ctx, `SELECT schemaname::text, matviewname::text FROM pg_catalog.pg_matviews WHERE NOT ispopulated AND schemaname !~ '^(pg_|information_schema$)'`)
	if err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return err
	}
	var mvs [][2]string
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			rows.Close()
			_ = conn.Close(context.WithoutCancel(ctx))
			return err
		}
		mvs = append(mvs, [2]string{a, b})
	}
	rows.Close()
	for _, mv := range mvs {
		q, err := sqlx.QualifiedIdent(mv[0], mv[1])
		if err != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
			return err
		}
		if _, err := conn.Exec(ctx, "REFRESH MATERIALIZED VIEW "+q.String()); err != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
			return err
		}
	}
	_ = conn.Close(context.WithoutCancel(ctx))
	sc, err := s.o.IncomingServiceConn(ctx, priv)
	if err != nil {
		return err
	}
	defer func() { _ = sc.Close(context.WithoutCancel(ctx)) }()
	_, err = sc.Exec(ctx, "DROP SCHEMA IF EXISTS kingres_transfer CASCADE")
	return err
}

// FinRename implements InSteps: the commit point of the finish. After it the database has its final name; the abandon of the transfer finishes it instead of undoing it.
func (s liveInSteps) FinRename(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if err := s.requireTarget(ctx, id, priv); err != nil {
		return err
	}
	buckets := 0
	for _, t := range r.Options.Tables {
		if t.Proposal != nil && t.Proposal.Distribution != nil && t.Proposal.Distribution.BucketCount > buckets {
			buckets = t.Proposal.Distribution.BucketCount
		}
	}
	// recorded before the first server is touched: an abandon that comes in between rolls the rename forward on every server instead of dropping the private name on the others (review M6)
	if err := s.rec.SetDetail(ctx, id, detailRenaming); err != nil {
		return err
	}
	if err := s.o.IncomingRename(ctx, priv, r.Database, r.Options.Role, buckets); err != nil {
		return err
	}
	return s.rec.SetDetail(ctx, id, "renamed")
}

// FinSource implements InSteps: the slot, the publication that the transfer made, the rule; then the transfer is finished. The publication of the source's
// administrator is left, and the detail says which one to drop.
func (s liveInSteps) FinSource(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if err := s.teardownSource(ctx, r, id); err != nil {
		return err
	}
	j := s.journal(id)
	if err := livetransfer.RemoveInRules(ctx, j, livetransfer.RecordsInRules{Records: s.records}, livetransfer.RuleApplierFunc(s.o.ApplyTransferRulesEverywhere), id); err != nil {
		return err
	}
	if objs, err := j.Objects(ctx); err == nil {
		for _, o := range objs {
			if o.Kind == "database" && o.Name == priv && o.State != livetransfer.ObjDropped {
				_ = j.Mark(ctx, o, livetransfer.ObjDropped) // the private name is gone: the database has its final name
			}
		}
	}
	detail := ""
	if r.Options.SourcePublication != "" {
		detail = "drop_publication: DROP PUBLICATION " + r.Options.SourcePublication
	}
	if len(r.Progress.NotValid) > 0 {
		if detail != "" {
			detail += "; "
		}
		detail += "not_valid_constraints: " + strings.Join(r.Progress.NotValid, ", ")
	}
	moved, err := s.rec.Move(ctx, id, livetransfer.StateFinishing, livetransfer.StateFinished, detail)
	if err != nil {
		return err
	}
	if !moved {
		// abandoned meanwhile: the abandon finishes it (Teardown)
		return nil
	}
	return nil
}

// FinLedger implements InSteps: the tables that the request marked become ledger tables in the private database, as the import does it (the rows are entered as the first
// entries of a new chain), and the new chains are verified. It runs before the materialized views and the rename, so a failure leaves the private database as it was.
func (s liveInSteps) FinLedger(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	var items []ops.IncomingLedger
	for _, t := range r.Options.Tables {
		if t.State == "excluded" || t.Proposal == nil || t.Proposal.Ledger == "" {
			continue
		}
		items = append(items, ops.IncomingLedger{Schema: t.Schema, Name: t.Name, Mode: t.Proposal.Ledger})
	}
	if len(items) == 0 {
		return nil
	}
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	if err := s.requireTarget(ctx, id, priv); err != nil {
		return err
	}
	return s.o.IncomingEnableLedger(ctx, priv, r.Options.Role, items)
}
