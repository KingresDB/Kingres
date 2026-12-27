// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The tasks of the mirrors of the Debezium kinds (MySQL, MariaDB, SQL Server, Oracle, Db2). The reading side is the runner process; what a task needs from the source it asks of
// an observer session of that runner. The source gets no object from the product at the start (no slot, no publication), so the preparation makes only the target.

// Observer is the observer session of the runner (design section 8): short, read-only, with the credentials in its start frame.
type Observer interface {
	Observe(ctx context.Context, m cdcstore.Mirror, src cdcstore.Source, tables, what []string) (*cdcframe.ObserveResult, error)
	// ObserveVerify reads one table for the verification of a cutover: onRows gets the Rows frames in order, the result holds the count.
	ObserveVerify(ctx context.Context, m cdcstore.Mirror, src cdcstore.Source, spec cdcframe.VerifySpec, onRows func(*cdcframe.Rows) error) (*cdcframe.ObserveResult, error)
}

// Item codes of the report of a Debezium kind.
const (
	itemTableMissing = "source_not_ready:table_missing"
	// itemColumnCollision refuses a table of an Oracle or Db2 source whose column names would be one name after the folding (owner decision of 2026-12-14).
	itemColumnCollision = "source_not_ready:column_name_collision"
	itemNoGTID          = "no_gtid"
	itemTypeRefused     = "type_refused"
	itemObserver        = "source_not_ready:observer"
)

func debeziumKind(k string) bool {
	switch k {
	case "mysql", "mariadb", "sqlserver", "oracle", "db2":
		return true
	}
	return false
}

// dbzStructures reads the live structure of the selected tables, the head and the retention of the source.
func (d *Driver) dbzObserve(ctx context.Context, m cdcstore.Mirror, s cdcstore.Source, recs []cdcstore.TableRecord, withHeartbeat bool) (*cdcframe.ObserveResult, error) {
	if d.Observer == nil {
		return nil, problem.New(problem.RunnerUnavailable, "The runner of the "+s.Kind+" kind is not wired into this server.")
	}
	var names []string
	for _, t := range tableSources(recs) {
		names = append(names, t[0]+"."+t[1])
	}
	what := []string{cdcframe.ObserveHead, cdcframe.ObserveRetention, cdcframe.ObserveStructure}
	if withHeartbeat && s.Kind == "db2" && cdcstore.HeartbeatOf(m.Options).Table != "" {
		what = append(what, cdcframe.ObserveHeartbeatTable) // the table is named in the properties of the session (HeartbeatSpec)
	}
	res, err := d.Observer.Observe(ctx, m, s, names, what)
	if err != nil {
		return nil, fmt.Errorf("the observer of the source: %w", err)
	}
	return res, nil
}

// shapeOf makes the shape of the target table from a structure of the source through the type mapping; the refusals are returned as the codes of the report.
func shapeOf(kind cdcmap.Kind, st *cce.Structure) (cdcnative.TableShape, []cdcmap.Mapping, []string) {
	var sh cdcnative.TableShape
	var maps []cdcmap.Mapping
	var refusals []string
	key := map[int]string{}
	for _, c := range st.Columns {
		mp := cdcmap.Map(kind, cdcmap.Column{Name: c.Name, SourceType: c.SourceType, Length: c.Length, Precision: c.Precision, Scale: c.Scale, Unsigned: c.Unsigned, Charset: c.Charset, Nullable: c.Nullable}, cdcmap.Options{})
		maps = append(maps, mp)
		if mp.Outcome == cdcmap.Refused {
			refusals = append(refusals, c.Name+":"+mp.Refusal)
		}
		sh.Columns = append(sh.Columns, cdcnative.ShapeColumn{Name: c.Name, Type: mp.Target, NotNull: !c.Nullable, Identity: c.IdentityAlways})
		if c.KeyOrdinal > 0 {
			key[c.KeyOrdinal] = c.Name
		}
	}
	for n := 1; ; n++ {
		k, ok := key[n]
		if !ok {
			break
		}
		sh.Key = append(sh.Key, k)
	}
	return sh, maps, refusals
}

func mapKind(k string) cdcmap.Kind { return cdcmap.Kind(k) }

// zeroDateNote says what a zero or partial-zero date of a MySQL or MariaDB column becomes.
func zeroDateNote(table, column string, nullable, key bool) string {
	becomes := "0001-01-01 (the column is NOT NULL); the first one is written to the journal of the mirror"
	if nullable {
		becomes = "NULL, which cannot be told apart from a NULL of the source"
	}
	note := "A zero or partial-zero date (0000-00-00, 2020-00-15) in the column " + column + " of " + table + " becomes " + becomes + ". The data was not scanned for it."
	if key {
		note += " The column is part of the key, where two different dates of the source would become one: a zero date found there pauses the mirror (zero_date_in_key) before the row is applied."
	}
	return note
}

// dbzReport makes the report of a mirror of a Debezium kind: the tables the observer sees, their keys, the types the mapping carries, the position rule.
func (d *Driver) dbzReport(ctx context.Context, m cdcstore.Mirror, s cdcstore.Source, acks map[string]bool) (cdcnative.Report, error) {
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return cdcnative.Report{}, err
	}
	res, err := d.dbzObserve(ctx, m, s, recs, true)
	if err != nil {
		return cdcnative.Report{}, err
	}
	var r cdcnative.Report
	r.Methods = map[string]string{}
	add := func(id, sev, subject, text string) {
		it := cdcnative.Item{ID: id, Severity: sev, Subject: subject, Text: text}
		if sev == cdcnative.SevAcknowledge {
			it.Given = acks[cdcnative.AckCode(id, subject)]
		}
		r.Items = append(r.Items, it)
	}
	have := map[string]*cce.Structure{}
	for _, st := range res.Structures {
		have[st.Table.String()] = st
	}
	for _, t := range tableSources(recs) {
		name := t[0] + "." + t[1]
		st, ok := have[name]
		if !ok {
			add(itemTableMissing, cdcnative.SevBlocker, name, "The table "+name+" is not found at the source (or the user cannot see it).")
			continue
		}
		st, ferr := cce.FoldColumnNames(cce.Kind(s.Kind), m.NameCase, st)
		if ferr != nil {
			add(itemColumnCollision, cdcnative.SevBlocker, name, ferr.Error())
			continue
		}
		r.Methods[name] = "initial"
		sh, maps, refusals := shapeOf(mapKind(s.Kind), st)
		if note := columnNames(st); note != "" {
			add("column_names:"+name, cdcnative.SevNote, name, note)
		}
		for _, f := range refusals {
			add(itemTypeRefused, cdcnative.SevBlocker, name+"."+f, "The column "+f+" cannot be carried to the target.")
		}
		for i, mp := range maps {
			if slices.Contains(mp.Conditional, "mysql_zero_date") {
				// the runner applies the rule (ZeroDates.java); named from the catalog, the data is not scanned
				add("zero_date:"+name+"."+st.Columns[i].Source(), cdcnative.SevNote, "", zeroDateNote(name, st.Columns[i].Source(), st.Columns[i].Nullable, st.Columns[i].KeyOrdinal > 0))
			} else if len(mp.Conditional) > 0 {
				// the forward function is applied between the runner and the applier (cdcrun); the scan of the data for the value it concerns is not built
				add("conditional_not_scanned:"+name+"."+st.Columns[i].Source(), cdcnative.SevNote, "", "The column may hold "+strings.Join(mp.Conditional, ", ")+" (changed on the way, see the type table); the data was not scanned for it.")
			}
			for _, code := range mp.Acks {
				add("type:"+name+"."+st.Columns[i].Source()+":"+code, cdcnative.SevAcknowledge, "", mp.Note)
			}
		}
		if len(sh.Key) == 0 {
			add(cdcnative.ItemInsertOnly, cdcnative.SevAcknowledge, name, "The table has no primary key: only its inserts are carried; an update or a delete blocks it.")
		}
	}
	if res.Head != nil {
		switch s.Kind {
		case "mysql", "mariadb":
			if res.Head.Position.GTID != "" && len(res.Head.Position.Order) == 0 && strings.Contains(res.Head.Text, ":") {
				// GTID: the position is the executed set (cce.GTIDContains), nothing to acknowledge
			} else if s.Kind == "mysql" {
				add(itemNoGTID, cdcnative.SevAcknowledge, "", "The source has no GTID: the position is the binary log file and offset, and a failover of the source ends the mirror.")
			}
		}
	}
	if res.Retention != nil && res.Retention.RetentionSeconds >= 0 && res.Retention.RetentionSeconds < 3*24*3600 {
		add("short_retention:"+fmt.Sprint(res.Retention.RetentionSeconds), cdcnative.SevAcknowledge, "", "The source keeps its log for only a short time; a mirror that falls behind it is lost.")
	}
	if it, ok := writesToSourceItem(s.Kind); ok {
		add(it.ID, it.Severity, it.Subject, it.Text)
	}
	if s.Kind == "db2" {
		hb := cdcstore.HeartbeatOf(m.Options)
		mirrored := map[string]bool{}
		for _, t := range tableSources(recs) {
			mirrored[t[0]+"."+t[1]] = true
		}
		for _, it := range heartbeatItems(hb, mirrored, res.Heartbeat) {
			add(it.ID, it.Severity, it.Subject, it.Text)
		}
	}
	add(cdcnative.ItemNotTested, cdcnative.SevNote, "", "Only self-managed servers are tested (decision P25-9).")
	r.Finish()
	return r, nil
}

// dbzShapes reads the shapes of the selected tables, by source name, with the refusals as an error.
func (d *Driver) dbzShapes(ctx context.Context, m cdcstore.Mirror, s cdcstore.Source, recs []cdcstore.TableRecord) (map[string]cdcnative.TableShape, error) {
	res, err := d.dbzObserve(ctx, m, s, recs, false)
	if err != nil {
		return nil, err
	}
	out := map[string]cdcnative.TableShape{}
	for _, st := range res.Structures {
		st, ferr := cce.FoldColumnNames(cce.Kind(s.Kind), m.NameCase, st)
		if ferr != nil {
			return nil, problem.New(problem.Conflict, ferr.Error())
		}
		sh, _, refusals := shapeOf(mapKind(s.Kind), st)
		if len(refusals) > 0 {
			return nil, problem.New(problem.Conflict, "The table "+st.Table.String()+" has columns that cannot be carried: "+strings.Join(refusals, ", "))
		}
		out[st.Table.String()] = sh
	}
	return out, nil
}

// dbzPrepareSource makes the progress row at the first position of the snapshot; nothing is made at the source.
func (d *Driver) dbzPrepareSource(ctx context.Context, m cdcstore.Mirror, s cdcstore.Source) error {
	if err := d.Run.PutObject(ctx, m.ID, "target", "progress_row", fmt.Sprint(m.ID), "planned"); err != nil {
		return err
	}
	var stmts []string
	stmts = append(stmts, cdcnative.ProgressDDL...)
	start := cce.Position{Kind: cce.Kind(s.Kind), Order: cdcrun.SnapshotOrder(cce.Kind(s.Kind), 0)}
	pj, _ := sqlx.QuoteLiteral(cdcnative.EncodePosition(start))
	stmts = append(stmts, fmt.Sprintf(`INSERT INTO kingres_mirror.progress (mirror_id, term, commit_seq, position, "order", restore_epoch) VALUES (%d, %d, 0, %s::jsonb, '\x%s'::bytea, %d) ON CONFLICT (mirror_id) DO NOTHING`,
		m.ID, m.Term, pj, hex.EncodeToString(start.Order), m.RestoreEpoch))
	if err := d.Nodes.Router(ctx, m.Database, stmts); err != nil {
		return fmt.Errorf("the progress row: %w", err)
	}
	return d.Run.PutObject(ctx, m.ID, "target", "progress_row", fmt.Sprint(m.ID), "created")
}

// ItemConnectorWritesOracle names the acknowledgement of the one connector that writes to its source by itself (design P25-10, C10): Oracle's creates a flush table in the
// connector user's schema, so that LogMiner sees the redo. The runner refuses a start without it.
const ItemConnectorWritesOracle = "connector_writes:oracle"

// writesToSourceItem is the acknowledgement item of a kind whose connector writes to the source.
func writesToSourceItem(kind string) (cdcnative.Item, bool) {
	if kind != "oracle" {
		return cdcnative.Item{}, false
	}
	return cdcnative.Item{ID: ItemConnectorWritesOracle, Severity: cdcnative.SevAcknowledge,
		Text: "The Oracle connector creates one table in the connector user's schema and writes to it (a flush table, so that LogMiner sees the redo); nothing else is written to the source."}, true
}

// MirrorAcks is the list of acknowledgements that the start frame of the runner carries, in order: the ones of the connector itself (the runner refuses a start of a kind that
// writes to its source without the acknowledgement of it). The acknowledgements of types and columns are the cluster's own and name source columns, which the runner's check of the
// shape of a name does not take (found by the end-to-end trial on Db2: type:SRC.ITEMS.LABEL:codepage).
func MirrorAcks(m cdcstore.Mirror) []string {
	var out []string
	for k := range optionsAcks(m) {
		if !strings.HasPrefix(k, "connector_writes:") {
			continue
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// columnNames says, for a table whose target column names are not the source names (Oracle and Db2 upper case names), each source column name and its target name; "" when no
// name changes.
func columnNames(st *cce.Structure) string {
	var parts []string
	changed := false
	for _, c := range st.Columns {
		if c.SourceName != "" {
			changed = true
		}
		parts = append(parts, c.Source()+" -> "+c.Name)
	}
	if !changed {
		return ""
	}
	return "The target column names of " + st.Table.String() + " (an upper case source name is made lower case, a mixed case name stays): " + strings.Join(parts, ", ") + "."
}
