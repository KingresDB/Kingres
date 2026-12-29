// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// SubjectType is the subject type of the task of a failover (contract table of task kinds).
const SubjectType = "server"

// Service is the failover as the HTTP layer uses it: the request, the plan, the
// status and the reports. It runs on the manager leader.
type Service struct {
	Runner *Runner
	Conns  Conns
	// Engine returns the task engine, nil before it exists.
	Engine func() *task.Engine
	// Background runs f in the background, waited for at shutdown; BGFn returns the
	// context of background runs.
	Background func(f func())
	BGFn       func() context.Context
	Audit      func(ctx context.Context, ev audit.Event)
	Log        *slog.Logger

	// releaseMu serializes the declarations of lost standbys with the records that rely on them (recordReleasing).
	releaseMu sync.Mutex
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.DiscardHandler)
}

// Definitions returns the task definition.
func (s *Service) Definitions() []task.Definition {
	if s.Runner.NewerTask == nil {
		s.Runner.NewerTask = s.hasNewerTask
	}
	onFail := s.Runner.OnFail(func(ctx context.Context, id int64, outcome, text string) {
		rows := &PGRows{Conns: s.Conns, TaskID: id}
		if err := rows.Abandon(ctx, outcome, text); err != nil {
			s.log().Warn("failover: closing the record of a run", "task", id, "error", err)
		}
	})
	// The restore of the preferred primaries is the same steps over other groups: a second kind, the same runner.
	return []task.Definition{s.Runner.Definition(onFail), s.Runner.DefinitionOf(KindRestore, onFail)}
}

func (s *Service) sys(ctx context.Context, f func(c *pgx.Conn) error) error {
	c, err := s.Conns.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return f(c)
}

func refusalProblem(r *Refusal) error {
	return problem.New(problem.Code(r.Code), r.Message)
}

// Resolve turns a request into the input of the task (or a problem).
func (s *Service) Resolve(ctx context.Context, actor, server string, req Request) (Input, error) {
	var errs []problem.FieldError
	if req.Mode != ModeHard && req.Mode != ModeGraceful {
		errs = append(errs, problem.FieldError{Field: "/mode", Message: "must be hard or graceful", Code: "unknown_value"})
	}
	if len(req.Comment) > 500 {
		errs = append(errs, problem.FieldError{Field: "/comment", Message: "at most 500 characters", Code: "out_of_range"})
	}
	for _, c := range req.Comment {
		if c < 0x20 && c != 0x0a && c != 0x09 {
			errs = append(errs, problem.FieldError{Field: "/comment", Message: "must not contain control characters", Code: "invalid_value"})
			break
		}
	}
	seen := map[int32]bool{}
	for i, g := range req.ShardGroupIDs {
		if g < 0 || seen[g] {
			errs = append(errs, problem.FieldError{Field: "/shardGroupIds/" + strconv.Itoa(i), Message: "must be a group id, once", Code: "out_of_range"})
		}
		seen[g] = true
	}
	targets := map[int32]string{}
	for i, t := range req.Targets {
		if _, dup := targets[t.ShardGroupID]; dup || t.ServerID == "" {
			errs = append(errs, problem.FieldError{Field: "/targets/" + strconv.Itoa(i), Message: "one target per group, with a server", Code: "out_of_range"})
		}
		targets[t.ShardGroupID] = t.ServerID
	}
	if len(errs) > 0 {
		return Input{}, problem.Validation("The failover request is invalid.", errs...)
	}
	nodes, err := s.Runner.Cat.Nodes(ctx, SystemDB)
	if err != nil {
		return Input{}, problem.New(problem.ServiceUnavailable, "The catalog cannot be read now.").WithRetryAfter(5)
	}
	known := false
	for _, n := range nodes {
		if n.Host == server {
			known = true
		}
	}
	if !known {
		return Input{}, problem.New(problem.NotFound, "No server "+server+" in the cluster.")
	}
	groups := GroupsOn(nodes, server)
	if len(req.ShardGroupIDs) > 0 {
		groups = append([]int32(nil), req.ShardGroupIDs...)
		sort.Slice(groups, func(i, j int) bool { return groups[i] < groups[j] })
	}
	in := map[int32]bool{}
	for _, g := range groups {
		in[g] = true
	}
	for g := range targets {
		// A target names a group that the request fails over, also when the request does not name groups (all of the server's) (F4-15).
		if !in[g] {
			return Input{}, problem.New(problem.Unprocessable, fmt.Sprintf("A target names shard group %d, which the request does not fail over.", g))
		}
	}
	if req.Mode == ModeHard && in[0] && req.AllowDataLoss && !req.ActorIsAdmin {
		return Input{}, problem.New(problem.Forbidden, "A hard failover of the map group that accepts a loss of data needs the role kingres_admin.")
	}
	// A hard failover that includes the map group is, for this task, the failover of a live leader's server: it runs here, on the server of the map
	// group's primary, because a server whose primary of the map group is not heard is taken by the bootstrap and never gets here.
	return Input{Mode: req.Mode, ServerID: server, Groups: groups, Targets: targets, AllowDataLoss: req.AllowDataLoss,
		Comment: req.Comment, Trigger: "manual", RequestedBy: actor, MapLive: req.Mode == ModeHard && in[0]}, nil
}

// TwoServerWarning is the warning of a plan for a cluster of two servers (issue 111): there is no majority once one server is lost.
const TwoServerWarning = "This cluster has two servers, so no majority exists once one of them is lost: if the lost server ran the manager leader, the survivor cannot elect a leader, " +
	"its primary is stopped by its lease watchdog after a few seconds, no automatic failover can run, and a hard failover sent to the survivor is refused because a minority never promotes " +
	"the map group. Start the lost server again, or add a third server; see the failover guide."

// Plan reads the state and answers what the request would do. The positions are read
// now, while the old primary may still be writing, so the verdict is a first
// assessment; the task reads them again after the old primary is fenced and decides.
func (s *Service) Plan(ctx context.Context, in Input) (Plan, error) {
	r := s.Runner
	out := Plan{GeneratedAt: time.Now().UTC(), Kind: "failover", Mode: in.Mode, ServerID: &in.ServerID, Blockers: []Blocker{}, Groups: []GroupPlan{}, Warnings: []string{}}
	if in.Mode == ModeRestore {
		out.Kind, out.ServerID = "restorePreferredPrimaries", nil
	}
	if members, err := r.Plan.Members(ctx); err == nil && len(members) == 2 {
		out.Warnings = append(out.Warnings, TwoServerWarning)
	}
	if ref := r.Preflight(ctx, in); ref != nil {
		out.Blockers = append(out.Blockers, Blocker{Code: ref.Code, ShardGroupID: ref.Group, Message: ref.Message})
	}
	nodes, _ := r.Cat.Nodes(ctx, SystemDB)
	for _, g := range in.Groups {
		gp := GroupPlan{ShardGroupID: g, IsMapGroup: g == 0, FromServerID: in.oldOf(g), Candidates: []CandidateOut{}, MovesTheManager: g == 0,
			Steps: stepNamesOf(in), DataLoss: DataLoss{Verdict: VerdictUnknown, AsyncDatabases: []string{}, UnreadableServerIDs: []string{}}}
		recs, err := r.Plan.Standbys(ctx, g)
		if err != nil {
			return out, err
		}
		var ready []StandbyRec
		for _, st := range recs {
			if st.State == "ready" {
				ready = append(ready, st)
			}
		}
		if len(ready) == 0 {
			out.Groups = append(out.Groups, gp)
			continue
		}
		listed, listedOK := r.primaryNamesOf(ctx, in.oldOf(g), g)
		reads := make([]Candidate, 0, len(ready))
		for _, st := range ready {
			cctx, cancel := context.WithTimeout(ctx, orDur(r.PositionTimeout, 5*time.Second))
			pos, err := r.Peers.Position(cctx, st.Server, g)
			cancel()
			cd := Candidate{StandbyID: st.ID, Server: st.Server, Readable: err == nil, Pos: pos, Preferred: r.Plan.Preferred(ctx, g, st.Server), RingDist: r.Plan.Ring(in.oldOf(g), st.Server)}
			cd.SyncState = syncStateOf(listed, listedOK, st.ID, err == nil && pos.ReceiverState == "streaming")
			switch {
			case err != nil:
				cd.Err = err.Error()
			case in.graceful() && pos.ReceiverState != "streaming":
				cd.Readable, cd.Err = false, "it does not stream from the primary"
			}
			reads = append(reads, cd)
		}
		facts, err := r.Plan.Facts(ctx, g)
		if err != nil {
			return out, err
		}
		ch := Choose(ChooseInput{Candidates: reads, Target: in.Targets[g], Facts: facts})
		d, l := marshalDecision(ch, facts, reads)
		_ = json.Unmarshal(d, &gp.Candidates)
		_ = json.Unmarshal(l, &gp.DataLoss)
		if in.graceful() {
			gp.DataLoss = DataLoss{Verdict: VerdictNone, Message: "A switchover loses nothing: the new primary is proven to hold everything the old one wrote, or the switchover does not happen.", AsyncDatabases: []string{}, UnreadableServerIDs: []string{}}
		}
		if ch.Chosen != nil {
			to := ch.Chosen.Server
			gp.ToServerID = &to
			est := int64(30)
			if in.graceful() {
				// A switchover stops the writes, stops the old primary cleanly, proves the standby, promotes it and moves the catalog of every database
				// (switchoverSeconds): the writes are stopped for all of it but the choice before and the lifting of the freeze after.
				catalogs := 1
				if dbs, derr := r.Cat.Databases(ctx); derr == nil {
					catalogs = len(dbs)
				}
				var pause int64
				est, pause = switchoverSeconds(catalogs)
				gp.WritesPausedSeconds = &pause
			}
			gp.EstimatedSeconds = &est
		}
		if !in.graceful() && !Accepts(ch.Verdict, in.AllowDataLoss) {
			gg := g
			out.Blockers = append(out.Blockers, Blocker{Code: string(problem.FailoverNeedsDecision), ShardGroupID: &gg, Message: ch.Message})
		}
		out.Groups = append(out.Groups, gp)
	}
	_ = nodes
	// The groups a restore leaves alone are in the plan as they are in the report: a group with no target, no candidates and no steps and the member
	// `skipped` (contract 0.18.0); dataLoss.message repeats the reason for a console that does not read the member.
	for _, sk := range in.Skipped {
		out.Groups = append(out.Groups, GroupPlan{ShardGroupID: sk.Group, IsMapGroup: sk.Group == 0, FromServerID: in.oldOf(sk.Group), Candidates: []CandidateOut{},
			Steps: []string{}, MovesTheManager: sk.Group == 0, Skipped: &SkippedOut{Reason: sk.Reason, Message: sk.Text},
			DataLoss: DataLoss{Verdict: VerdictNone, Message: "Skipped (" + sk.Reason + "): " + sk.Text, AsyncDatabases: []string{}, UnreadableServerIDs: []string{}}})
	}
	sort.Slice(out.Groups, func(i, j int) bool { return out.Groups[i].ShardGroupID < out.Groups[j].ShardGroupID })
	out.CanProceed = len(out.Blockers) == 0
	return out, nil
}

func stepNamesOf(in Input) []string {
	if in.graceful() {
		return switchoverStepNames()
	}
	return stepNames()
}

func stepNames() []string {
	out := []string{StepCheck}
	out = append(out, groupSteps...)
	return append(out, StepWriteReport)
}

// Start checks a request and starts the task, or answers the plan for a dry run, or
// resumes a task that waits for an operator. It returns exactly one of the task and
// the plan.
func (s *Service) Start(ctx context.Context, actor, server string, req Request) (*task.Task, *Plan, error) {
	eng := s.Engine()
	if eng == nil {
		return nil, nil, problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	}
	in, err := s.Resolve(ctx, actor, server, req)
	if err != nil {
		return nil, nil, err
	}
	a, err := s.active(ctx)
	if err != nil {
		return nil, nil, problem.New(problem.ServiceUnavailable, "The system database is not available.").WithRetryAfter(5)
	}
	if a != nil && a.State != task.Paused {
		return nil, nil, problem.New(problem.FailoverInProgress, "A failover is running (task "+strconv.FormatInt(a.ID, 10)+"); wait for it to end.")
	}
	if a != nil && a.Server != server {
		return nil, nil, problem.New(problem.FailoverInProgress, "A failover of server "+a.Server+" waits for an operator (task "+strconv.FormatInt(a.ID, 10)+"); resume or cancel it first.")
	}
	if a == nil {
		if ref := s.Runner.Preflight(ctx, in); ref != nil {
			if req.DryRun {
				p, perr := s.Plan(ctx, in)
				return nil, &p, perr
			}
			return nil, nil, refusalProblem(ref)
		}
	}
	if req.DryRun {
		p, err := s.Plan(ctx, in)
		return nil, &p, err
	}
	if !in.AllowDataLoss && a == nil {
		p, err := s.Plan(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		if !p.CanProceed {
			detail := "This failover could lose data; repeat the request with allowDataLoss set to true if you accept it, or ask for the plan with dryRun."
			for _, b := range p.Blockers {
				detail += fmt.Sprintf(" Shard group %s: %s", groupText(b.ShardGroupID), b.Message)
			}
			return nil, nil, problem.New(problem.FailoverNeedsDecision, detail).WithPlan(p)
		}
	}
	if a != nil {
		return s.resume(ctx, eng, a, actor, in)
	}
	var t task.Task
	record := func(ctx context.Context) (err error) {
		began := time.Now()
		t, err = eng.Submit(ctx, KindFailover, task.Subject{Type: SubjectType, ID: server}, in, actor)
		s.noteSlowRecord(server, began)
		return err
	}
	// Only a hard failover takes a server for lost (ReleaseStandbys).
	if in.Mode == ModeHard {
		err = s.recordReleasing(ctx, server, s.probeSubmit(server, in, actor), record)
	} else {
		err = record(ctx)
	}
	if errors.Is(err, task.ErrSubjectBusy) {
		return nil, nil, problem.New(problem.FailoverInProgress, "A failover of this server is already running.")
	}
	var x *task.ExcludedError
	if errors.As(err, &x) {
		return nil, nil, x.Problem()
	}
	if err != nil {
		return nil, nil, err
	}
	s.run(eng, t.ID)
	return &t, nil, nil
}

// releaseTTL is how long the standbys of a lost server stay declared gone by ReleaseStandbys. It is short because the step F0b of the task declares
// them gone again for its own time; a declaration that no task follows lapses soon.
const releaseTTL = time.Minute

// ReleaseStandbys is the part of step F0b that cannot wait for the task (ADR 0060): it declares the standbys of a server that is not live gone on THIS
// server, the one that runs the system database (the manager leader). The system database commits synchronously, and its synchronous standby may be on
// the lost server: a standby that vanished stays "streaming" until wal_sender_timeout (60 s) and in the list for standby-sync-grace (30 s) after that, and
// until then every commit of the system database waits, the insert of the failover task included, so that F0b, a step of that task, never gets to run.
// It does nothing for this server or a server that is live; a call that fails is logged (the list is then emptied by its own grace). Only the lists of
// groups whose primary runs here change, and only for the standbys on that server.
func (s *Service) ReleaseStandbys(ctx context.Context, server string) {
	s.releaseMu.Lock()
	defer s.releaseMu.Unlock()
	if s.lost(ctx, server) {
		s.release(ctx, server)
	}
}

// lost says whether the standbys of server are to be released for a failover of it: not this server, and not one that the tracker calls live.
func (s *Service) lost(ctx context.Context, server string) bool {
	return server != s.Runner.Plan.Self() && s.Runner.Plan.Live(ctx, server) != "live"
}

// release declares the standbys of server gone here and says whether this call made the declaration (false: one was in force, or the call failed).
func (s *Service) release(ctx context.Context, server string) bool {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	made, err := s.Runner.Peers.DeclareGone(cctx, s.Runner.Plan.Self(), server, releaseTTL)
	if err != nil {
		s.log().Warn("failover: the standbys of the lost server could not be declared gone here; commits of the system database may wait for the synchronous grace",
			"server", server, "error", err)
		return false
	}
	s.log().Info("failover: the standbys of the lost server are declared gone here, so that the records of the failover do not wait for them", "server", server)
	return made
}

// undoRelease takes back a declaration that release made for a failover that was then not recorded. It leaves it while a failover is unfinished (that one
// needs it) or when this cannot be read; a declaration that stays lapses after releaseTTL.
func (s *Service) undoRelease(ctx context.Context, server string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	a, err := s.active(cctx)
	switch {
	case err != nil:
		s.log().Warn("failover: the standbys of a server stay declared gone until the declaration lapses: the failovers cannot be read", "server", server, "error", err)
	case a != nil:
	default:
		if err := s.Runner.Peers.ClearGone(cctx, s.Runner.Plan.Self(), server); err != nil {
			s.log().Warn("failover: the standbys of a server stay declared gone until the declaration lapses: it could not be taken back", "server", server, "error", err)
			return
		}
		s.log().Info("failover: the failover was not recorded; the standbys of the server are taken back", "server", server)
	}
}

// recordReleasing runs record, the commit that records (or resumes) a failover of server. When the server is lost the standbys are released first, because
// that commit may wait for them. probe is the same statement in a transaction that is rolled back (a rollback waits for no standby): a failover that would
// be refused changes no list. A record that fails after all takes back what this call declared. The calls are serialized, so that one call cannot take back
// the declaration that another one relies on.
func (s *Service) recordReleasing(ctx context.Context, server string, probe, record func(context.Context) error) error {
	s.releaseMu.Lock()
	defer s.releaseMu.Unlock()
	if !s.lost(ctx, server) {
		return record(ctx)
	}
	if err := probe(ctx); err != nil {
		var pe *pgconn.PgError
		// 55P03, the lock of the exclusions is held: perhaps by a commit that waits for the lost standby, so the answer is found by record.
		if !errors.As(err, &pe) || pe.Code != "55P03" {
			return err
		}
	}
	made := s.release(ctx, server)
	err := record(ctx)
	if err != nil && made {
		s.undoRelease(ctx, server)
	}
	return err
}

// rolledBack runs f in a transaction of the system database that is rolled back, with a short wait for a lock.
func (s *Service) rolledBack(ctx context.Context, f func(tx pgx.Tx) error) error {
	return s.sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
			return err
		}
		return f(tx)
	})
}

// probeSubmit says what recording a new failover task of server would be refused with: the errors of task.Engine.Submit that the database gives.
func (s *Service) probeSubmit(server string, in Input, actor string) func(context.Context) error {
	return func(ctx context.Context) error {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		return s.rolledBack(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.task (kind, state, subject_type, subject_id, input, progress, created_at, updated_at, created_by)
				VALUES ($1, 'pending', $2, $3, $4, '{}', now(), now(), $5)`, KindFailover, SubjectType, server, raw, actor)
			var pe *pgconn.PgError
			if errors.As(err, &pe) && pe.Code == "23505" {
				return task.ErrSubjectBusy
			}
			return resumeExclusion(KindFailover, err)
		})
	}
}

// StopRebalanceFirst is the automatic loop stopping a rebalance before a failover of server: the request to stop is a write of the system database, so with
// a rebalance that runs the standbys of the lost server are released first. The server is dead by the majority here, and the checks of F0 come later.
func (s *Service) StopRebalanceFirst(ctx context.Context, server string, running, stop func(context.Context) (bool, error)) (bool, error) {
	yes, err := running(ctx)
	if err != nil {
		return false, err
	}
	if yes {
		s.ReleaseStandbys(ctx, server)
	}
	return stop(ctx)
}

// slowRecord is how long the record of a failover task may take before it is logged as slow.
const slowRecord = 5 * time.Second

// noteSlowRecord logs a task record that took long (the commit of the system database waited).
func (s *Service) noteSlowRecord(server string, began time.Time) {
	if took := time.Since(began); took > slowRecord {
		s.log().Warn("failover: recording the task was slow (the system database may wait for a synchronous standby)", "server", server,
			"took", took.Round(time.Millisecond).String())
	}
}

func groupText(g *int32) string {
	if g == nil {
		return "-"
	}
	return strconv.Itoa(int(*g))
}

type activeRun struct {
	ID     int64
	State  task.State
	Server string
}

func (s *Service) active(ctx context.Context) (*activeRun, error) {
	var a activeRun
	err := s.sys(ctx, func(c *pgx.Conn) error {
		return c.QueryRow(ctx, `SELECT id, state, subject_id FROM kingres_cp.task WHERE kind IN ($1, $2) AND state IN ('pending', 'running', 'paused')
			ORDER BY id DESC LIMIT 1`, KindFailover, KindRestore).Scan(&a.ID, &a.State, &a.Server)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &a, err
}

// resume goes on with a task that waits for an operator, with the options of this
// request (the acceptance of a loss, the targets). The change of the task from paused
// to pending and the change of the options are one transaction.
func (s *Service) resume(ctx context.Context, eng *task.Engine, a *activeRun, actor string, in Input) (*task.Task, *Plan, error) {
	opts, _ := json.Marshal(in)
	apply := func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.task SET state = 'pending', cancel_requested = false, updated_at = clock_timestamp()
			WHERE id = $1 AND state = 'paused'`, a.ID)
		if err != nil {
			return resumeExclusion(KindFailover, err)
		}
		if tag.RowsAffected() != 1 {
			return task.ErrNotPaused
		}
		_, err = tx.Exec(ctx, `UPDATE kingres_cp.failover_run SET options = $2 WHERE task_id = $1`, a.ID, opts)
		return err
	}
	record := func(ctx context.Context) error {
		return s.sys(ctx, func(c *pgx.Conn) error {
			tx, err := c.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if err := apply(ctx, tx); err != nil {
				return err
			}
			return tx.Commit(ctx)
		})
	}
	var err error
	if in.Mode == ModeHard {
		err = s.recordReleasing(ctx, a.Server, func(ctx context.Context) error {
			return s.rolledBack(ctx, func(tx pgx.Tx) error { return apply(ctx, tx) })
		}, record)
	} else {
		err = record(ctx)
	}
	var x *task.ExcludedError
	switch {
	case errors.Is(err, task.ErrNotPaused):
		return nil, nil, problem.New(problem.FailoverInProgress, "A failover is already running.")
	case errors.As(err, &x):
		return nil, nil, x.Problem()
	case err != nil:
		return nil, nil, err
	}
	s.run(eng, a.ID)
	t, gerr := eng.Get(ctx, a.ID)
	if gerr != nil {
		return nil, nil, gerr
	}
	return &t, nil, nil
}

func (s *Service) run(eng *task.Engine, id int64) {
	bg := context.Background()
	if s.BGFn != nil {
		bg = s.BGFn()
	}
	f := func() {
		if err := eng.RunNow(bg, id, nil); err != nil && bg.Err() == nil {
			s.log().Error("failover task ended with an error", "task", id, "error", err)
		}
	}
	if s.Background != nil {
		s.Background(f)
		return
	}
	go f()
}

// ---------------------------------------------------------------------------------
// The read side: status and reports.

type runSummary struct {
	Kind        string
	TaskID      int64
	Trigger     string
	Mode        string
	Server      string
	RequestedBy string
	Outcome     string
	StartedAt   time.Time
	FinishedAt  *time.Time
	Error       string
	TaskState   string
	Options     []byte
}

func (s *Service) runs(ctx context.Context, c *pgx.Conn, where string, args ...any) ([]runSummary, error) {
	rows, err := c.Query(ctx, `SELECT r.task_id, r.kind, r.trigger, coalesce(r.mode, ''), coalesce(r.server_id, ''), coalesce(r.requested_by, ''), coalesce(r.outcome, ''),
		r.started_at, r.finished_at, coalesce(r.error, ''), coalesce(t.state, ''), r.options
		FROM kingres_cp.failover_run r LEFT JOIN kingres_cp.task t ON t.id = r.task_id WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []runSummary
	for rows.Next() {
		var x runSummary
		if err := rows.Scan(&x.TaskID, &x.Kind, &x.Trigger, &x.Mode, &x.Server, &x.RequestedBy, &x.Outcome, &x.StartedAt, &x.FinishedAt, &x.Error, &x.TaskState, &x.Options); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func summaryOf(c *pgx.Conn, ctx context.Context, x runSummary) (ReportSummary, error) {
	out := ReportSummary{ID: x.TaskID, Kind: orStr(x.Kind, "failover"), Trigger: x.Trigger, Outcome: x.Outcome, StartedAt: x.StartedAt, FinishedAt: x.FinishedAt, RequestedBy: x.RequestedBy}
	if x.Server != "" {
		out.ServerID = &x.Server
	}
	if x.Error != "" {
		out.Error = &x.Error
	}
	switch {
	case x.TaskState == "paused":
		out.Outcome = "paused"
	case x.Outcome == "" && x.TaskState == "failed":
		out.Outcome = "failed"
	case x.Outcome == "":
		out.Outcome = "partial"
	}
	rows, err := c.Query(ctx, `SELECT state, data_loss FROM kingres_cp.failover_group WHERE task_id = $1`, x.TaskID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var dl []byte
		if err := rows.Scan(&state, &dl); err != nil {
			return out, err
		}
		out.Totals.GroupsTotal++
		switch state {
		case "done":
			out.Totals.GroupsDone++
		case "failed":
			out.Totals.GroupsFailed++
		case "skipped":
			out.Totals.GroupsSkipped++
		}
		var d DataLoss
		if json.Unmarshal(dl, &d) == nil && d.Verdict != "" && d.Verdict != VerdictNone {
			out.DataLossPossible = true
		}
		// F3-11: a group that was promoted with no verdict on record is not a group without loss.
		if (state == "done" || state == "promoted") && (len(dl) == 0 || d.Verdict == "") {
			out.DataLossPossible = true
		}
	}
	end := time.Now()
	if x.FinishedAt != nil {
		end = *x.FinishedAt
	}
	out.Totals.DurationSeconds = int64(end.Sub(x.StartedAt).Seconds())
	return out, rows.Err()
}

// Status implements getFailoverStatus.
func (s *Service) Status(ctx context.Context) (Status, error) {
	out := Status{State: "idle", NeedsDecision: []Blocker{}, Groups: []GroupProgress{}}
	err := s.sys(ctx, func(c *pgx.Conn) error {
		var id int64
		var state string
		err := c.QueryRow(ctx, `SELECT id, state FROM kingres_cp.task WHERE kind IN ($1, $2) AND state IN ('pending', 'running', 'paused') ORDER BY id DESC LIMIT 1`, KindFailover, KindRestore).Scan(&id, &state)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			runs, err := s.runs(ctx, c, `r.task_id = $1`, id)
			if err != nil {
				return err
			}
			out.State = "running"
			if state == "paused" {
				out.State = "paused"
			}
			out.TaskID = &id
			k := "failover"
			if len(runs) == 1 {
				x := runs[0]
				k = orStr(x.Kind, "failover")
				out.Trigger, out.StartedAt = &x.Trigger, &x.StartedAt
				if x.Server != "" {
					out.ServerID = &x.Server
				}
			}
			out.Kind = &k
			if t, gerr := s.Engine().Get(ctx, id); gerr == nil {
				out.Cancellable = Cancellable(t)
				if state == "paused" && t.Detail != "" {
					d := t.Detail
					out.PausedReason = &d
				}
			}
			groups, err := s.groupProgress(ctx, c, id)
			if err != nil {
				return err
			}
			out.Groups = groups
			if state == "paused" {
				for _, g := range groups {
					if g.State != "done" && g.Message != nil {
						gg := g.ShardGroupID
						out.NeedsDecision = append(out.NeedsDecision, Blocker{Code: "failoverNeedsDecision", ShardGroupID: &gg, Message: *g.Message})
					}
				}
			}
		}
		last, err := s.runs(ctx, c, `r.finished_at IS NOT NULL AND ($1::bigint = 0 OR r.task_id <> $1) ORDER BY r.task_id DESC LIMIT 1`, orID(out.TaskID))
		if err != nil {
			return err
		}
		if len(last) == 1 {
			sm, err := summaryOf(c, ctx, last[0])
			if err != nil {
				return err
			}
			out.LastReport = &sm
			if out.State == "idle" && sm.Outcome == "failed" {
				out.State = "failed"
			}
		}
		return nil
	})
	return out, err
}

func orID(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func (s *Service) groupProgress(ctx context.Context, c *pgx.Conn, id int64) ([]GroupProgress, error) {
	var mode string
	_ = c.QueryRow(ctx, `SELECT coalesce(mode, '') FROM kingres_cp.failover_run WHERE task_id = $1`, id).Scan(&mode)
	var steps []stepProgress
	if mode == ModeGraceful || mode == ModeRestore {
		var raw []byte
		if c.QueryRow(ctx, `SELECT coalesce(progress->'steps', '[]'::jsonb) FROM kingres_cp.task WHERE id = $1`, id).Scan(&raw) == nil {
			_ = json.Unmarshal(raw, &steps)
		}
	}
	groupsPaused, perr := pausedSince(ctx, c, id)
	if perr != nil {
		return nil, perr
	}
	rows, err := c.Query(ctx, `SELECT group_id, state, coalesce(old_server, ''), new_server, nullif(error, '') FROM kingres_cp.failover_group WHERE task_id = $1 ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GroupProgress
	for rows.Next() {
		var g GroupProgress
		if err := rows.Scan(&g.ShardGroupID, &g.State, &g.FromServerID, &g.ToServerID, &g.Message); err != nil {
			return nil, err
		}
		ph := phaseOf(g.State)
		if steps != nil && g.State != "done" && g.State != "skipped" && g.State != "failed" {
			ph = phaseOfSteps(steps, g.ShardGroupID, ph)
		}
		g.Phase = &ph
		if t, ok := groupsPaused[g.ShardGroupID]; ok {
			tt := t
			g.WritesPausedSince = &tt
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func phaseOf(state string) string {
	switch state {
	case "pending":
		return "checking"
	case "frozen":
		return "waitingForLease"
	case "fenced":
		return "choosing"
	case "pinned":
		return "promoting"
	case "promoted":
		return "followingCatalog"
	}
	return "finishing"
}

// Reports implements listFailoverReports. The cursor is the id of the last report of
// the previous page.
func (s *Service) Reports(ctx context.Context, limit int, cursor string) (ReportPage, error) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	var before int64 = 1<<62 - 1
	if cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || n < 1 {
			return ReportPage{}, problem.New(problem.BadRequest, "The cursor is not valid.")
		}
		before = n
	}
	page := ReportPage{Items: []ReportSummary{}}
	err := s.sys(ctx, func(c *pgx.Conn) error {
		runs, err := s.runs(ctx, c, `(r.finished_at IS NOT NULL OR t.state = 'paused') AND r.task_id < $1 ORDER BY r.task_id DESC LIMIT $2`, before, limit+1)
		if err != nil {
			return err
		}
		for i, x := range runs {
			if i == limit {
				next := strconv.FormatInt(runs[limit-1].TaskID, 10)
				page.NextCursor = &next
				break
			}
			sm, err := summaryOf(c, ctx, x)
			if err != nil {
				return err
			}
			page.Items = append(page.Items, sm)
		}
		return nil
	})
	return page, err
}

// Report implements getFailoverReport.
func (s *Service) Report(ctx context.Context, id int64) (Report, error) {
	var out Report
	err := s.sys(ctx, func(c *pgx.Conn) error {
		runs, err := s.runs(ctx, c, `r.task_id = $1`, id)
		if err != nil {
			return err
		}
		if len(runs) != 1 {
			return problem.New(problem.NotFound, "No failover report "+strconv.FormatInt(id, 10)+".")
		}
		x := runs[0]
		if out.ReportSummary, err = summaryOf(c, ctx, x); err != nil {
			return err
		}
		var in Input
		_ = json.Unmarshal(x.Options, &in)
		out.Mode = x.Mode
		out.Options = Input2{Mode: in.Mode, ShardGroupIDs: in.Groups, AllowDataLoss: in.AllowDataLoss, Comment: in.Comment}
		for g, srv := range in.Targets {
			out.Options.Targets = append(out.Options.Targets, TargetRequest{ShardGroupID: g, ServerID: srv})
		}
		sort.Slice(out.Options.Targets, func(i, j int) bool { return out.Options.Targets[i].ShardGroupID < out.Options.Targets[j].ShardGroupID })
		out.Groups, out.Events = []GroupReport{}, []Event{}
		rows, err := c.Query(ctx, `SELECT `+groupCols+` FROM kingres_cp.failover_group WHERE task_id = $1 ORDER BY seq`, id)
		if err != nil {
			return err
		}
		var grows []GroupRow
		for rows.Next() {
			g, err := scanGroup(rows)
			if err != nil {
				rows.Close()
				return err
			}
			grows = append(grows, g)
		}
		rows.Close()
		for _, g := range grows {
			gr := groupReport(g)
			if st := liveOldPrimary(ctx, c, g); st != "" {
				gr.OldPrimary.State = st
			}
			out.Groups = append(out.Groups, gr)
		}
		ev, err := c.Query(ctx, `SELECT at, group_id, coalesce(step, ''), kind, coalesce(detail::text, '') FROM kingres_cp.failover_event WHERE task_id = $1 ORDER BY seq`, id)
		if err != nil {
			return err
		}
		defer ev.Close()
		for ev.Next() {
			var e Event
			var detail string
			if err := ev.Scan(&e.At, &e.ShardGroupID, &e.Step, &e.Kind, &detail); err != nil {
				return err
			}
			e.Message = detail
			out.Events = append(out.Events, e)
		}
		return ev.Err()
	})
	return out, err
}

func groupReport(g GroupRow) GroupReport {
	r := GroupReport{ShardGroupID: g.Group, FromServerID: g.OldServer, TermBefore: g.TermBefore, TermAfter: g.TermAfter, Timeline: g.Timeline, LeaseWaitMs: g.LeaseWaitMs,
		Candidates: []CandidateOut{}, UnreachedServerIDs: []string{}, Incidents: []IncidentOut{}, DataLoss: DataLoss{Verdict: VerdictUnknown, AsyncDatabases: []string{}, UnreadableServerIDs: []string{}}}
	switch g.State {
	case "done", "failed", "skipped":
		r.Outcome = g.State
	default:
		r.Outcome = "pending"
	}
	if g.NewServer != "" {
		r.ToServerID = &g.NewServer
	}
	if g.Error != "" {
		r.Error = &g.Error
	}
	if g.StartedAt != nil {
		end := time.Now()
		if g.FinishedAt != nil {
			end = *g.FinishedAt
		}
		r.DurationSeconds = int64(end.Sub(*g.StartedAt).Seconds())
	}
	_ = json.Unmarshal(g.Decision, &r.Candidates)
	_ = json.Unmarshal(g.DataLoss, &r.DataLoss)
	_ = json.Unmarshal(g.Incidents, &r.Incidents)
	var un []string
	if json.Unmarshal(g.Unreached, &un) == nil {
		r.UnreachedServerIDs = append(r.UnreachedServerIDs, un...)
	}
	op := OldPrimary{State: "waitingForServer"}
	switch g.OldPrimary {
	case "rebuildNotScheduled":
		op.State = "notScheduled"
		m := "The old primary is not turned into a standby again by this version of kingresd; it stays stopped and fenced."
		op.Message = &m
	case "waitingForServer", "":
	default:
		op.State = g.OldPrimary
	}
	if len(g.OldPrimaryReport) > 0 {
		var rep struct {
			Method          string `json:"method"`
			DivergenceBytes *int64 `json:"divergenceBytes"`
			RewindBytes     *int64 `json:"rewindBytes"`
			Message         string `json:"message"`
		}
		if json.Unmarshal(g.OldPrimaryReport, &rep) == nil {
			if rep.Method != "" {
				op.Method = &rep.Method
			}
			op.DivergenceBytes, op.RewindBytes = rep.DivergenceBytes, rep.RewindBytes
			if rep.Message != "" {
				op.Message = &rep.Message
			}
		}
	}
	r.OldPrimary = op
	return r
}

// liveOldPrimary reads the state of the old primary of a finished group from the record of the standby it became
// (design 3.8, "read live"): standby once it is rebuilt, rebuilding while the reconcile task works, waitingForServer
// while its server does not answer, rebuildScheduled before the first try, removed when its record is gone (the
// replace-after rule, or the removal of the server), failed when the rebuild is overdue. "" keeps the stored state
// (the group is not done: nothing was scheduled yet).
func liveOldPrimary(ctx context.Context, c *pgx.Conn, g GroupRow) string {
	if g.State != "done" || g.OldServer == "" {
		return ""
	}
	var state string
	var diverged bool
	var waiting *time.Time
	var created time.Time
	err := c.QueryRow(ctx, `SELECT state, diverged, waiting_since, created_at FROM kingres_cp.standby WHERE group_id = $1 AND server_id = $2`, g.Group, g.OldServer).
		Scan(&state, &diverged, &waiting, &created)
	if errors.Is(err, pgx.ErrNoRows) {
		if g.OldPrimary == "" || g.OldPrimary == "rebuildNotScheduled" {
			return ""
		}
		return "removed"
	}
	if err != nil {
		return ""
	}
	switch {
	case state == "removing":
		return "removed"
	case state == "ready" && !diverged:
		return "standby"
	case waiting != nil:
		return "waitingForServer"
	}
	var running bool
	if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.task WHERE kind = 'standby.reconcile' AND state = 'running')`).Scan(&running); err == nil && running {
		return "rebuilding"
	}
	return "rebuildScheduled"
}

// StartAutomatic starts the task of the failover of a server with trigger automatic and actor system (design section 4). It does not
// ask the request-time question of the data-loss rule: the task starts and F4 asks (the task pauses and raises
// failoverNeedsDecision). The preflight still refuses what cannot start (no replica, no quorum, lease settings that differ, a rebalance).
func (s *Service) StartAutomatic(ctx context.Context, server string) (*task.Task, error) {
	return s.StartAutomaticAfter(ctx, server, 0, time.Time{})
}

// StartAutomaticAfter is StartAutomatic that records how long the server had been silent (0: not known), for the recovery report of issue 118.
func (s *Service) StartAutomaticAfter(ctx context.Context, server string, silence time.Duration, detectedAt time.Time) (*task.Task, error) {
	eng := s.Engine()
	if eng == nil {
		return nil, problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	}
	in, err := s.Resolve(ctx, "system", server, Request{Mode: ModeHard, Comment: "automatic failover"})
	if err != nil {
		return nil, err
	}
	in.Trigger = "automatic"
	if silence > 0 && !detectedAt.IsZero() {
		d := detectedAt.UTC()
		in.DetectedAt, in.SilenceSeconds = &d, int64(silence.Seconds())
	}
	if a, err := s.active(ctx); err != nil {
		return nil, err
	} else if a != nil {
		return nil, problem.New(problem.FailoverInProgress, "A failover is unfinished (task "+strconv.FormatInt(a.ID, 10)+").")
	}
	if ref := s.Runner.Preflight(ctx, in); ref != nil {
		return nil, refusalProblem(ref)
	}
	var t task.Task
	err = s.recordReleasing(ctx, server, s.probeSubmit(server, in, "system"), func(ctx context.Context) (err error) {
		began := time.Now()
		t, err = eng.Submit(ctx, KindFailover, task.Subject{Type: SubjectType, ID: server}, in, "system")
		s.noteSlowRecord(server, began)
		return err
	})
	var x *task.ExcludedError
	if errors.As(err, &x) {
		return nil, x.Problem()
	}
	if err != nil {
		return nil, err
	}
	s.run(eng, t.ID)
	return &t, nil
}

// Unfinished says whether a task of the failover class is pending, running or paused (the automatic loop waits for it).
func (s *Service) Unfinished(ctx context.Context) (bool, error) {
	a, err := s.active(ctx)
	return a != nil, err
}

// Busy says which groups the unfinished tasks of the failover class have (the repair leaves those alone).
func (s *Service) Busy(ctx context.Context) (BusyGroups, error) {
	var out BusyGroups
	err := s.sys(ctx, func(c *pgx.Conn) error {
		out = BusyGroups{}
		rows, err := c.Query(ctx, `SELECT kind, input FROM kingres_cp.task WHERE kind IN ($1, $2) AND state IN ('pending', 'running', 'paused')`, KindFailover, KindRestore)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var kind string
			var input []byte
			if err := rows.Scan(&kind, &input); err != nil {
				return err
			}
			out.add(kind, input)
		}
		return rows.Err()
	})
	return out, err
}

// LastTaskOf is the last failover task that had the group (0: none, or it cannot be read).
func (s *Service) LastTaskOf(ctx context.Context, group int32) int64 {
	var id int64
	_ = s.sys(ctx, func(c *pgx.Conn) error {
		return c.QueryRow(ctx, `SELECT coalesce(max(task_id), 0) FROM kingres_cp.failover_group WHERE group_id = $1`, group).Scan(&id)
	})
	return id
}

// LastEnded gives, per group, when the last finished failover of the group ended (the cool-down of the automatic failover).
func (s *Service) LastEnded(ctx context.Context) (map[int32]time.Time, error) {
	out := map[int32]time.Time{}
	err := s.sys(ctx, func(c *pgx.Conn) error {
		// A run that ended without finishing a group (failed, cancelled, partial) counts too: the cool-down is what keeps a failing automatic task from
		// being submitted again at once (F4-04). The age is measured by the database, so a step of the leader's clock does not move it (F4-15).
		rows, err := c.Query(ctx, `SELECT g.group_id, extract(epoch FROM clock_timestamp() - max(coalesce(g.finished_at, r.finished_at)))::float8
			FROM kingres_cp.failover_group g JOIN kingres_cp.failover_run r USING (task_id)
			WHERE coalesce(g.finished_at, r.finished_at) IS NOT NULL GROUP BY g.group_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g int32
			var age float64
			if err := rows.Scan(&g, &age); err != nil {
				return err
			}
			out[g] = time.Now().Add(-time.Duration(age * float64(time.Second)))
		}
		return rows.Err()
	})
	return out, err
}

// stepProgress is a step of the task as GET /tasks reports it.
type stepProgress struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// phaseOfSteps is the phase of a group of a switchover or a restore: the step it is at, the first of its steps that is not done (the
// states of the group's row are too few to say "quiescing" or "verifying").
func phaseOfSteps(steps []stepProgress, g int32, fallback string) string {
	prefix := fmt.Sprintf("Group %d: ", g)
	for _, st := range steps {
		if !strings.HasPrefix(st.Name, prefix) {
			continue
		}
		if st.State == "done" || st.State == "skipped" {
			continue
		}
		switch strings.TrimPrefix(st.Name, prefix) {
		case StepFreeze:
			return "checking"
		case StepChoose:
			return "choosing"
		case StepQuiesce:
			return "quiescing"
		case StepDrain:
			return "waitingForTransactions"
		case StepStopClean:
			return "stopping"
		case StepVerify:
			return "verifying"
		case StepLease:
			return "waitingForLease"
		case StepHandOver, StepPromote:
			return "promoting"
		case StepCatalog, StepCheckCat:
			return "followingCatalog"
		case StepRepoint, StepRecords, StepSyncNames:
			return "repointing"
		default:
			return "finishing"
		}
	}
	return fallback
}

// pausedSince says, per group of the run, when its writes stopped (the event quiesced) while they are still stopped: no later event says that
// they were let in again (writesResumed) or that the switchover was rolled back.
func pausedSince(ctx context.Context, c *pgx.Conn, id int64) (map[int32]time.Time, error) {
	rows, err := c.Query(ctx, `SELECT e.group_id, e.at FROM kingres_cp.failover_event e
		WHERE e.task_id = $1 AND e.kind = 'quiesced' AND e.group_id IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM kingres_cp.failover_event x WHERE x.task_id = e.task_id AND x.group_id = e.group_id
		                  AND x.kind IN ('writesResumed', 'rolledBack', 'groupFailed') AND x.seq > e.seq)`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int32]time.Time{}
	for rows.Next() {
		var g int32
		var at time.Time
		if err := rows.Scan(&g, &at); err != nil {
			return nil, err
		}
		out[g] = at
	}
	return out, rows.Err()
}

// syncStateOf is the state of a standby as its primary lists it (C17: no candidate carried a state, so the plans showed every standby as not streaming). A standby that
// streams and is in the synchronous list of the primary is "quorum" (the list is ANY 1 (...)); one that streams and is not in it is "async"; one that does not stream, or
// when the list could not be read (a dead primary, a server that does not answer), has no state ("").
func syncStateOf(listed []int64, listedOK bool, id int64, streaming bool) string {
	if !streaming || !listedOK {
		return ""
	}
	for _, l := range listed {
		if l == id {
			return "quorum"
		}
	}
	return "async"
}

// ClearStaleDecisionAlerts ends the alerts failoverNeedsDecision that nothing waits for any more (issue 86): the caller says that no failover task is
// unfinished and no bootstrap of the map group is in progress on this server. The task that raised one ends it when it goes on after the decision; a
// task that was cancelled, an abandoned bootstrap of the map group and a failover that ended another way left it open. An alert is left alone for a
// minute after it was raised, so that the pause that raised it is recorded first, and the alert that says that a promoted map group has no row for the
// task of the old leader (subject ending in MapRowMissingSubject) stays until that is repaired or 24 hours old. The warnings failoverBlocked of a failover end
// the same way, those of a bootstrap of the map group (subject "group:0") never. It returns the number of alerts ended.
func (s *Service) ClearStaleDecisionAlerts(ctx context.Context) (int64, error) {
	var n int64
	err := s.sys(ctx, func(c *pgx.Conn) error {
		// The check that no task is unfinished is made here, in the same statement, so that a task that paused after the caller looked keeps its alert.
		// The alert of a promoted map group whose task row is missing is ended by the repair (the next successful RecordPlanned) and, when nothing repairs it, after a day.
		tag, err := c.Exec(ctx, `UPDATE kingres_cp.alert SET cleared_at = now() WHERE kind = 'failoverNeedsDecision' AND cleared_at IS NULL
			AND raised_at < now() - interval '1 minute'
			AND (subject NOT LIKE '%'||$1 OR raised_at < now() - interval '24 hours')
			AND NOT EXISTS (SELECT 1 FROM kingres_cp.task WHERE kind IN ($2, $3) AND state IN ('pending', 'running', 'paused'))`,
			MapRowMissingSubject, KindFailover, KindRestore)
		n = tag.RowsAffected()
		if err != nil {
			return err
		}
		// The warnings failoverBlocked of a failover task (subject "server:X|group:N") end the same way: a retest of 0.5.1 found one left open after the failover was given up on
		// another server. The subject "group:0" of a bootstrap of the map group is NOT swept: its journal is a file on the server that runs it, which this server cannot read, and
		// the alert is raised once, so the end of the sweep would hide a bootstrap that is still blocked (the abandon and the finish of that bootstrap end it on its own server).
		// The subjects "group:N" (no standby) and "server:X|auto" belong to the loop of the automatic failover, which ends them itself.
		tag, err = c.Exec(ctx, `UPDATE kingres_cp.alert SET cleared_at = now() WHERE kind = 'failoverBlocked' AND cleared_at IS NULL
			AND raised_at < now() - interval '1 minute'
			AND subject LIKE 'server:%|group:%'
			AND NOT EXISTS (SELECT 1 FROM kingres_cp.task WHERE kind IN ($1, $2) AND state IN ('pending', 'running', 'paused'))`,
			KindFailover, KindRestore)
		n += tag.RowsAffected()
		return err
	})
	return n, err
}

// MapRowMissingSubject ends the subject of the alert of a promoted map group whose task row is missing.
const MapRowMissingSubject = "|taskRow"

// hasNewerTask says whether a failover or restore task of the same server as t, made after t, has not finished (pending, running or paused). It answers false when the
// system database cannot be read: the alert is then ended, as before, and the next pause of the newer task raises it again.
func (s *Service) hasNewerTask(ctx context.Context, t task.Task) bool {
	var found bool
	err := s.sys(ctx, func(c *pgx.Conn) error {
		return c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres_cp.task WHERE kind IN ($1, $2) AND subject_type = $3 AND subject_id = $4 AND id > $5
			AND state IN ('pending', 'running', 'paused'))`, KindFailover, KindRestore, t.SubjectType, t.SubjectID, t.ID).Scan(&found)
	})
	return err == nil && found
}
