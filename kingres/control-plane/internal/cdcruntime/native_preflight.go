// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// IncrementalMinBytes is the table size from which the preflight offers the incremental snapshot by itself; the native runner copies every table that way (chunks between
// watermarks), so the preflight is always asked for it and names the acknowledgement of the log message.
const preflightMode = "incremental"

// ackList reads a list of codes from a request map or the options of the mirror.
func ackList(v any) map[string]bool {
	out := map[string]bool{}
	switch l := v.(type) {
	case []any:
		for _, x := range l {
			if s, ok := x.(string); ok {
				out[s] = true
			}
		}
	case []string:
		for _, s := range l {
			out[s] = true
		}
	}
	return out
}

func optionsAcks(m cdcstore.Mirror) map[string]bool {
	var o map[string]any
	_ = json.Unmarshal(m.Options, &o)
	return ackList(o["acknowledge"])
}

// report reads the facts of the source for the selected tables and makes the report with the given acknowledgements.
func (d *Driver) report(ctx context.Context, m cdcstore.Mirror, acks map[string]bool) (cdcnative.Report, error) {
	rep, err := d.sourceReport(ctx, m, acks)
	if err != nil {
		return rep, err
	}
	return d.withTargetCheck(ctx, m, rep), nil
}

// withTargetCheck adds the blocker of a target database that does not exist (the mirror does not create it, and its start would fail with "database does not exist"). Only the
// answer 3D000 of the server counts: any other failure to open the target is left to the steps that use it, and a driver without a target session checks nothing.
func (d *Driver) withTargetCheck(ctx context.Context, m cdcstore.Mirror, rep cdcnative.Report) cdcnative.Report {
	if d.Target == nil {
		return rep
	}
	c, err := d.Target(ctx, m.Database)
	if err == nil {
		if c != nil {
			_ = c.Close(context.WithoutCancel(ctx))
		}
		return rep
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "3D000" {
		rep.Items = append(rep.Items, cdcnative.Item{ID: cdcnative.ItemTargetMissing, Severity: cdcnative.SevBlocker, Subject: m.Database, Text: "The target database " + m.Database + " does not exist in this cluster; create it first (the mirror does not create it)."})
		rep.Finish()
	}
	return rep
}

func (d *Driver) sourceReport(ctx context.Context, m cdcstore.Mirror, acks map[string]bool) (cdcnative.Report, error) {
	if src, err := d.Run.GetSource(ctx, m.SourceID); err == nil && src.Kind != "postgres" {
		return d.dbzReport(ctx, m, src, acks)
	}
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return cdcnative.Report{}, err
	}
	insertOnly := map[string]bool{}
	for _, t := range recs {
		insertOnly[t.SourceSchema+"."+t.SourceTable] = t.InsertOnly
	}
	var sel []string
	for _, t := range tableSources(recs) {
		sel = append(sel, t[0]+"."+t[1])
	}
	dl, err := d.Sources.Dialer(ctx, m)
	if err != nil {
		return cdcnative.Report{}, err
	}
	q, err := dl.Query(ctx)
	if err != nil {
		return cdcnative.Report{}, fmt.Errorf("the source: %w", err)
	}
	defer q.Close(context.Background())
	if err := intransfer.ReadOnlySession(ctx, q); err != nil {
		return cdcnative.Report{}, err
	}
	_, facts, err := intransfer.ReadSourceFacts(ctx, q, intransfer.Selection{Tables: sel})
	if err != nil {
		return cdcnative.Report{}, err
	}
	var emit bool
	if err := q.QueryRow(ctx, cdcnative.CanEmitMessageQuery).Scan(&emit); err != nil {
		return cdcnative.Report{}, err
	}
	return cdcnative.PGPreflight(facts, cdcnative.PreflightRequest{Acknowledged: acks, SnapshotMode: preflightMode, CanEmitMessage: emit, InsertOnly: insertOnly}), nil
}

// preflightBegin moves the mirror to preflight (the request's edge) and refuses a source this reader does not run.
func (d *Driver) preflightBegin(ctx context.Context, in TaskInput) error {
	m, _, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	if m.State == "preflight" {
		return nil
	}
	_, err = d.Run.Transition(ctx, m.ID, cdcmirror.ReqPreflight, "")
	return err
}

// preflightRun makes the report, stores it in the record, and moves the mirror to ready (no blocker) or back to draft. An open acknowledgement does not stop ready: the start
// names the acknowledgements and refuses while one is open. A source that cannot be read fails the mirror's preflight and leaves the mirror a draft with the reason.
func (d *Driver) preflightRun(ctx context.Context, in TaskInput) error {
	m, _, err := d.nativeMirror(ctx, in)
	if err != nil {
		return err
	}
	rep, err := d.report(ctx, m, optionsAcks(m))
	if err != nil {
		_, _ = d.Run.SystemTransition(context.WithoutCancel(ctx), m.ID, cdcmirror.Draft, "preflight_failed", clipText(err.Error()))
		return err
	}
	b, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	if err := d.Run.PutPreflight(ctx, m.ID, b); err != nil {
		return err
	}
	if blockers, _ := rep.Blockers(); blockers > 0 {
		_, err = d.Run.SystemTransition(ctx, m.ID, cdcmirror.Draft, "preflight_blockers", "")
		return err
	}
	_, err = d.Run.SystemTransition(ctx, m.ID, cdcmirror.Ready, "preflight_ok", "")
	return err
}

// checkStart is the check of the start (cdc.prepare, first step): the digest of the request is the digest of the report made now (409 preflight_stale: the source changed since
// the person read the report), no blocker is left, and every acknowledgement item is named by the options of the mirror or the request (422 ack_required, naming the item).
func (d *Driver) checkStart(ctx context.Context, m cdcstore.Mirror, in TaskInput) error {
	base, err := d.report(ctx, m, optionsAcks(m))
	if err != nil {
		return err
	}
	return startAnswer(base, in, optionsAcks(m))
}

// startAnswer is the decision of checkStart over the report made now: the digest of the request equals the digest of the report (409 preflight_stale), no blocker is left and
// every acknowledgement item is given by the options of the mirror (given) or the request (422 preflight_failed with the blockers and the open items, or 422 ack_required).
func startAnswer(base cdcnative.Report, in TaskInput, given map[string]bool) error {
	digest, _ := in.Request["preflightDigest"].(string)
	if digest != base.Digest {
		return problem.New(problem.PreflightStale, "The source or the selection changed since the preflight that was read: run the preflight again.")
	}
	var blockers []map[string]string
	for _, it := range base.Items {
		if it.Severity == cdcnative.SevBlocker {
			blockers = append(blockers, map[string]string{"id": it.ID, "subject": it.Subject, "text": it.Text})
		}
	}
	for k := range ackList(in.Request["acknowledge"]) {
		given[k] = true
	}
	var open []string
	for _, it := range base.Items {
		if it.Severity == cdcnative.SevAcknowledge && !given[cdcnative.AckCode(it.ID, it.Subject)] {
			open = append(open, cdcnative.AckCode(it.ID, it.Subject))
		}
	}
	sort.Strings(open)
	if len(blockers) > 0 {
		// the blockers and the acknowledgements still open are both told, so that one answer says everything the person has to do
		p := problem.New(problem.PreflightFailed, fmt.Sprintf("The preflight has %d blockers and %d acknowledgements are open; fix the source and run the preflight again.", len(blockers), len(open))).WithBlockers(blockers)
		for _, a := range open {
			p.Errors = append(p.Errors, problem.FieldError{Field: "/acknowledge", Message: "the item " + a + " needs its acknowledgement", Code: "ack_required"})
		}
		return p
	}
	if len(open) > 0 {
		var fes []problem.FieldError
		for _, a := range open {
			fes = append(fes, problem.FieldError{Field: "/acknowledge", Message: "the item " + a + " needs its acknowledgement", Code: "ack_required"})
		}
		p := problem.New(problem.AckRequired, fmt.Sprintf("%d acknowledgements are open: %s.", len(open), strings.Join(open, ", ")))
		p.Errors = fes
		return p
	}
	return nil
}

// CheckStart is the check of the start as the answer of the request (409 preflight_stale, 422 preflight_failed with the blockers and the open acknowledgements, 422 ack_required with
// every open acknowledgement), made before the task is created so that a refused start leaves no failed task behind. A source that is not PostgreSQL is checked by the task of the
// runner; the check is the same one that cdc.prepare makes again as its first step.
func (d *Driver) CheckStart(ctx context.Context, mirrorID int64, req map[string]any) error {
	if d.Run == nil || d.Sources == nil {
		return nil
	}
	m, err := d.Run.GetMirror(ctx, mirrorID)
	if err != nil {
		return err
	}
	s, err := d.Run.GetSource(ctx, m.SourceID)
	if err != nil {
		return err
	}
	if s.Kind != "postgres" && !(debeziumKind(s.Kind) && d.Observer != nil) {
		return nil
	}
	chk := d.checkStart
	if d.startCheck != nil {
		chk = d.startCheck
	}
	return chk(ctx, m, TaskInput{MirrorID: mirrorID, Request: req})
}
