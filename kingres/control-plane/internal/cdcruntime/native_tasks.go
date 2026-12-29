// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdckeeper"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Sources opens the connections to the source of a mirror; kingresd builds them from the source record and its secret, which never reach this package.
type Sources interface {
	Dialer(ctx context.Context, m cdcstore.Mirror) (cdcnative.Dialer, error)
}

// RunRecords is the part of the records that the native tasks use beyond Records.
type RunRecords interface {
	Records
	GetSource(ctx context.Context, id int64) (cdcstore.Source, error)
	Transition(ctx context.Context, id int64, req cdcmirror.Request, detail string) (cdcstore.Mirror, error)
	SystemTransition(ctx context.Context, id int64, to cdcmirror.State, code, detail string) (cdcstore.Mirror, error)
	BeginTableSnapshot(ctx context.Context, id int64, schema, table, method string) error
	PutObject(ctx context.Context, id int64, side, kind, name, state string) error
	PutPreflight(ctx context.Context, id int64, report json.RawMessage) error
	// PutAcknowledgements records the acknowledgements that the start was given, in the options of the mirror (a later start of the stream, after a failover, carries them to the runner).
	PutAcknowledgements(ctx context.Context, id int64, acks []string) error
}

// StopWait is how long cdc.stop waits for the walsender of the slot to end before it gives up (the runner is stopped by the keeper when the state is stopping).
var StopWait = 90 * time.Second

func (d *Driver) native() error {
	if d.Run == nil || (d.Sources == nil && d.Observer == nil) {
		return problem.New(problem.RunnerUnavailable, "The reader of mirrors is not wired into this server.")
	}
	return nil
}

// nativeMirror loads the mirror and refuses a source that this reader does not run: the four Debezium kinds need the runner, which is a separate increment.
func (d *Driver) nativeMirror(ctx context.Context, in TaskInput) (cdcstore.Mirror, cdcstore.Source, error) {
	if err := d.native(); err != nil {
		return cdcstore.Mirror{}, cdcstore.Source{}, err
	}
	m, err := d.Run.GetMirror(ctx, in.MirrorID)
	if err != nil {
		return m, cdcstore.Source{}, err
	}
	s, err := d.Run.GetSource(ctx, m.SourceID)
	if err != nil {
		return m, s, err
	}
	if s.Kind != "postgres" && !(debeziumKind(s.Kind) && d.Observer != nil) {
		return m, s, problem.New(problem.RunnerUnavailable, "The runner of the "+s.Kind+" kind is not built into this server yet.")
	}
	return m, s, nil
}

func tableSources(recs []cdcstore.TableRecord) [][2]string {
	var out [][2]string
	for _, r := range recs {
		if r.State != "excluded" && r.State != "released" {
			out = append(out, [2]string{r.SourceSchema, r.SourceTable})
		}
	}
	return out
}

// ---- cdc.prepare ---------------------------------------------------------------------------------------------------------------------------------------------------------

// prepareBegin: ready -> preparing (the request's edge), after the checks that need no side effect.
func (d *Driver) prepareBegin(ctx context.Context, in TaskInput) error {
	m, _, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	if len(tableSources(recs)) == 0 {
		return problem.New(problem.Conflict, "The mirror has no table.")
	}
	switch m.State {
	case "preparing":
		return nil // the task runs again
	case "ready":
		chk := d.checkStart
		if d.startCheck != nil {
			chk = d.startCheck
		}
		if err := chk(ctx, m, in); err != nil {
			return err
		}
		if acks := startAcks(m, in); len(acks) > 0 {
			if err := d.Run.PutAcknowledgements(ctx, m.ID, acks); err != nil {
				return err
			}
		}
		_, err = d.Run.Transition(ctx, m.ID, cdcmirror.ReqStart, "")
		return err
	}
	return problem.New(problem.Conflict, "The mirror is "+m.State+": it cannot be prepared.")
}

// failPrepare moves the mirror to failed with the reason (nothing is running); what was made is released by cdc.stop or cdc.abandon from the list of objects.
func (d *Driver) failPrepare(ctx context.Context, id int64, err error) error {
	if err == nil {
		return nil
	}
	if _, terr := d.Run.SystemTransition(context.WithoutCancel(ctx), id, cdcmirror.Failed, "prepare_failed", clipText(err.Error())); terr != nil {
		return fmt.Errorf("%w (and the state could not be set to failed: %v)", err, terr)
	}
	return err
}

func clipText(s string) string {
	if len(s) > 400 {
		return s[:400]
	}
	return s
}

// prepareSource makes the publication and the slot on the source and the progress row on the target at the slot's consistent point. A slot that exists without a progress row is
// the leftover of a run that died between the two: the row is made at the slot's confirmed position, which is the consistent point while nothing has read the slot.
func (d *Driver) prepareSource(ctx context.Context, in TaskInput) (err error) {
	m, src, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	defer func() { err = d.failPrepare(ctx, m.ID, err) }()
	if src.Kind != "postgres" {
		return d.dbzPrepareSource(ctx, m, src)
	}
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	dl, err := d.Sources.Dialer(ctx, m)
	if err != nil {
		return err
	}
	q, err := dl.Query(ctx)
	if err != nil {
		return fmt.Errorf("the source: %w", err)
	}
	defer q.Close(context.Background())
	name := cdcnative.SlotName(m.ID)
	// a table with no key goes to the publication that publishes inserts only (a table with no replica identity in the other would make the source's own updates fail)
	var keyed, keyless [][2]string
	for _, t := range tableSources(recs) {
		sh, err := cdcnative.ReadShape(ctx, q, t[0], t[1])
		if err != nil {
			return err
		}
		if len(sh.Key) == 0 {
			keyless = append(keyless, t)
		} else {
			keyed = append(keyed, t)
		}
	}
	var num int
	if err := q.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&num); err != nil {
		return err
	}
	pubs, err := cdcnative.CreatePublicationsSQL(m.ID, keyed, keyless, num/10000 >= cdcnative.GeneratedPublishedMajor)
	if err != nil {
		return err
	}
	if err := d.Run.PutObject(ctx, m.ID, "source", "publication", name, "planned"); err != nil {
		return err
	}
	var have bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_publication WHERE pubname = $1)`, name).Scan(&have); err != nil {
		return err
	}
	if !have {
		// checked again where the publication is made: a mirror that was preparing during an upgrade, or a key changed since the start's check
		if err := refuseDeferrableKeys(ctx, q, tableSources(recs)); err != nil {
			return err
		}
		if err := execAll(ctx, q, pubs); err != nil {
			return fmt.Errorf("the publication: %w", err)
		}
	}
	if err := d.Run.PutObject(ctx, m.ID, "source", "publication", name, "created"); err != nil {
		return err
	}
	if err := d.Run.PutObject(ctx, m.ID, "source", "slot", name, "planned"); err != nil {
		return err
	}
	slot, err := cdcnative.ReadSlot(ctx, q, m.ID)
	if err != nil {
		return err
	}
	var lsn uint64
	if slot.Exists {
		lsn = slot.ConfirmedFlush
	} else {
		if lsn, err = createSlot(ctx, dl, m.ID); err != nil {
			return fmt.Errorf("the slot: %w", err)
		}
	}
	if err := d.Run.PutObject(ctx, m.ID, "source", "slot", name, "created"); err != nil {
		return err
	}
	// the progress row: idempotent, made on the map group's primary through the router, once
	if err := d.Run.PutObject(ctx, m.ID, "target", "progress_row", fmt.Sprint(m.ID), "planned"); err != nil {
		return err
	}
	stmts := []string{}
	for _, s := range cdcnative.ProgressDDL {
		stmts = append(stmts, s)
	}
	start := cce.PostgresPosition(lsn)
	pj, _ := sqlx.QuoteLiteral(cdcnative.EncodePosition(start))
	stmts = append(stmts, fmt.Sprintf(`INSERT INTO kingres_mirror.progress (mirror_id, term, commit_seq, position, "order", restore_epoch) VALUES (%d, %d, 0, %s::jsonb, '\x%s'::bytea, %d) ON CONFLICT (mirror_id) DO NOTHING`,
		m.ID, m.Term, pj, hex.EncodeToString(start.Order), m.RestoreEpoch))
	if err := d.Nodes.Router(ctx, m.Database, stmts); err != nil {
		return fmt.Errorf("the progress row: %w", err)
	}
	return d.Run.PutObject(ctx, m.ID, "target", "progress_row", fmt.Sprint(m.ID), "created")
}

func createSlot(ctx context.Context, dl cdcnative.Dialer, id int64) (uint64, error) {
	rc, err := dl.Replication(ctx)
	if err != nil {
		return 0, err
	}
	defer rc.Close(context.Background())
	cmd, err := cdcnative.CreateSlotCommand(id)
	if err != nil {
		return 0, err
	}
	rs, err := rc.Exec(ctx, cmd).ReadAll()
	if err != nil {
		return 0, err
	}
	if len(rs) == 0 || len(rs[0].Rows) == 0 || len(rs[0].Rows[0]) < 2 {
		return 0, errors.New("the slot command gave no consistent point")
	}
	var hi, lo uint32
	if _, err := fmt.Sscanf(string(rs[0].Rows[0][1]), "%X/%X", &hi, &lo); err != nil {
		return 0, fmt.Errorf("the consistent point %q is not an LSN", string(rs[0].Rows[0][1]))
	}
	return uint64(hi)<<32 | uint64(lo), nil
}

// prepareTables makes the roles, then every target table owned by the owner role (an existing table is a name collision unless this mirror made it), distributed or reference
// while it is empty.
func (d *Driver) prepareTables(ctx context.Context, in TaskInput) (err error) {
	m, src, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	defer func() { err = d.failPrepare(ctx, m.ID, err) }()
	if err := cdckeeper.Repair(ctx, d.Nodes, m, d.ServiceRole, nil); err != nil { // the setup steps only: roles, schema, function
		return err
	}
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	if err := d.ensureTargetSchemas(ctx, m, recs); err != nil {
		return err
	}
	var shapeOf func(r cdcstore.TableRecord) (cdcnative.TableShape, error)
	if src.Kind != "postgres" {
		shapes, err := d.dbzShapes(ctx, m, src, recs)
		if err != nil {
			return err
		}
		shapeOf = func(r cdcstore.TableRecord) (cdcnative.TableShape, error) {
			sh, ok := shapes[r.SourceSchema+"."+r.SourceTable]
			if !ok {
				return sh, problem.New(problem.Conflict, "The table "+r.SourceSchema+"."+r.SourceTable+" is not found at the source.")
			}
			return sh, nil
		}
	} else {
		dl, err := d.Sources.Dialer(ctx, m)
		if err != nil {
			return err
		}
		q, err := dl.Query(ctx)
		if err != nil {
			return fmt.Errorf("the source: %w", err)
		}
		defer q.Close(context.Background())
		// what the publication of the mirror publishes, not the version of the server: the target column of a value that does not come must take NULL
		var num int
		if err := q.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&num); err != nil {
			return err
		}
		published, err := intransfer.PublicationCarriesGenerated(ctx, q, num/10000, cdcnative.SlotName(m.ID))
		if err != nil {
			return err
		}
		shapeOf = func(r cdcstore.TableRecord) (cdcnative.TableShape, error) {
			sh, err := cdcnative.ReadShape(ctx, q, r.SourceSchema, r.SourceTable)
			sh.MarkGenerated(published)
			return sh, err
		}
	}
	spec := cdckeeper.SpecOf(m, d.ServiceRole)
	owner := cdcguard.OwnerRole(m.ID)
	for _, r := range recs {
		if r.State == "excluded" || r.State == "released" {
			continue
		}
		tn := r.TargetSchema + "." + r.TargetTable
		have, err := d.Nodes.TableOwner(ctx, m.Database, r.TargetSchema, r.TargetTable)
		if err != nil {
			return err
		}
		if have == owner {
			continue // made by an earlier run of this task
		}
		if have != "" {
			return problem.New(problem.NameCollision, "The target table "+tn+" exists already; the generator never adopts a table.")
		}
		sh, err := shapeOf(r)
		if err != nil {
			return err
		}
		ddl, err := cdcnative.CreateTableSQL(r.TargetSchema, r.TargetTable, sh, r.InsertOnly)
		if err != nil {
			return problem.New(problem.Conflict, err.Error())
		}
		if err := d.Run.PutObject(ctx, m.ID, "target", "table", tn, "planned"); err != nil {
			return err
		}
		stmts := []string{ddl}
		qt, _ := sqlx.QualifiedIdent(r.TargetSchema, r.TargetTable)
		lit, _ := sqlx.QuoteLiteral(qt.String())
		switch r.Kind {
		case "distributed":
			col := distributionColumn(r, sh)
			if col == "" {
				return problem.New(problem.Conflict, "The table "+tn+" has no distribution column.")
			}
			cl, _ := sqlx.QuoteLiteral(col)
			stmts = append(stmts, "SELECT kingres.create_distributed_table("+lit+"::regclass, "+cl+")")
		case "reference":
			stmts = append(stmts, "SELECT kingres.create_reference_table("+lit+"::regclass)")
		}
		os, err := cdcguard.OwnerSQL(spec, cdcguard.Table{Schema: r.TargetSchema, Name: r.TargetTable})
		if err != nil {
			return err
		}
		stmts = append(stmts, os)
		if err := d.Nodes.Router(ctx, m.Database, stmts); err != nil {
			return fmt.Errorf("the table %s: %w", tn, err)
		}
		if err := d.Run.PutObject(ctx, m.ID, "target", "table", tn, "created"); err != nil {
			return err
		}
	}
	return nil
}

func distributionColumn(r cdcstore.TableRecord, sh cdcnative.TableShape) string {
	var dist struct {
		Column             string `json:"column"`
		DistributionColumn string `json:"distributionColumn"`
	}
	_ = json.Unmarshal(r.Distribution, &dist)
	switch {
	case dist.Column != "":
		return dist.Column
	case dist.DistributionColumn != "":
		return dist.DistributionColumn
	case len(sh.Key) > 0:
		return sh.Key[0]
	}
	return ""
}

// prepareGuard makes the privileges and the triggers of every table, then hands the tables to the snapshot: state snapshotting.
func (d *Driver) prepareGuard(ctx context.Context, in TaskInput) (err error) {
	m, _, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	defer func() { err = d.failPrepare(ctx, m.ID, err) }()
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	if err := cdckeeper.Repair(ctx, d.Nodes, m, d.ServiceRole, cdckeeper.TablesOf(recs)); err != nil {
		return err
	}
	for _, r := range recs {
		if r.State == "excluded" || r.State == "released" {
			continue
		}
		if err := d.Run.PutObject(ctx, m.ID, "target", "trigger", r.TargetSchema+"."+r.TargetTable, "created"); err != nil {
			return err
		}
		if err := d.Run.BeginTableSnapshot(ctx, m.ID, r.SourceSchema, r.SourceTable, "incremental"); err != nil {
			return err
		}
	}
	if _, err := d.Run.SystemTransition(ctx, m.ID, cdcmirror.Snapshotting, "prepared", ""); err != nil {
		return err
	}
	return d.audit("startCdcMirror", map[string]any{"mirrorId": m.ID})
}

func (d *Driver) audit(action string, details map[string]any) error {
	if d.Audit != nil {
		d.Audit(context.Background(), action, details)
	}
	return nil
}

// ---- cdc.snapshot.table ----------------------------------------------------------------------------------------------------------------------------------------------------

// snapshotBegin sets the mirror snapshotting (the request's edge) when it is not.
func (d *Driver) snapshotBegin(ctx context.Context, in TaskInput) error {
	m, src, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	// before the state moves: a mirror left snapshotting is run by the supervisor, so a refused copy would have resumed a paused one
	if err := CopyAgainRefusal(src.Kind); err != nil {
		return err
	}
	if m.State == "snapshotting" {
		return nil
	}
	_, err = d.Run.Transition(ctx, m.ID, cdcmirror.ReqResnapshot, "")
	return err
}

func wantedTables(in TaskInput) map[string]bool {
	out := map[string]bool{}
	switch v := in.Request["tables"].(type) {
	case []string:
		for _, s := range v {
			out[s] = true
		}
	case []any:
		for _, s := range v {
			if t, ok := s.(string); ok {
				out[t] = true
			}
		}
	}
	return out
}

// CopyAgainRefusal is the answer of the API and of the task for a source kind whose mirror cannot copy a table again (nil for a PostgreSQL source).
func CopyAgainRefusal(kind string) error {
	if kind == "postgres" {
		return nil
	}
	return problem.New(problem.RunnerUnavailable, "A table of a mirror of the "+kind+" kind cannot be copied again on its own in this version. Stop the mirror, drop or rename its target tables (a new mirror refuses a table that exists), and create and start a new mirror.")
}

// snapshotTables forgets the cursor of each table in the progress row and sets the table snapshotting; the running reader ends and starts again with the new copy list, and the
// new run empties the table before it applies anything (decision P25-8, empty and reload; review of phase 25 M2: the target is not emptied under a running applier).
func (d *Driver) snapshotTables(ctx context.Context, in TaskInput) error {
	m, src, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	if err := CopyAgainRefusal(src.Kind); err != nil {
		return err
	}
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	want := wantedTables(in)
	for _, r := range recs {
		name := r.SourceSchema + "." + r.SourceTable
		if r.State == "excluded" || r.State == "released" || (len(want) > 0 && !want[name]) {
			continue
		}
		lit, _ := sqlx.QuoteLiteral(name)
		// the target is not emptied here: the running applier would meet statements of the stream for an emptied table before it knows the table is being copied again.
		// The run that sees the table snapshotting ends and starts again, and the new run empties the tables that have no rows copied before it applies anything (cdcrun).
		stmts := []string{
			fmt.Sprintf(`UPDATE kingres_mirror.progress SET snapshot_cursors = jsonb_build_object('cursors', coalesce(snapshot_cursors->'cursors', '{}'::jsonb) - %s, 'done', coalesce((SELECT jsonb_agg(x) FROM jsonb_array_elements(coalesce(snapshot_cursors->'done', '[]'::jsonb)) x WHERE x <> to_jsonb(%s::text)), '[]'::jsonb)) WHERE mirror_id = %d`, lit, lit, m.ID),
		}
		if err := d.Nodes.Router(ctx, m.Database, stmts); err != nil {
			return fmt.Errorf("forgetting the cursor of %s: %w", name, err)
		}
		if err := d.Run.BeginTableSnapshot(ctx, m.ID, r.SourceSchema, r.SourceTable, "incremental"); err != nil {
			return err
		}
	}
	return nil
}

// ---- cdc.stop ------------------------------------------------------------------------------------------------------------------------------------------------------------------

func (d *Driver) stopBegin(ctx context.Context, in TaskInput) error {
	m, _, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	if m.State == "stopping" || m.State == "stopped" {
		return nil
	}
	_, err = d.Run.Transition(ctx, m.ID, cdcmirror.ReqStop, "")
	return err
}

// stopSource drops the slot and the publication once the walsender is gone (the keeper stops the runner as soon as the state is stopping).
func (d *Driver) stopSource(ctx context.Context, in TaskInput) error {
	m, src, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	if m.State == "stopped" || src.Kind != "postgres" {
		return nil // the product made nothing at a source of the other kinds; the runner ends with the state
	}
	return d.stopSourceIn(ctx, m)
}

// stopSourceIn waits for the walsender of the slot to end, then drops the slot and the publication the mirror made.
func (d *Driver) stopSourceIn(ctx context.Context, m cdcstore.Mirror) error {
	dl, err := d.Sources.Dialer(ctx, m)
	if err != nil {
		return err
	}
	q, err := dl.Query(ctx)
	if err != nil {
		return fmt.Errorf("the source: %w", err)
	}
	defer q.Close(context.Background())
	end := time.Now().Add(StopWait)
	for {
		slot, err := cdcnative.ReadSlot(ctx, q, m.ID)
		if err != nil {
			return err
		}
		if !slot.Exists || !slot.Active {
			break
		}
		if time.Now().After(end) {
			return problem.New(problem.Conflict, "The slot of the source is still in use; the stop is repeated.")
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	// the source may have been made read-only for the cutover (its writers are stopped that way): this session may write what it made, and nothing else
	if _, err := q.Exec(ctx, "SET default_transaction_read_only = off"); err != nil {
		return err
	}
	if err := dropSlotThenPublications(ctx, q, m.ID, "The slot of the source is still in use; the stop is repeated."); err != nil {
		return err
	}
	name := cdcnative.SlotName(m.ID)
	for _, k := range []string{"slot", "publication"} {
		if err := d.Run.PutObject(ctx, m.ID, "source", k, name, "dropped"); err != nil {
			return err
		}
	}
	return nil
}

// stopTables gives the tables to the requesting role (keep) or drops them (drop), then removes the progress row and the roles.
func (d *Driver) stopTables(ctx context.Context, in TaskInput) error {
	m, _, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	if m.State == "stopped" {
		return nil
	}
	return d.stopTablesIn(ctx, m, in)
}

// stopTablesIn is the body of stopTables for a mirror that is loaded (the finish of a cutover keeps the tables the same way).
func (d *Driver) stopTablesIn(ctx context.Context, m cdcstore.Mirror, in TaskInput) error {
	mode, _ := in.Request["tables"].(string)
	if mode == "" {
		mode = "keep"
	}
	if mode != "keep" && mode != "drop" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/tables", Message: "must be keep or drop", Code: "enum"})
	}
	if mode == "keep" && in.Owner == "" {
		return problem.New(problem.OwnerRoleInvalid, "The requesting role is not known.")
	}
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	servers, err := d.Nodes.Servers(ctx, m.Database)
	if err != nil {
		return err
	}
	spec := cdcguard.Spec{MirrorID: m.ID, ServiceRole: d.ServiceRole}
	for _, r := range recs {
		if r.State == "released" {
			continue
		}
		tn := r.TargetSchema + "." + r.TargetTable
		cur, err := d.Nodes.TableOwner(ctx, m.Database, r.TargetSchema, r.TargetTable)
		if err != nil {
			return err
		}
		if cur == "" {
			continue // the table is gone already (dropped by an earlier run, or never made)
		}
		if mode == "drop" {
			q, err := sqlx.QualifiedIdent(r.TargetSchema, r.TargetTable)
			if err != nil {
				return err
			}
			if err := d.Nodes.Router(ctx, m.Database, []string{"DROP TABLE " + q.String()}); err != nil {
				return fmt.Errorf("dropping %s: %w", tn, err)
			}
			_ = d.Run.PutObject(ctx, m.ID, "target", "table", tn, "dropped")
			continue
		}
		if cur != cdcguard.OwnerRole(m.ID) {
			continue // released already
		}
		kind := cdcguard.TableKind(r.Kind)
		if r.Kind == "schema" {
			kind = cdcguard.KindLocal
		}
		if err := d.releaseTable(ctx, spec, m.Database, servers, r.TargetSchema, r.TargetTable, kind, in.Owner); err != nil {
			return err
		}
	}
	if mode == "keep" {
		if err := d.grantOwnerSchemaUsage(ctx, m, servers, recs, in.Owner); err != nil {
			return err
		}
	}
	// the lock makes the emptiness check and the drop one step against a prepare that makes the table and its row in the same database (cdcnative.ProgressLockSQL)
	stmts := []string{cdcnative.ProgressLockSQL, fmt.Sprintf(`DELETE FROM kingres_mirror.progress WHERE mirror_id = %d`, m.ID), DropEmptyProgressSQL}
	if err := d.Nodes.Router(ctx, m.Database, stmts); err != nil {
		return fmt.Errorf("the progress row: %w", err)
	}
	_ = d.Run.PutObject(ctx, m.ID, "target", "progress_row", fmt.Sprint(m.ID), "dropped")
	drop, err := cdcguard.DropRoleSteps(spec)
	if err != nil {
		return err
	}
	var rs []string
	for _, s := range drop {
		rs = append(rs, s.SQL)
	}
	// every server has the roles of the mirror (they are made by the setup on each); the roles are cluster-wide for a single instance, per instance otherwise
	for _, srv := range servers {
		if err := d.Nodes.Exec(ctx, m.Database, srv, rs); err != nil {
			return fmt.Errorf("dropping the roles on %s: %w", srv, err)
		}
	}
	return nil
}

// DropEmptyProgressSQL drops the table kingres_mirror.progress once the last mirror of the database has left its row: the table is a plain table that a live transfer of the
// database would otherwise meet (a push refuses a plain table of a cluster with several groups). A database with another mirror keeps it, and the next cdc.prepare makes it
// again (CREATE TABLE IF NOT EXISTS, cdcnative.ProgressDDL). The statement list that runs it starts with cdcnative.ProgressLockSQL: a prepare of another mirror takes the same
// lock first, so the table cannot be dropped between its CREATE and its INSERT.
const DropEmptyProgressSQL = `DO $kg$ BEGIN IF to_regclass('kingres_mirror.progress') IS NOT NULL AND NOT EXISTS (SELECT 1 FROM kingres_mirror.progress) THEN DROP TABLE kingres_mirror.progress; END IF; END $kg$`

func (d *Driver) stopFinish(ctx context.Context, in TaskInput) error {
	if err := d.native(); err != nil {
		return err
	}
	if _, err := d.Run.SystemTransition(ctx, in.MirrorID, cdcmirror.Stopped, "stopped", strings.TrimSpace(fmt.Sprint(in.Request["tables"]))); err != nil {
		return err
	}
	return d.audit("stopCdcMirror", map[string]any{"mirrorId": in.MirrorID, "tables": in.Request["tables"]})
}

// execAll runs the statements in one transaction.
func execAll(ctx context.Context, q *pgx.Conn, stmts []string) error {
	tx, err := q.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, s := range stmts {
		if _, err := tx.Exec(ctx, s); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// startAcks is the sorted union of the acknowledgements of the mirror's options and of the start request, when the request adds any (else nil: nothing to record).
func startAcks(m cdcstore.Mirror, in TaskInput) []string {
	given := optionsAcks(m)
	added := false
	for k := range ackList(in.Request["acknowledge"]) {
		if !given[k] {
			given[k] = true
			added = true
		}
	}
	if !added {
		return nil
	}
	var out []string
	for k := range given {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// clearSourceLeftovers is the first step of abandoning a mirror: what a preparation that failed left at the source (the publications and the slot, recorded as planned or
// created before they were made) is dropped there, and its record is closed, so that the mirror can be removed. A preparation that stopped at its first statement
// (a role that owns none of the tables cannot make the publication) leaves only the record of the plan, and nothing at the source. What the mirror holds on the cluster
// (its tables, triggers and progress row) is not touched: those are released or dropped by their own tasks. A source that cannot be reached answers an error that says so,
// and nothing is removed. The slot of a stream that still runs is never dropped (the abandon of an active mirror is refused by the store before this).
func (d *Driver) clearSourceLeftovers(ctx context.Context, mirrorID int64) error {
	if d.Cut == nil || d.Run == nil {
		return nil
	}
	var left []cdcstore.Object
	for _, k := range []string{"publication", "slot"} {
		objs, err := d.Cut.ListObjects(ctx, mirrorID, k)
		if err != nil {
			return err
		}
		for _, o := range objs {
			if o.Side == "source" && o.State != "left" {
				left = append(left, o)
			}
		}
	}
	if len(left) == 0 {
		return nil
	}
	m, err := d.Records.GetMirror(ctx, mirrorID)
	if err != nil {
		return err
	}
	src, err := d.Run.GetSource(ctx, m.SourceID)
	if err != nil {
		return err
	}
	if cdccutover.State(m.State).Active() {
		return problem.New(problem.MirrorActive, "The mirror "+m.Name+" is "+m.State+"; stop it first.")
	}
	if src.Kind == "postgres" && d.Sources != nil {
		if err := d.dropSourceObjects(ctx, m); err != nil {
			return err
		}
	}
	for _, o := range left {
		if err := d.Run.PutObject(ctx, mirrorID, "source", o.Kind, o.Name, "dropped"); err != nil {
			return err
		}
	}
	return nil
}

// clearTargetProgress closes the record of the progress row of a mirror whose preparation failed at that row (the target database was missing, the router refused): the row
// was planned and never made, so nothing is left to remove, and the record stopped the abandon ("The mirror still has 1 recorded objects"). A row that was made is deleted first.
func (d *Driver) clearTargetProgress(ctx context.Context, mirrorID int64) error {
	if d.Cut == nil || d.Run == nil {
		return nil
	}
	objs, err := d.Cut.ListObjects(ctx, mirrorID, "progress_row")
	if err != nil {
		return err
	}
	for _, o := range objs {
		if o.Side != "target" || o.State == "dropped" || o.State == "left" {
			continue
		}
		m, err := d.Records.GetMirror(ctx, mirrorID)
		if err != nil {
			return err
		}
		if cdccutover.State(m.State).Active() {
			return problem.New(problem.MirrorActive, "The mirror "+m.Name+" is "+m.State+"; stop it first.")
		}
		if d.Nodes == nil {
			return errors.New("the progress row cannot be removed: no session on the target is available")
		}
		stmts := []string{fmt.Sprintf(`DELETE FROM kingres_mirror.progress WHERE mirror_id = %d`, mirrorID)}
		if err := d.Nodes.Router(ctx, m.Database, stmts); err != nil && !(o.State == "planned" && provesNothingMade(err)) && !noSuchDatabase(err) {
			return fmt.Errorf("the progress row: %w", err)
		}
		if err := d.Run.PutObject(ctx, mirrorID, "target", o.Kind, o.Name, "dropped"); err != nil {
			return err
		}
	}
	return nil
}

// dropSourceObjects drops the slot and the publications of a mirror at a PostgreSQL source (each statement ignores what does not exist) and refuses a slot that is in use.
func (d *Driver) dropSourceObjects(ctx context.Context, m cdcstore.Mirror) error {
	dl, err := d.Sources.Dialer(ctx, m)
	if err != nil {
		return err
	}
	q, err := dl.Query(ctx)
	if err != nil {
		return problem.New(problem.Conflict, "The source cannot be reached to remove what the mirror made there ("+clipText(err.Error())+"); repair the connection of the source and remove the mirror again.")
	}
	defer q.Close(context.Background())
	if _, err := q.Exec(ctx, "SET default_transaction_read_only = off"); err != nil {
		return err
	}
	// Asked again now that the session is open: the mirror may have been started (a run of the stream, a repeated start) since the objects were listed.
	now, err := d.Records.GetMirror(ctx, m.ID)
	if err != nil {
		return err
	}
	if cdccutover.State(now.State).Active() {
		return problem.New(problem.MirrorActive, "The mirror "+now.Name+" is "+now.State+"; stop it first.")
	}
	return dropSlotThenPublications(ctx, q, m.ID, "The slot of the source is still in use; the removal is repeated when it is free.")
}

// dropSlotThenPublications drops the slot of a mirror and, only when it is gone, its publications. A slot that a walsender uses (a runner that is still connected, also one
// that the control plane believes stopped) is read first and again after the drop; while it exists the publications stay, so that the stream is not left without them.
// inUse is the refusal.
func dropSlotThenPublications(ctx context.Context, q slotSession, mirrorID int64, inUse string) error {
	slot, err := cdcnative.ReadSlot(ctx, q, mirrorID)
	if err != nil {
		return err
	}
	if slot.Exists && slot.Active {
		return problem.New(problem.Conflict, inUse)
	}
	if _, err := q.Exec(ctx, cdcnative.DropSlotStatement(mirrorID)); err != nil {
		return err
	}
	if slot, err = cdcnative.ReadSlot(ctx, q, mirrorID); err != nil {
		return err
	}
	if slot.Exists {
		return problem.New(problem.Conflict, inUse)
	}
	for _, s := range cdcnative.DropPublicationsSQL(mirrorID) {
		if _, err := q.Exec(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// slotSession is the part of a session at the source that dropSlotThenPublications uses.
type slotSession interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// provesNothingMade is true for the answers that show the progress row of a planned record was never made: the target database does not exist (3D000) or the table of the
// row does not (42P01). Any other error (network, no leader, timeout) may hide a row whose insert succeeded before the record was marked created, so the record is kept.
func provesNothingMade(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code == "3D000" || pe.Code == "42P01"
	}
	return strings.Contains(err.Error(), "does not exist")
}
