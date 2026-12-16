// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerreport"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The check "anchors" of a verification task and the reports of the checks (contract 0.36.0, phase 18 task 1).

// anchorsResult is the overall result of the items of a check: failed when one failed, incomplete when one is, ok only when every item is.
func anchorsResult(items []api.LedgerAnchorCheckItem) string {
	res := api.CheckOK
	for _, it := range items {
		switch it.Result {
		case api.CheckFailed:
			return api.CheckFailed
		case api.CheckOK:
		default:
			res = api.CheckIncomplete
		}
	}
	return res
}

// anchorsSummary says in one sentence what the check found.
func anchorsSummary(c api.LedgerAnchorsCheck, result string) string {
	var ok, failed, incomplete int
	for _, it := range c.Items {
		switch it.Result {
		case api.CheckOK:
			ok++
		case api.CheckFailed:
			failed++
		default:
			incomplete++
		}
	}
	s := fmt.Sprintf("%s: %d anchor(s) verified, %d failed, %d incomplete (not ok: an input was missing), %d checkpoint(s) covered", result, ok, failed, incomplete, c.CheckpointsChecked)
	if c.Truncated {
		s += "; more anchor records exist than one run reads: only the newest were checked, the older ones were not"
	}
	return s
}

// stepAnchorsCheck runs the check "anchors" for a verification task, stores its report and returns the findings that fail the task (a failed item;
// an incomplete item does not fail the task, and is never reported as ok: the report and the detail of the task say so).
func (o *Ops) stepAnchorsCheck(ctx context.Context, env *task.Env, p verifyParams) ([]string, error) {
	started := time.Now().UTC()
	// what the last check without a failed item verified: the largest size below the first record it could not verify (what it left incomplete is read
	// again), and the largest anchored size of each target that it verified (a lower one now is a finding)
	var since int64
	previous := map[int64]int64{}
	prev, err := o.LedgerReports.List(ctx, ledgerreport.Filter{Database: p.Database, Kind: api.CheckKindAnchors, Limit: 20})
	if err != nil {
		return nil, err
	}
	for _, r := range prev {
		if r.Anchors == nil || r.Result == api.CheckFailed {
			continue
		}
		since, previous = verifiedPart(r.Anchors.Items)
		break
	}
	if p.Scope != "sinceLastVerified" {
		since = 0
	}
	doc, err := o.LedgerAnchors(ctx, p.Database, p.Scope, since, previous)
	if err != nil {
		return nil, err
	}
	res := anchorsResult(doc.Items)
	tid := env.Task.ID
	rep := api.LedgerCheckReport{DatabaseName: p.Database, Kind: api.CheckKindAnchors, Source: api.CheckSourceTask, TaskID: &tid, Result: res,
		Summary: anchorsSummary(doc, res), StartedAt: started, FinishedAt: time.Now().UTC(), Anchors: &doc}
	var term scheduler.Term
	if o.LedgerTerm != nil {
		t, ok := o.LedgerTerm()
		if !ok {
			return nil, errors.New("this server no longer holds the term of the manager leader, so the report is not written; start the verification again")
		}
		term = t
	}
	stored, err := o.LedgerReports.Put(ctx, term, rep)
	if err != nil {
		return nil, err
	}
	_ = o.LedgerReports.Prune(ctx, term, p.Database, 200)
	_ = env.SetDetail(ctx, fmt.Sprintf("Anchors check report %d: %s", stored.ID, rep.Summary))
	var findings []string
	for _, it := range doc.Items {
		if it.Result != api.CheckFailed {
			continue
		}
		for _, pr := range it.Problems {
			if pr.Result == api.CheckFailed {
				findings = append(findings, fmt.Sprintf("%s anchor of size %d at %s: %s (%s)", it.Kind, it.AggregateSize, it.TargetName, pr.Code, pr.Detail))
			}
		}
	}
	return findings, nil
}

// ListCheckReports is listLedgerCheckReports.
func (o *Ops) ListCheckReports(ctx context.Context, db, kind string, taskID int64, p store.Page) (api.LedgerCheckReportPage, error) {
	page := api.LedgerCheckReportPage{Items: []api.LedgerCheckReport{}}
	if o.LedgerReports == nil {
		return page, nil
	}
	if _, err := ledgerDB(db); err != nil {
		return page, err
	}
	before, _, err := store.DecodeKey(p.Cursor)
	if err != nil {
		return page, problem.Validation("The cursor is not valid.", field("cursor", "not a cursor issued by this server", "invalid_cursor"))
	}
	rows, err := o.LedgerReports.List(ctx, ledgerreport.Filter{Database: db, Kind: kind, TaskID: taskID, Before: before, Limit: p.Limit + 1})
	if err != nil {
		return page, err
	}
	if len(rows) > p.Limit {
		next := store.EncodeKey(rows[p.Limit-1].ID)
		page.NextCursor = &next
		rows = rows[:p.Limit]
	}
	if rows == nil {
		rows = []api.LedgerCheckReport{} // a store that found none answers nil; the contract says an array
	}
	page.Items = rows
	return page, nil
}

// GetCheckReport is getLedgerCheckReport.
func (o *Ops) GetCheckReport(ctx context.Context, db string, id int64) (api.LedgerCheckReport, error) {
	if o.LedgerReports == nil {
		return api.LedgerCheckReport{}, problem.New(problem.NotFound, "No such report.")
	}
	if _, err := ledgerDB(db); err != nil {
		return api.LedgerCheckReport{}, err
	}
	r, err := o.LedgerReports.Get(ctx, db, id)
	if errors.Is(err, ledgerreport.ErrNotFound) {
		return r, problem.New(problem.NotFound, "No such report.")
	}
	return r, err
}

// verifiedPart is what a check verified: since is the largest size such that every record of that size or below was ok (the first record that was not ok
// ends it), and previous is the largest ok anchored size of each target.
func verifiedPart(items []api.LedgerAnchorCheckItem) (since int64, previous map[int64]int64) {
	previous = map[int64]int64{}
	firstBad := int64(-1)
	var top int64
	for _, it := range items {
		if it.AnchorID == nil {
			continue
		}
		if it.AggregateSize > top {
			top = it.AggregateSize
		}
		if it.Result != api.CheckOK {
			if firstBad < 0 || it.AggregateSize < firstBad {
				firstBad = it.AggregateSize
			}
			continue
		}
		if it.TargetID != nil && it.AggregateSize > previous[*it.TargetID] {
			previous[*it.TargetID] = it.AggregateSize
		}
	}
	if firstBad >= 0 {
		return firstBad - 1, previous
	}
	return top, previous
}
