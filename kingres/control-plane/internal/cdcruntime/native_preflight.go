// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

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
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return cdcnative.Report{}, err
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
	return cdcnative.PGPreflight(facts, cdcnative.PreflightRequest{Acknowledged: acks, SnapshotMode: preflightMode, CanEmitMessage: emit}), nil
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
	digest, _ := in.Request["preflightDigest"].(string)
	base, err := d.report(ctx, m, optionsAcks(m))
	if err != nil {
		return err
	}
	if digest != base.Digest {
		return problem.New(problem.PreflightStale, "The source or the selection changed since the preflight that was read: run the preflight again.")
	}
	if blockers, _ := base.Blockers(); blockers > 0 {
		return problem.New(problem.Conflict, "The preflight has a blocker: run it again after the source is fixed.")
	}
	given := optionsAcks(m)
	for k := range ackList(in.Request["acknowledge"]) {
		given[k] = true
	}
	var open []string
	for _, it := range base.Items {
		if it.Severity == cdcnative.SevAcknowledge && !given[cdcnative.AckCode(it.ID, it.Subject)] {
			open = append(open, cdcnative.AckCode(it.ID, it.Subject))
		}
	}
	if len(open) > 0 {
		sort.Strings(open)
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/acknowledge", Message: "the item " + open[0] + " needs its acknowledgement", Code: "ack_required"})
	}
	return nil
}
