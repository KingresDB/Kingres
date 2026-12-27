// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// liveInSteps is the work of the steps of the incoming tasks (livetransfer.InSteps) over the records, the source and the private-database calls of ops.
type liveInSteps struct {
	rec     liveInRecords
	records livetransfer.Records
	src     liveInSource
	o       *ops.Ops
	log     *slog.Logger
	// rt is the runtime that the cutover waits on (it stops the applier at the level); settings reads the live transfer settings.
	rt       *liveInRuntime
	settings func(ctx context.Context) (api.LiveTransferSettings, error)
}

var _ livetransfer.InSteps = liveInSteps{}

func (s liveInSteps) journal(id int64) livetransfer.RecordsJournal {
	return livetransfer.RecordsJournal{Records: s.records, TransferID: id}
}

func (s liveInSteps) load(ctx context.Context, id int64) (liveInRecord, string, error) {
	r, err := s.rec.Load(ctx, id)
	if err != nil {
		return r, "", err
	}
	priv, err := livetransfer.PrivateDatabaseName(r.identity())
	return r, priv, err
}

// request is the request that made the record, for the reads of the source.
func (r liveInRecord) request() livetransfer.InStartRequest {
	req := livetransfer.InStartRequest{Database: r.Database, ConnectionID: r.ConnectionID, SourceDatabase: r.Options.SourceDatabase, Acknowledge: r.Options.Acknowledge,
		SourcePublication: r.Options.SourcePublication}
	for _, t := range r.Options.Tables {
		if t.State == "excluded" {
			continue
		}
		c := livetransfer.InTableChoice{Schema: t.Schema, Name: t.Name, Kind: t.Kind}
		if t.Proposal != nil {
			c.Distribution = t.Proposal.Distribution
			c.Ledger = t.Proposal.Ledger // the ledger mode is part of the digest of the report
		}
		req.Tables = append(req.Tables, c)
	}
	return req
}

// Recheck implements InSteps: the facts of the source are read again and must give the digest of the report the start was made on.
func (s liveInSteps) Recheck(ctx context.Context, id int64) error {
	r, _, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if r.State != livetransfer.StateReady && r.State != livetransfer.StatePreparing {
		return problem.New(problem.Conflict, "The transfer is not ready to be prepared.")
	}
	got, err := s.src.read(ctx, r.request(), true)
	if err != nil {
		return err
	}
	if got.Report.Digest != r.Report.Digest {
		return problem.New(problem.PreflightStale, "The source changed since the report was read.")
	}
	return nil
}

// Private implements InSteps.
func (s liveInSteps) Private(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	j := s.journal(id)
	if err := j.Transition(ctx, livetransfer.StatePreparing, ""); err != nil {
		return err
	}
	obj := livetransfer.Object{Side: livetransfer.SideCluster, Kind: "database", Name: priv, Group: -1}
	objs, err := j.Objects(ctx)
	if err != nil {
		return err
	}
	for _, o := range objs {
		if o.Kind == obj.Kind && o.Name == priv && o.State == livetransfer.ObjCreated {
			return nil
		}
	}
	obj.State = livetransfer.ObjPlanned
	if err := j.Plan(ctx, obj); err != nil {
		return err
	}
	loc := strings.Split(r.Options.Locale, "|")
	for len(loc) < 3 {
		loc = append(loc, "")
	}
	if err := s.o.IncomingMakePrivate(ctx, ops.IncomingPrivate{Name: priv, Role: r.Options.Role, Encoding: loc[0], LcCollate: loc[1], LcCtype: loc[2], Extensions: r.Options.Extensions}); err != nil {
		return err
	}
	return j.Mark(ctx, obj, livetransfer.ObjCreated)
}

// Rules implements InSteps.
func (s liveInSteps) Rules(ctx context.Context, id int64, apply bool) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	st := livetransfer.RecordsInRules{Records: s.records}
	ap := livetransfer.RuleApplierFunc(s.o.ApplyTransferRulesEverywhere)
	if !apply {
		return livetransfer.RemoveInRules(ctx, s.journal(id), st, ap, id)
	}
	plan, err := livetransfer.PlanInRules(id, r.Options.Role, priv)
	if err != nil {
		return err
	}
	return livetransfer.ApplyInRules(ctx, s.journal(id), st, ap, plan)
}

// Structure implements InSteps: the statements of the normalised pre-data run as the requesting role, through the router, in the private database. A step that is
// run again finds the tables made and does nothing; a part of them is a failure (the prepare ends and the janitor removes the private database).
func (s liveInSteps) Structure(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	sc, err := s.o.IncomingServiceConn(ctx, priv)
	if err != nil {
		return err
	}
	have := 0
	for _, t := range r.Tables {
		var ok bool
		q := t.Schema + "." + t.Name
		if err := sc.QueryRow(ctx, `SELECT pg_catalog.to_regclass($1::pg_catalog.text) IS NOT NULL`, quoteQualified(t.Schema, t.Name)).Scan(&ok); err != nil {
			_ = sc.Close(context.WithoutCancel(ctx))
			return err
		}
		if ok {
			have++
		}
		_ = q
	}
	_ = sc.Close(context.WithoutCancel(ctx))
	if have == len(r.Tables) && have > 0 {
		return s.door(ctx, id, priv)
	}
	if have != 0 {
		return errors.New("the structure was made in part; the transfer is started again")
	}
	if err := s.o.IncomingAccess(ctx, priv, r.Options.Role, true); err != nil {
		return err
	}
	conn, err := s.o.IncomingLoginConn(ctx, priv, r.Options.Role)
	if err != nil {
		return s.roleLimit(ctx, priv, r.Options.Role, err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err = s.o.IncomingRunStatements(ctx, conn, priv, "structure", strings.Join(r.Progress.Structure.Pre, ";\n")+";\n", nil, false); err != nil {
		return err
	}
	_ = conn.Close(context.WithoutCancel(ctx))
	return s.door(ctx, id, priv)
}

func quoteQualified(schema, name string) string {
	q, err := sqlx.QualifiedIdent(schema, name)
	if err != nil {
		return ""
	}
	return q.String()
}

// Distribute implements InSteps.
func (s liveInSteps) Distribute(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	var tabs []ops.IncomingTable
	for _, t := range r.Options.Tables {
		if t.State == "excluded" {
			continue
		}
		it := ops.IncomingTable{Schema: t.Schema, Name: t.Name, Kind: t.Kind}
		if t.Proposal != nil && t.Proposal.Distribution != nil {
			it.Column, it.ColocateWith, it.BucketCount = t.Proposal.Distribution.Column, t.Proposal.Distribution.ColocateWith, t.Proposal.Distribution.BucketCount
		}
		tabs = append(tabs, it)
	}
	// a table that is colocated with another comes after it
	sort.SliceStable(tabs, func(i, j int) bool { return tabs[i].ColocateWith == "" && tabs[j].ColocateWith != "" })
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	return s.o.IncomingDistribute(ctx, priv, r.Options.Role, tabs)
}

func (s liveInSteps) slotExists(ctx context.Context, c *pgconn.PgConn, slot string) (bool, string, error) {
	lit, err := sqlx.QuoteLiteral(slot)
	if err != nil {
		return false, "", err
	}
	rs, err := c.Exec(ctx, "SELECT confirmed_flush_lsn FROM pg_replication_slots WHERE slot_name = "+lit).ReadAll()
	if err != nil {
		return false, "", err
	}
	if len(rs) == 0 || len(rs[0].Rows) == 0 {
		return false, "", nil
	}
	return true, string(rs[0].Rows[0][0]), nil
}

func (s liveInSteps) pubExists(ctx context.Context, c *pgconn.PgConn, pub string) (bool, error) {
	lit, err := sqlx.QuoteLiteral(pub)
	if err != nil {
		return false, err
	}
	rs, err := c.Exec(ctx, "SELECT 1 FROM pg_publication WHERE pubname = "+lit).ReadAll()
	if err != nil {
		return false, err
	}
	return len(rs) > 0 && len(rs[0].Rows) > 0, nil
}

// Source implements InSteps: the publication (unless the administrator of the source made one), then the main slot, which comes last of what is made on the source:
// from its consistent point C0 on the source holds the WAL. A slot that exists is the one of an earlier run of the step (its name has the id of the transfer), and its
// position is C0.
func (s liveInSteps) Source(ctx context.Context, id int64) error {
	r, _, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	conn, err := s.src.openReplication(ctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	j := s.journal(id)
	pub, _ := livetransfer.SourcePublicationName(id)
	slot, _ := livetransfer.SourceMainSlot(id)
	if r.Options.SourcePublication == "" {
		o := livetransfer.Object{Side: livetransfer.SideSource, Kind: livetransfer.KindPublication, Name: pub, Group: -1, State: livetransfer.ObjPlanned}
		if err := j.Plan(ctx, o); err != nil {
			return err
		}
		keyless := map[string]bool{}
		for _, t := range r.Options.Tables {
			if t.State != "excluded" && !t.HasKey {
				keyless[t.Schema+"."+t.Name] = true
			}
		}
		var keyed, nokey []livetransfer.Table
		for _, t := range r.Tables {
			if keyless[t.Schema+"."+t.Name] {
				nokey = append(nokey, livetransfer.Table{Schema: t.Schema, Name: t.Name})
			} else {
				keyed = append(keyed, livetransfer.Table{Schema: t.Schema, Name: t.Name})
			}
		}
		// A table without a key is never in the publication that publishes updates: the source's own UPDATE and DELETE on it would fail (review H1).
		if len(keyed) > 0 {
			ok, err := s.pubExists(ctx, conn, pub)
			if err != nil {
				return err
			}
			if !ok {
				st, err := livetransfer.CreateSourcePublication(id, keyed, false)
				if err != nil {
					return err
				}
				if _, err := conn.Exec(ctx, st.SQL).ReadAll(); err != nil {
					return err
				}
			}
		}
		if len(nokey) > 0 {
			ipub, _ := livetransfer.InsertOnlyPublicationName(id)
			io := livetransfer.Object{Side: livetransfer.SideSource, Kind: livetransfer.KindPublication, Name: ipub, Group: -1, State: livetransfer.ObjPlanned}
			if err := j.Plan(ctx, io); err != nil {
				return err
			}
			ok, err := s.pubExists(ctx, conn, ipub)
			if err != nil {
				return err
			}
			if !ok {
				st, err := livetransfer.CreateInsertOnlyPublication(id, nokey, false)
				if err != nil {
					return err
				}
				if _, err := conn.Exec(ctx, st.SQL).ReadAll(); err != nil {
					return err
				}
			}
			if err := j.Mark(ctx, io, livetransfer.ObjCreated); err != nil {
				return err
			}
		}
		if err := j.Mark(ctx, o, livetransfer.ObjCreated); err != nil {
			return err
		}
	}
	so := livetransfer.Object{Side: livetransfer.SideSource, Kind: livetransfer.KindSlot, Name: slot, Group: -1, State: livetransfer.ObjPlanned}
	if err := j.Plan(ctx, so); err != nil {
		return err
	}
	ok, c0, err := s.slotExists(ctx, conn, slot)
	if err != nil {
		return err
	}
	if !ok {
		cmd, err := livetransfer.CreateMainSlotCommand(id)
		if err != nil {
			return err
		}
		rs, err := conn.Exec(ctx, cmd).ReadAll()
		if err != nil {
			return err
		}
		if len(rs) == 0 || len(rs[0].Rows) != 1 || len(rs[0].Rows[0]) < 2 {
			return errors.New("the slot returned no consistent point")
		}
		c0 = string(rs[0].Rows[0][1])
	}
	if _, err := pgoutput.ParseLSN(c0); err != nil {
		return fmt.Errorf("the consistent point of the slot is not a position")
	}
	if err := s.rec.SetC0(ctx, id, c0); err != nil {
		return err
	}
	return j.Mark(ctx, so, livetransfer.ObjCreated)
}

// SourceExists implements InSteps (the Recover of the slot step).
func (s liveInSteps) SourceExists(ctx context.Context, id int64) (bool, error) {
	r, _, err := s.load(ctx, id)
	if err != nil {
		return false, err
	}
	conn, err := s.src.openReplication(ctx, r.ConnectionID, r.Options.SourceDatabase)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	slot, _ := livetransfer.SourceMainSlot(id)
	ok, confirmed, err := s.slotExists(ctx, conn, slot)
	if err != nil || !ok {
		return ok, err
	}
	// the step made the slot and was interrupted before it recorded the consistent point: nothing has read the slot yet (the stream starts after the copy), so its confirmed
	// position is the point at which it was made (review, the low item on Recover)
	if c0, ok2 := recoveredC0(r.Progress.C0, confirmed); ok2 {
		if err := s.rec.SetC0(ctx, id, c0); err != nil {
			return false, err
		}
	}
	return true, nil
}

// recoveredC0 is the consistent point to record for a slot that the source already has: the confirmed position of the slot, when none was recorded and it is a position.
func recoveredC0(recorded, confirmed string) (string, bool) {
	if recorded != "" || confirmed == "" {
		return "", false
	}
	if _, err := pgoutput.ParseLSN(confirmed); err != nil {
		return "", false
	}
	return confirmed, true
}

// Progress implements InSteps: the schema and the table of the progress row in the private database, and the row at C0.
func (s liveInSteps) Progress(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if r.Progress.C0 == "" {
		return errors.New("the consistent point of the slot is not recorded")
	}
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	c, err := s.o.IncomingServiceConn(ctx, priv)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	for _, q := range []string{
		"CREATE SCHEMA IF NOT EXISTS kingres_transfer",
		"CREATE TABLE IF NOT EXISTS kingres_transfer.progress (transfer_id bigint PRIMARY KEY, commit_lsn pg_lsn NOT NULL, term bigint NOT NULL, commit_seq bigint NOT NULL DEFAULT 0)",
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			return err
		}
	}
	_, err = c.Exec(ctx, `INSERT INTO kingres_transfer.progress (transfer_id, commit_lsn, term, commit_seq) VALUES ($1, $2::pg_catalog.pg_lsn, 1, 0) ON CONFLICT (transfer_id) DO NOTHING`, id, r.Progress.C0)
	return err
}

// Copying implements InSteps.
func (s liveInSteps) Copying(ctx context.Context, id int64) error {
	return s.journal(id).Transition(ctx, livetransfer.StateCopying, "")
}

// Indexes implements InSteps: the secondary indexes through the router, as the requesting role.
func (s liveInSteps) Indexes(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if len(r.Progress.Structure.Indexes) == 0 {
		return nil
	}
	if err := s.door(ctx, id, priv); err != nil {
		return err
	}
	conn, err := s.o.IncomingRoleConn(ctx, priv, r.Options.Role)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	_, err = s.o.IncomingRunStatements(ctx, conn, priv, "indexes", strings.Join(r.Progress.Structure.Indexes, ";\n")+";\n", nil, true)
	if err != nil && ctx.Err() == nil {
		// the code of the failure stays on the transfer, so that a postcopy that gives up can say why (never the text)
		_ = s.rec.SetDetail(context.WithoutCancel(ctx), id, indexesFailedPrefix+errorCodeOf(err))
	}
	return err
}

// The details of a postcopy that fails: the step of the indexes records indexes_failed:<code>; the transfer that gave up is paused with postcopy_failed:<code>.
const (
	indexesFailedPrefix  = "indexes_failed:"
	postcopyFailedPrefix = "postcopy_failed:"
)

// errorCodeOf is the SQLSTATE of an error of the cluster, or "other".
func errorCodeOf(err error) string {
	var pe interface{ SQLState() string }
	if errors.As(err, &pe) && pe.SQLState() != "" {
		return pe.SQLState()
	}
	return "other"
}

// Streaming implements InSteps.
func (s liveInSteps) Streaming(ctx context.Context, id int64) error {
	return s.journal(id).Transition(ctx, livetransfer.StateStreaming, "")
}

// Teardown implements InSteps (the abandon, and what the prepare leaves when it fails): the slot goes first, because it holds WAL on a server that is not ours, then
// the publication that the transfer made, the rule, and the private database.
func (s liveInSteps) Teardown(ctx context.Context, id int64) error {
	// A transfer whose database was renamed is finished, not undone: the abandon finishes the removal of what the source holds.
	if cur, err := s.rec.Get(ctx, id); err == nil && cur.Detail != nil && (*cur.Detail == "renamed" || *cur.Detail == detailRenaming) {
		if *cur.Detail == detailRenaming {
			// the rename was begun on some servers: it is finished on all of them, the transfer is not undone
			if err := s.FinRename(ctx, id); err != nil {
				return err
			}
		}
		if r, _, err := s.load(ctx, id); err == nil {
			if err := s.teardownSource(ctx, r, id); err != nil {
				return err
			}
		}
		if err := livetransfer.RemoveInRules(ctx, s.journal(id), livetransfer.RecordsInRules{Records: s.records}, livetransfer.RuleApplierFunc(s.o.ApplyTransferRulesEverywhere), id); err != nil {
			return err
		}
		return s.journal(id).Transition(ctx, livetransfer.StateFinished, "renamed_before_abandon")
	}
	if err := s.teardown(ctx, id); err != nil {
		return err
	}
	return s.journal(id).Transition(ctx, livetransfer.StateAbandoned, "")
}

func (s liveInSteps) teardown(ctx context.Context, id int64) error {
	r, priv, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	if err := s.teardownSource(ctx, r, id); err != nil {
		return err
	}
	j := s.journal(id)
	objs, err := j.Objects(ctx)
	if err != nil {
		return err
	}
	if err := livetransfer.RemoveInRules(ctx, j, livetransfer.RecordsInRules{Records: s.records}, livetransfer.RuleApplierFunc(s.o.ApplyTransferRulesEverywhere), id); err != nil {
		return err
	}
	for _, o := range objs {
		if o.Kind == "database" && o.Name == priv && (o.State == livetransfer.ObjPlanned || o.State == livetransfer.ObjCreated || o.State == "left") {
			if err := s.o.IncomingDropPrivate(ctx, priv); err != nil {
				return err
			}
			if err := j.Mark(ctx, o, livetransfer.ObjDropped); err != nil {
				return err
			}
		}
	}
	return nil
}

// teardownSource removes what the transfer made on the source: the slot first (it holds WAL on a server that is not ours; only the walsender that the slot names is
// ended), then the publication, when the transfer made it.
func (s liveInSteps) teardownSource(ctx context.Context, r liveInRecord, id int64) error {
	j := s.journal(id)
	slot, _ := livetransfer.SourceMainSlot(id)
	pub, _ := livetransfer.SourcePublicationName(id)
	objs, err := j.Objects(ctx)
	if err != nil {
		return err
	}
	has := func(kind, name string) (livetransfer.Object, bool) {
		for _, o := range objs {
			if o.Kind == kind && o.Name == name && (o.State == livetransfer.ObjPlanned || o.State == livetransfer.ObjCreated || o.State == "left") {
				return o, true
			}
		}
		return livetransfer.Object{}, false
	}
	so, haveSlot := has(livetransfer.KindSlot, slot)
	po, havePub := has(livetransfer.KindPublication, pub)
	ipub, _ := livetransfer.InsertOnlyPublicationName(id)
	io, haveIns := has(livetransfer.KindPublication, ipub)
	if haveSlot || havePub || haveIns {
		conn, err := s.src.openReplication(ctx, r.ConnectionID, r.Options.SourceDatabase)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
		if haveSlot {
			lit, _ := sqlx.QuoteLiteral(slot)
			if _, err := conn.Exec(ctx, "SELECT pg_terminate_backend(active_pid) FROM pg_replication_slots WHERE slot_name = "+lit+" AND active_pid IS NOT NULL").ReadAll(); err != nil {
				return err
			}
			if ok, _, err := s.slotExists(ctx, conn, slot); err != nil {
				return err
			} else if ok {
				if _, err := conn.Exec(ctx, "DROP_REPLICATION_SLOT "+sqlx.MustIdent(slot).String()+" WAIT").ReadAll(); err != nil {
					return err
				}
			}
			if err := j.Mark(ctx, so, livetransfer.ObjDropped); err != nil {
				return err
			}
		}
		if havePub && r.Options.SourcePublication == "" {
			st, err := livetransfer.DropSourcePublication(id)
			if err != nil {
				return err
			}
			if _, err := conn.Exec(ctx, st.SQL).ReadAll(); err != nil {
				return err
			}
			if err := j.Mark(ctx, po, livetransfer.ObjDropped); err != nil {
				return err
			}
		}
		if haveIns {
			if _, err := conn.Exec(ctx, livetransfer.DropPublicationNamed(ipub).SQL).ReadAll(); err != nil {
				return err
			}
			if err := j.Mark(ctx, io, livetransfer.ObjDropped); err != nil {
				return err
			}
		}
	}
	return nil
}

// PrepareFailed implements InSteps: what the prepare made is removed (best effort, the janitor repeats it) and the transfer ends failed with the step as its code.
func (s liveInSteps) PrepareFailed(ctx context.Context, id int64, step livetransfer.StepID, cause error) {
	ctx = context.WithoutCancel(ctx)
	if err := s.teardown(ctx, id); err != nil && s.log != nil {
		s.log.Warn("an incoming transfer that failed in its prepare could not be cleaned yet", "transfer", id, "step", string(step))
	}
	_ = s.journal(id).Transition(ctx, livetransfer.StateFailed, "prepare_failed:"+string(step))
}

// cleanFinished is the janitor's work for a transfer that finished: what the source holds, and the rule.
func (s liveInSteps) cleanFinished(ctx context.Context, id int64) error {
	r, _, err := s.load(ctx, id)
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
	return nil
}
