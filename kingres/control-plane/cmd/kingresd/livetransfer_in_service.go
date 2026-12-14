// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// liveInService implements livetransfer.InService: the preview, the start, the report and the cutover of an incoming transfer. It never makes an object on a server
// itself; the tasks do.
type liveInService struct {
	rec      liveInRecords
	src      liveInSource
	o        *ops.Ops
	rt       *liveInRuntime
	settings func(ctx context.Context) (api.LiveTransferSettings, error)
	submit   func(ctx context.Context, kind string, id int64, in livetransfer.TaskInput, actor string) error
	changed  func()
}

var _ livetransfer.InService = (*liveInService)(nil)

func (s *liveInService) enabled(ctx context.Context) (api.LiveTransferSettings, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return set, err
	}
	if !set.Enabled {
		return set, problem.New(problem.UnsupportedOp, "Live transfer is switched off; turn on liveTransfer.enabled first.")
	}
	return set, nil
}

// preview reads the source and turns the problems of the choices into blockers of the report.
func (s *liveInService) preview(ctx context.Context, req livetransfer.InStartRequest, withDump bool) (liveInRead, error) {
	ok, err := s.rec.IsSource(ctx, req.ConnectionID)
	if err != nil {
		return liveInRead{}, err
	}
	if !ok {
		return liveInRead{}, livetransfer.ErrNoSource
	}
	got, err := s.src.read(ctx, req, withDump)
	if err != nil {
		return got, err
	}
	for _, p := range got.Problems {
		code, subject, _ := strings.Cut(p, ": ")
		got.Report.Items = append(got.Report.Items, livetransfer.Item{ID: "choice_invalid", Severity: livetransfer.Blocker, Subject: subject, Detail: code})
		got.Report.CanStart = false
	}
	return got, nil
}

// Preview implements InService.
func (s *liveInService) Preview(ctx context.Context, req livetransfer.InStartRequest) (livetransfer.InPreview, error) {
	if _, err := s.enabled(ctx); err != nil {
		return livetransfer.InPreview{}, err
	}
	got, err := s.preview(ctx, req, true)
	if err != nil {
		return livetransfer.InPreview{}, err
	}
	return livetransfer.InPreview{Report: got.Report, SourceVersion: got.Facts.Major, Tables: got.Tables}, nil
}

// Start implements InService; the order of the refusals follows the outgoing start.
func (s *liveInService) Start(ctx context.Context, by livetransfer.Actor, req livetransfer.InStartRequest) (livetransfer.Summary, error) {
	set, err := s.enabled(ctx)
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if err := s.o.IncomingCheckStart(ctx, req.Database, by.Name); err != nil {
		return livetransfer.Summary{}, err
	}
	got, err := s.preview(ctx, req, true)
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if !got.Report.CanStart {
		return livetransfer.Summary{}, &livetransfer.PreflightError{Report: got.Report}
	}
	if req.Digest != "" && req.Digest != got.Report.Digest {
		return livetransfer.Summary{}, livetransfer.ErrStale
	}
	n, err := s.rec.Active(ctx)
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if n >= set.MaxActive {
		return livetransfer.Summary{}, problem.New(problem.TransferInProgress, fmt.Sprintf("%d transfer(s) are active, and liveTransfer.maxActive is %d.", n, set.MaxActive))
	}
	prog := liveInProgress{Structure: got.Structure, Major: got.Facts.Major, Digests: map[string]string{}, Columns: map[string][]string{}}
	for _, q := range got.Selected {
		tb, ok := got.Facts.Table(q)
		if !ok {
			continue
		}
		prog.Digests[q] = tb.Digest
		for _, c := range tb.Structure.Columns {
			prog.Columns[q] = append(prog.Columns[q], c.Name)
		}
	}
	ack := req.Acknowledge
	if ack == nil {
		ack = []string{}
	}
	id, err := s.rec.Insert(ctx, liveInStart{Database: req.Database, ConnectionID: req.ConnectionID, Report: got.Report, Progress: prog, MaxActive: set.MaxActive, By: by,
		Options: liveInOptions{Tables: got.Tables, Acknowledge: ack, SourcePublication: req.SourcePublication, SourceDatabase: req.SourceDatabase, Role: by.Name,
			Locale: got.Facts.DatabaseLocale(), Extensions: got.Extensions}})
	var ma *maxActiveError
	if errors.As(err, &ma) {
		return livetransfer.Summary{}, problem.New(problem.TransferInProgress, fmt.Sprintf("%d transfer(s) are active, and liveTransfer.maxActive is %d.", ma.Active, set.MaxActive))
	}
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if s.changed != nil {
		s.changed()
	}
	if err := s.submit(ctx, livetransfer.KindInPrepare, id, livetransfer.TaskInput{TransferID: id}, by.Name); err != nil {
		_, _ = s.rec.Move(context.WithoutCancel(ctx), id, livetransfer.StateReady, livetransfer.StateFailed, "task_not_started")
		return livetransfer.Summary{}, err
	}
	return s.rec.Get(ctx, id)
}

// Report implements InService.
func (s *liveInService) Report(ctx context.Context, id int64) (livetransfer.InReport, error) {
	r, err := s.rec.Load(ctx, id)
	if err != nil {
		return livetransfer.InReport{}, err
	}
	sum, err := s.rec.Get(ctx, id)
	if err != nil {
		return livetransfer.InReport{}, err
	}
	out := livetransfer.InReport{Summary: sum, Report: r.Report}
	out.Level = sum.State == livetransfer.StateFinishing || sum.State == livetransfer.StateFinished || (sum.State == livetransfer.StateCutover && sum.Detail != nil && *sum.Detail == detailLevel)
	var paths map[string][2]string
	if s.rt != nil {
		paths, out.LagBytes, out.LagSeconds, out.RetainedBytes = s.rt.statsOf(id).snapshot()
	}
	byName := map[string]livetransfer.InTableReport{}
	for _, t := range r.Options.Tables {
		byName[t.Schema+"."+t.Name] = t
	}
	for _, t := range r.Tables {
		q := t.Schema + "." + t.Name
		tr := byName[q]
		tr.State, tr.RowsCopied, tr.RowsApplied, tr.LastCode, tr.Kind = t.State, t.RowsCopied, t.RowsApplied, t.LastCode, t.Kind
		if p, ok := paths[q]; ok {
			tr.Path, tr.PathReason = p[0], p[1]
		}
		out.Tables = append(out.Tables, tr)
	}
	return out, nil
}

// Cutover implements InService.
func (s *liveInService) Cutover(ctx context.Context, id int64, req livetransfer.InCutoverRequest) (livetransfer.Summary, error) {
	if _, err := s.enabled(ctx); err != nil {
		return livetransfer.Summary{}, err
	}
	if strings.TrimSpace(req.Confirm) != livetransfer.ConfirmWritersStopped {
		return livetransfer.Summary{}, livetransfer.ErrNotConfirmed
	}
	if req.Verification != livetransfer.VerifyCounts && req.Verification != livetransfer.VerifyChecksums {
		return livetransfer.Summary{}, problem.Validation("The verification is not one of counts or checksums.", problem.FieldError{Field: "/verification", Message: "counts or checksums; there is no way to skip it", Code: "enum"})
	}
	cur, err := s.rec.Get(ctx, id)
	if err != nil {
		return cur, err
	}
	if cur.Direction != "in" {
		return cur, livetransfer.ErrNotFound
	}
	// a cutover that did not end (a failed verification, a cancel, the bound) is asked again from the state cutover
	if cur.State != livetransfer.StateStreaming && cur.State != livetransfer.StateCutover {
		return cur, livetransfer.ErrNotStreaming
	}
	if !req.AcknowledgeLedgerRestart {
		if rec, err := s.rec.Load(ctx, id); err == nil {
			for _, t := range rec.Options.Tables {
				if t.State != "excluded" && t.Proposal != nil && t.Proposal.Ledger != "" {
					return cur, problem.New(problem.AcknowledgementMissing, "Tables of this transfer become ledger tables at the finish; their history starts there. Set acknowledgeLedgerRestart to accept it.")
				}
			}
		}
	}
	in := livetransfer.TaskInput{TransferID: id, Verification: req.Verification, AcknowledgeLedgerRestart: req.AcknowledgeLedgerRestart, Acknowledge: req.Acknowledge}
	if err := s.submit(ctx, livetransfer.KindInCutover, id, in, "system"); err != nil {
		return cur, err
	}
	return s.rec.Get(ctx, id)
}

// The detail of a transfer that an administrator paused names the state it goes back to; a pause that the transfer made itself (structure_changed, a secret that is
// gone) has another detail and is not resumed by resume.
const pausedByAdminPrefix = "paused_by_admin:"

// Pause implements InService: a copying or streaming transfer goes to paused with the state it came from in the detail. The goroutines of the transfer stop at the next pass
// of the keeper (the applier at a transaction boundary: the progress row makes the cut exact); the slot stays, and the cap on its WAL still runs (rule R8). A table that
// was being copied is copied again when the transfer is resumed (a copy cannot continue: its snapshot belongs to its session).
func (s *liveInService) Pause(ctx context.Context, id int64) (livetransfer.Summary, error) {
	cur, err := s.rec.Get(ctx, id)
	if err != nil {
		return cur, err
	}
	if cur.Direction != "in" {
		return cur, problem.New(problem.UnsupportedOp, "Only an incoming transfer can be paused.")
	}
	if cur.State == livetransfer.StatePaused && cur.Detail != nil && strings.HasPrefix(*cur.Detail, pausedByAdminPrefix) {
		return cur, nil
	}
	if cur.State != livetransfer.StateCopying && cur.State != livetransfer.StateStreaming {
		return cur, problem.New(problem.TransferNotReady, "Only a copying or streaming transfer can be paused; this one is "+cur.State+".")
	}
	moved, err := s.rec.Move(ctx, id, cur.State, livetransfer.StatePaused, pausedByAdminPrefix+cur.State)
	if err != nil {
		return cur, err
	}
	if !moved {
		return cur, problem.New(problem.TransferNotReady, "The transfer changed state; read it and ask again.")
	}
	if s.changed != nil {
		s.changed()
	}
	return s.rec.Get(ctx, id)
}

// Resume implements InService: a transfer that an administrator paused goes back to the state it was in.
func (s *liveInService) Resume(ctx context.Context, id int64) (livetransfer.Summary, error) {
	cur, err := s.rec.Get(ctx, id)
	if err != nil {
		return cur, err
	}
	if cur.Direction != "in" {
		return cur, problem.New(problem.UnsupportedOp, "Only an incoming transfer can be resumed.")
	}
	if cur.State == livetransfer.StatePaused && cur.Detail != nil && strings.HasPrefix(*cur.Detail, postcopyFailedPrefix) {
		// the postcopy gave up (the indexes could not be made): once the cause is mended the postcopy is asked for again
		moved, err := s.rec.Move(ctx, id, livetransfer.StatePaused, livetransfer.StateCopying, "")
		if err != nil {
			return cur, err
		}
		if !moved {
			return cur, problem.New(problem.TransferNotReady, "The transfer changed state; read it and ask again.")
		}
		if s.changed != nil {
			s.changed()
		}
		return s.rec.Get(ctx, id)
	}
	if cur.State != livetransfer.StatePaused || cur.Detail == nil || !strings.HasPrefix(*cur.Detail, pausedByAdminPrefix) {
		return cur, problem.New(problem.TransferNotReady, "Only a transfer that an administrator paused, or one that gave up its postcopy, can be resumed; this one is "+cur.State+".")
	}
	back := strings.TrimPrefix(*cur.Detail, pausedByAdminPrefix)
	if back != livetransfer.StateCopying && back != livetransfer.StateStreaming {
		return cur, problem.New(problem.TransferNotReady, "The state to go back to is not known.")
	}
	moved, err := s.rec.Move(ctx, id, livetransfer.StatePaused, back, "")
	if err != nil {
		return cur, err
	}
	if !moved {
		return cur, problem.New(problem.TransferNotReady, "The transfer changed state; read it and ask again.")
	}
	if s.changed != nil {
		s.changed()
	}
	return s.rec.Get(ctx, id)
}
