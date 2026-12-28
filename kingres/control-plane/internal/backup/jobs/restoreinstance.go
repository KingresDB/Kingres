// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreledger"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The task backup.restore.instance (design 14, built on 13.2 and 13.3): a group that lost every copy is restored from the repository to the end of its archive. It
// runs from a journal beside the system database (the restore of the map group would replace that database, so the state of the task is not kept in it alone), puts a
// marker on every server before anything is stopped (so that no failover of the group, no start of an instance and no second restore can interfere), and is committed
// when the first instance of the group is stopped: from there a failure pauses the task, and the old data directories stay as they were.

// KindRestoreRollback and KindRestoreCleanup are the two tasks that end a restore that is paused or finished (design 13.2: resume, roll back, and clean up).
const (
	KindRestoreRollback = "backup.restore.rollback"
	KindRestoreCleanup  = "backup.restore.cleanup"

	// MarkCommitted is the mark of the point of no return.
	MarkCommitted = "committed"
)

// RestoreHooks is what the restore needs of the cluster beyond its servers: the catalogue, the distributed transactions, the standbys and the backups. A nil value
// leaves the part out and the report says so.
type RestoreHooks interface {
	// Claim tells the catalogue that the restored instance of the group, on server, is the primary (kingres.promote_node on the map group's primary; repeated until it
	// answers "already").
	Claim(ctx context.Context, group int, server string) error
	// Resolve resolves the prepared transactions and the bucket moves that the restored state holds (kingres.recover_prepared_transactions, kingres.resume_bucket_moves) and
	// runs kingres.check_cluster; its findings are the report.
	Resolve(ctx context.Context) (ResolveReport, error)
	// RebuildStandbys makes the standbys of the group again from the restored primary.
	RebuildStandbys(ctx context.Context, group int) error
	// FirstBackup starts the full backup of the groups after the restore (trigger afterRestore) and returns the id of its task. It is refused while the restore task is
	// active, so StartFirstBackups calls it afterwards.
	FirstBackup(ctx context.Context, groups []int, actor string) (int64, error)
}

// ResolveReport is what Resolve found.
type ResolveReport struct {
	PreparedCommitted  int      `json:"preparedCommitted"`
	PreparedRolledBack int      `json:"preparedRolledBack"`
	PreparedLeft       int      `json:"preparedLeft"`
	MovesResolved      int      `json:"movesResolved"`
	Findings           []string `json:"findings,omitempty"`
}

// RestoreInstanceInput is the input of backup.restore.instance. GroupID is at the top because the exclusion rows of the system database read it there (KX016).
type RestoreInstanceInput struct {
	RestoreID    int64            `json:"restoreId"`
	RepositoryID int64            `json:"repositoryId"`
	GroupID      int              `json:"groupId"`
	Plan         restoreplan.Plan `json:"plan"`
	Role         string           `json:"role"`
}

// restoreReport is what the task records when it ends.
type restoreReport struct {
	RestoredAt  time.Time      `json:"restoredAt"`
	Group       int            `json:"group"`
	Backup      string         `json:"backup"`
	Server      string         `json:"server"`
	Timeline    uint32         `json:"newTimeline"`
	Reached     string         `json:"reachedLsn"`
	Lost        string         `json:"lost"`
	Resolve     *ResolveReport `json:"resolved,omitempty"`
	FirstBackup int64          `json:"firstBackupTask,omitempty"`
	// FirstBackupPending says that the restore still owes its first full backup (StartFirstBackups).
	FirstBackupPending bool     `json:"firstBackupPending,omitempty"`
	OldDirs            []oldDir `json:"oldDirectories"`
	Notes              []string `json:"notes,omitempty"`
	LedgerOpen         []string `json:"ledgerOpen,omitempty"`
	// Ledger is what each ledger chain recorded after the point (design 16); absent when the hooks cannot read the chains.
	Ledger       *restoreledger.Report `json:"ledger,omitempty"`
	StepsOmitted []string              `json:"stepsLeftOut,omitempty"`
}

type oldDir struct {
	Server string `json:"serverId"`
	Bytes  int64  `json:"bytes"`
}

func (t *Tasks) restoreInstanceDefinition() task.Definition {
	return task.Definition{Kind: KindRestoreInstance, OnFail: t.restoreInstanceOnFail, Committed: restoreCommitted, CanceledNote: restoreCanceledNote,
		Steps: []task.Step{
			{Name: "Check the plan and put the marker on every server", Interruptible: true, Run: t.riFence},
			{Name: "Make the instance directory if the server lost it", Interruptible: true, Run: t.riAdopt},
			{Name: "Check every server", Interruptible: true, Run: t.riPreflight},
			{Name: "Stop the instances of the group (point of no return)", Irreversible: true, Run: t.riStop},
			{Name: "Restore the chain beside the old data directory", Run: t.riStepOn(restoreinst.StepPrepare)},
			{Name: "Swap the directories (the old one is kept)", Run: t.riStepOn(restoreinst.StepSwap)},
			{Name: "Replay the archive to its end", Run: t.riStart},
			{Name: "Promote the restored instance", Run: t.riPromote},
			{Name: "Claim the group in the catalogue and resolve what was left open", Run: t.riClaim},
			{Name: "Release the archive and start on the managed settings", Run: t.riSettle},
			{Name: "Rebuild the standbys", Run: t.riStandbys},
			{Name: "Wait for the new timeline in the archive", Run: t.riArchive},
			{Name: "End the marker, start the first backup and record the report", Run: t.riFinish},
		}}
}

func restoreCommitted(tk task.Task) (string, bool) {
	if tk.Mark == MarkCommitted || tk.Mark == task.MarkUnreadable {
		return "The restore passed its point of no return: the instances of the group were stopped and the old data directories are kept beside the new ones. Resume it, or roll it back while the restored instance was not promoted.", true
	}
	return "", false
}

func restoreCanceledNote(_ context.Context, tk task.Task) string {
	return "The restore was cancelled after its point of no return. Nothing was undone: the marker stays on every server and the old data directories are kept. Roll the restore back, or start it again."
}

// ---------------------------------------------------------------- the pieces

type riRun struct {
	t   *Tasks
	in  RestoreInstanceInput
	gp  restoreplan.GroupPlan
	j   restorestate.Journal
	env *task.Env
}

func (t *Tasks) riLoad(ctx context.Context, env *task.Env) (*riRun, error) {
	// before anything: the claim by the poll loop writes its own detail over the note
	logLocalResume(env)
	if err := checkHeld(ctx); err != nil {
		return nil, err
	}
	var in RestoreInstanceInput
	if err := decode(env, &in); err != nil {
		return nil, err
	}
	if t.Restore == nil {
		return nil, fail("unsupported_operation", "this server cannot restore an instance")
	}
	if len(in.Plan.Groups) != 1 || len(in.Plan.Groups[0].Backups) == 0 {
		return nil, fail("bad_input", "the plan of an instance restore names one group and its backups")
	}
	r := &riRun{t: t, in: in, gp: in.Plan.Groups[0], env: env}
	j, ok, err := restorestate.ReadJournal(t.DataDir)
	if err != nil {
		return nil, err
	}
	if ok && j.RestoreID == in.RestoreID {
		r.j = j
	} else {
		r.j = restorestate.Journal{RestoreID: in.RestoreID, Kind: "instance", Executor: t.Self, Input: env.Task.Input}
	}
	return r, nil
}

// save writes the journal here and mirrors it to every server; a server that cannot be reached is only logged (the marker step already required each of them).
func (r *riRun) save(ctx context.Context, step, detail string) error {
	if step != "" {
		r.j.Mark(step, detail, r.t.now())
	}
	if err := restorestate.WriteJournal(r.t.DataDir, &r.j, r.t.now()); err != nil {
		return fmt.Errorf("writing the journal: %w", err)
	}
	servers, err := r.t.Peers.Servers(ctx)
	if err != nil {
		return nil
	}
	cp := r.j
	for _, s := range servers {
		if s == r.t.Self {
			continue
		}
		_, _ = r.t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FencePut, RestoreID: r.in.RestoreID, Marker: &restorestate.Marker{RestoreID: r.in.RestoreID, Scope: restorestate.ScopeGroup, GroupID: r.in.GroupID}, Journal: &cp})
	}
	return nil
}

// markPromoted puts the promotion mark of the groups in the journal of every server. When a server does not take it nothing is promoted, so the mark is taken off again here (and
// mirrored again, best effort): a journal that says promoted for a promotion that was never made would refuse a rollback for good.
func (r *riRun) markPromoted(ctx context.Context, groups ...int) error {
	before := append([]int(nil), r.j.Promoted...)
	for _, g := range groups {
		r.j.MarkPromoted(g)
	}
	if err := r.saveStrict(ctx); err != nil {
		r.j.Promoted = before
		_ = r.save(ctx, "", "")
		return err
	}
	return nil
}

// saveStrict writes the journal here and on every other server, and fails when one of them does not take it (the promotion mark: a rollback that asks a server that does not
// know of the promotion would put an old directory back over a promoted instance).
func (r *riRun) saveStrict(ctx context.Context) error {
	if err := restorestate.WriteJournal(r.t.DataDir, &r.j, r.t.now()); err != nil {
		return fmt.Errorf("writing the journal: %w", err)
	}
	servers, err := r.t.Peers.Servers(ctx)
	if err != nil {
		return fmt.Errorf("reading the servers to mirror the promotion mark to: %w", err)
	}
	cp := r.j
	for _, s := range servers {
		if s == r.t.Self {
			continue
		}
		if _, err := r.t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FencePut, RestoreID: r.in.RestoreID, Marker: r.marker(), Journal: &cp}); err != nil {
			return fmt.Errorf("the promotion mark was not taken by %s: %w", s, err)
		}
	}
	return nil
}

func (r *riRun) marker() *restorestate.Marker {
	return &restorestate.Marker{RestoreID: r.in.RestoreID, Scope: restorestate.ScopeGroup, GroupID: r.in.GroupID}
}

// stepReq makes the request of a step for the group.
func (r *riRun) stepReq(step string, spec RepoSpec) RestoreStepRequest {
	tgt, _ := r.target()
	return RestoreStepRequest{Step: step, RestoreID: r.in.RestoreID, Group: r.in.GroupID, Repo: spec, SystemIdentifier: r.gp.SystemIdentifier, Label: r.gp.Backups[len(r.gp.Backups)-1], Target: tgt, Network: r.j.Network}
}

// target is the end of an instance restore: the end of the archive on its timeline, or the point the plan names.
func (r *riRun) target() (RestoreTarget, error) {
	g := r.gp.Target
	tl := g.Timeline
	if tl == 0 && r.gp.LastArchivedSegment != "" && len(r.gp.LastArchivedSegment) >= 8 {
		if n, err := strconv.ParseUint(r.gp.LastArchivedSegment[:8], 16, 32); err == nil {
			tl = uint32(n)
		}
	}
	switch g.Kind {
	case "latest", "name", "time":
		return RestoreTarget{Kind: g.Kind, Value: g.Value, Timeline: tl}, nil
	}
	return RestoreTarget{}, fmt.Errorf("the plan has a target %q that an instance restore cannot end at", g.Kind)
}

// server is the server that hosts the primary of the group.
func (r *riRun) server(ctx context.Context) (string, error) {
	prim, err := r.t.Peers.Primaries(ctx)
	if err != nil {
		return "", err
	}
	s, ok := prim[r.in.GroupID]
	if !ok {
		return "", fail("topology_changed", "the group %d has no primary in the catalogue: the restore was planned for another topology", r.in.GroupID)
	}
	return s, nil
}

func (r *riRun) spec(ctx context.Context) (RepoSpec, error) {
	_, spec, err := r.t.loadRepository(ctx, r.in.RepositoryID)
	return spec, err
}

// ---------------------------------------------------------------- the steps

func (t *Tasks) riFence(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	if r.in.GroupID == 0 {
		return fail("target_not_allowed", "the restore of the map group replaces the system database that holds this task: it is a part of the restore of a cluster")
	}
	if _, err := r.target(); err != nil {
		return fail("target_not_allowed", "%s", err.Error())
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return err
	}
	if err := restorestate.WriteJournal(t.DataDir, &r.j, t.now()); err != nil {
		return err
	}
	cp := r.j
	for _, s := range servers {
		if _, err := t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FencePut, RestoreID: r.in.RestoreID, Marker: r.marker(), Journal: &cp}); err != nil {
			// a server that cannot be fenced is a server where a failover of the group could still be decided
			t.unfence(ctx, r.in.RestoreID, servers)
			return fail("server_requirement_missing", "server %s did not take the marker of the restore, so nothing was changed: %s", s, err.Error())
		}
	}
	return r.save(ctx, "fence", "")
}

func (t *Tasks) unfence(ctx context.Context, restoreID int64, servers []string) {
	for _, s := range servers {
		_, _ = t.Restore.Fence(context.WithoutCancel(ctx), s, RestoreFenceRequest{Op: FenceDelete, RestoreID: restoreID})
	}
}

// riAdopt makes the instance directory of the group on its server when the server was reinstalled and the directory is gone (design 14): the node id and the port are
// those of the catalogue, the rest of the managed settings are the server's own defaults (the server completes them). A group whose instance is there is left as it is. It
// comes before the check of the server, so that the check finds the instance, and before the point of no return, so that a failure here changes nothing but a directory
// that holds no data.
func (t *Tasks) riAdopt(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	server, err := r.server(ctx)
	if err != nil {
		return err
	}
	nt, ok := t.Peers.(NodeTopology)
	if !ok {
		return r.save(ctx, "adopt", "left out: this server cannot read the nodes of the catalogue")
	}
	node, err := nt.PrimaryNode(ctx, r.in.GroupID)
	if err != nil {
		return fmt.Errorf("reading the node of group %d in the catalogue: %w", r.in.GroupID, err)
	}
	req := r.stepReq(restoreinst.StepAdopt, spec)
	req.Adopt = &restoreinst.AdoptRequest{InstanceID: node.ID, Settings: instance.ManagedSettings{Port: node.Port}}
	rep, err := t.Restore.RestoreStep(ctx, server, req)
	if err != nil {
		return fail("server_requirement_missing", "server %s has no instance of group %d and could not make its directory: %s", server, r.in.GroupID, err.Error())
	}
	detail := "the instance is on " + server
	if rep.Made {
		detail = fmt.Sprintf("instance directory %d made on %s (port %d)", node.ID, server, node.Port)
		_ = env.SetDetail(ctx, detail)
	}
	return r.save(ctx, "adopt", detail)
}

// isFirstWAL says whether a preflight refused because of the first WAL segment (the answer of a peer is text).
func isFirstWAL(err error) bool {
	return errors.Is(err, native.ErrFirstWAL) || strings.Contains(err.Error(), native.ErrFirstWAL.Error())
}

func (t *Tasks) riPreflight(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	server, err := r.server(ctx)
	if err != nil {
		return err
	}
	if r.j.Network == nil {
		if r.j.Network, err = t.networkInForce(ctx); err != nil {
			return err
		}
	}
	req := r.stepReq(restoreinst.StepPreflight, spec)
	for _, sp := range r.in.Plan.Servers {
		if sp.DiskNeededBytes > req.NeedBytes {
			req.NeedBytes = sp.DiskNeededBytes
		}
	}
	rep, err := t.Restore.RestoreStep(ctx, server, req)
	if err != nil {
		if isFirstWAL(err) {
			return fail(engine.CodeWALMissing, "server %s cannot restore, and nothing was stopped: %s", server, err.Error())
		}
		return fail("scratch_no_room", "server %s cannot take the restore: %s", server, err.Error())
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("server %s has %d bytes free", server, rep.FreeBytes))
	return r.save(ctx, "preflight", server)
}

func (t *Tasks) riStop(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	// a preflight of an earlier build did not read the rules; a restore of one instance keeps the system database, so they can be read at any step before the swap
	if r.j.Network == nil {
		if r.j.Network, err = t.networkInForce(ctx); err != nil {
			return err
		}
	}
	// the point of no return: from the mark on, a failure pauses the task and never fails it
	if err := env.SetMark(ctx, MarkCommitted); err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return err
	}
	var stopped []string
	for _, s := range servers {
		rep, err := t.Restore.RestoreStep(ctx, s, r.stepReq(restoreinst.StepStop, spec))
		if err != nil && !strings.Contains(err.Error(), "no_instance_here") {
			return fmt.Errorf("stopping the instances of group %d on %s: %w", r.in.GroupID, s, err)
		}
		if len(rep.Instances) > 0 {
			stopped = append(stopped, s)
		}
	}
	return r.save(ctx, "stop", strings.Join(stopped, ","))
}

// riStepOn runs a step that acts on the restored primary, on the server of the group.
func (t *Tasks) riStepOn(step string) func(ctx context.Context, env *task.Env) error {
	return func(ctx context.Context, env *task.Env) error {
		r, err := t.riLoad(ctx, env)
		if err != nil {
			return err
		}
		spec, err := r.spec(ctx)
		if err != nil {
			return err
		}
		server, err := r.server(ctx)
		if err != nil {
			return err
		}
		if _, err := t.Restore.RestoreStep(ctx, server, r.stepReq(step, spec)); err != nil {
			return fmt.Errorf("%s on %s: %w", step, server, err)
		}
		return r.save(ctx, step, server)
	}
}

func (t *Tasks) riStart(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	server, err := r.server(ctx)
	if err != nil {
		return err
	}
	rep, err := t.Restore.RestoreStep(ctx, server, r.stepReq(restoreinst.StepStart, spec))
	if err != nil {
		return fmt.Errorf("replaying the archive on %s: %w", server, err)
	}
	_ = env.SetDetail(ctx, "replayed to "+rep.Reached)
	return r.save(ctx, "start", rep.Reached)
}

func (t *Tasks) riPromote(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	server, err := r.server(ctx)
	if err != nil {
		return err
	}
	return r.promote(ctx, server, spec)
}

// promote starts the restored instance and promotes it. The start comes first: the instance may be down since its replay (a kingresd that was started again can have taken
// it down with it, as in a container), and nothing else starts an instance that a restore holds. One that cannot start stops the run before the promotion mark, so that the
// rollback stays open; after a mark it may be past its replay (promoted, and the run ended before it noted that) and is left to the promotion to judge.
func (r *riRun) promote(ctx context.Context, server string, spec RepoSpec) error {
	t := r.t
	if _, err := t.restoreStepWait(ctx, server, r.stepReq(restoreinst.StepStart, spec)); err != nil {
		if !r.j.IsPromoted(r.in.GroupID) {
			return fmt.Errorf("starting the restored instance on %s: %w", server, err)
		}
		slog.Warn("a restored instance did not answer as a paused one when it was started again", "group", r.in.GroupID, "error", err)
	}
	// the journal says the group is promoted before the call returns: a rollback is refused from the moment the call is made, not from the moment it is answered, and on every
	// server: a mark that a server did not take stops the promotion before it is made
	if err := r.markPromoted(ctx, r.in.GroupID); err != nil {
		return err
	}
	rep, err := t.Restore.RestoreStep(ctx, server, r.stepReq(restoreinst.StepPromote, spec))
	if err != nil {
		return fmt.Errorf("promoting on %s: %w", server, err)
	}
	return r.save(ctx, "promote", strconv.FormatUint(uint64(rep.Timeline), 10))
}

func (t *Tasks) riClaim(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	server, err := r.server(ctx)
	if err != nil {
		return err
	}
	if t.Hooks == nil {
		return r.save(ctx, "claim", "left out: this server has no link to the catalogue of the cluster")
	}
	if err := t.Hooks.Claim(ctx, r.in.GroupID, server); err != nil {
		return fmt.Errorf("claiming group %d in the catalogue: %w", r.in.GroupID, err)
	}
	rep, err := t.Hooks.Resolve(ctx)
	if err != nil {
		return fmt.Errorf("resolving the transactions that were left open: %w", err)
	}
	b, _ := json.Marshal(rep)
	return r.save(ctx, "claim", string(b))
}

func (t *Tasks) riSettle(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	server, err := r.server(ctx)
	if err != nil {
		return err
	}
	if _, err := t.Restore.RestoreStep(ctx, server, r.stepReq(restoreinst.StepSettle, spec)); err != nil {
		return fmt.Errorf("releasing the archive on %s: %w", server, err)
	}
	return r.save(ctx, "settle", server)
}

func (t *Tasks) riStandbys(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return err
	}
	// the old standbys are not valid for the new timeline: their mark comes off so that the rebuild may start them again
	req := r.stepReq(restoreinst.StepRelease, spec)
	req.StandbysOnly = true
	for _, s := range servers {
		if _, err := t.Restore.RestoreStep(ctx, s, req); err != nil && !strings.Contains(err.Error(), "no_instance_here") {
			return fmt.Errorf("releasing the standbys of group %d on %s: %w", r.in.GroupID, s, err)
		}
	}
	if t.Hooks == nil {
		return r.save(ctx, "standbys", "left out: this server has no link to the standby service")
	}
	if err := t.Hooks.RebuildStandbys(ctx, r.in.GroupID); err != nil {
		return fmt.Errorf("rebuilding the standbys of group %d: %w", r.in.GroupID, err)
	}
	return r.save(ctx, "standbys", "")
}

// riArchive waits until the repository holds a segment or a history file of a timeline above the one the restore started on: proof that the archive of the new
// timeline works, the check that a restored instance whose archive_command was overridden never passes silently (design 13.2 step 16a).
func (t *Tasks) riArchive(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	_, spec, err := t.loadRepository(ctx, r.in.RepositoryID)
	if err != nil {
		return err
	}
	prev := uint32(0)
	if tg, err := r.target(); err == nil {
		prev = tg.Timeline
	}
	var tli uint32
	if n, perr := strconv.ParseUint(strings.TrimSpace(r.j.StepDetail("promote")), 10, 32); perr == nil {
		tli = uint32(n)
	}
	if tli == 0 || tli <= prev {
		return fail("restore_failed", "the promotion did not make a new timeline (%d after %d)", tli, prev)
	}
	lin := t.lineageOf(spec, r.in.GroupID, r.gp.SystemIdentifier)
	deadline := t.now().Add(t.archiveWait())
	for {
		st, err := t.Engine.ArchiveStatus(ctx, lin)
		if err == nil {
			for _, tl := range st.Timelines {
				if tl.Timeline >= tli {
					return r.save(ctx, "archive", fmt.Sprintf("timeline %d is in the archive", tl.Timeline))
				}
			}
		}
		if t.now().After(deadline) {
			return fail("archive_not_ready", "the archive of the new timeline %d is not in the repository: its archive_command does not push (an overridden value?) or is held", tli)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(t.pollEvery()):
		}
	}
}

func (t *Tasks) archiveWait() time.Duration {
	if t.ArchiveWait > 0 {
		return t.ArchiveWait
	}
	return 10 * time.Minute
}

func (t *Tasks) riFinish(ctx context.Context, env *task.Env) error {
	r, err := t.riLoad(ctx, env)
	if err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return err
	}
	server, _ := r.server(ctx)
	rep := restoreReport{RestoredAt: t.now().UTC(), Group: r.in.GroupID, Backup: r.gp.Backups[len(r.gp.Backups)-1], Server: server,
		Lost: "everything the group wrote after the last archived segment", Reached: r.j.StepDetail("start")}
	if n, perr := strconv.ParseUint(strings.TrimSpace(r.j.StepDetail("promote")), 10, 32); perr == nil {
		rep.Timeline = uint32(n)
	}
	var rr ResolveReport
	if json.Unmarshal([]byte(r.j.StepDetail("claim")), &rr) == nil && r.j.StepDetail("claim") != "" {
		rep.Resolve = &rr
	}
	for _, name := range []string{"claim", "standbys"} {
		if strings.HasPrefix(r.j.StepDetail(name), "left out") {
			rep.StepsOmitted = append(rep.StepsOmitted, name+": "+r.j.StepDetail(name))
		}
	}
	rep.Notes = []string{"A distributed transaction that touched this group and another may now be partly there: kingres.check_cluster and the resolution of prepared transactions found what can be found.",
		"The old data directories are kept beside the new ones until backup.restore.cleanup removes them."}
	// the old directories and their sizes: the cleanup step on each server that has one would remove them; here the sizes are only read
	for _, s := range servers {
		req := r.stepReq(restoreinst.StepRelease, spec)
		if _, err := t.Restore.RestoreStep(ctx, s, req); err != nil && !strings.Contains(err.Error(), "no_instance_here") {
			return fmt.Errorf("taking the restoring mark off the instances of group %d on %s: %w", r.in.GroupID, s, err)
		}
	}
	if t.Hooks != nil {
		rep.FirstBackupPending = true // it is refused while this task is active: StartFirstBackups starts it afterwards
		rep.Notes = append(rep.Notes, fmt.Sprintf(firstBackupNotYet, "this group"))
	}
	rep.Ledger, rep.LedgerOpen = ledgerOf(ctx, t.Hooks)
	rep.OldDirs = []oldDir{{Server: server}}
	if sz, ok := t.oldSize(ctx, server, r, spec); ok {
		rep.OldDirs[0].Bytes = sz
	}
	if err := t.Sys(ctx, func(c *pgx.Conn) error { return catalog.FinishRestore(ctx, c, r.in.RestoreID, "completed", rep) }); err != nil {
		return fmt.Errorf("recording the restore: %w", err)
	}
	// the fence ends last: nothing that the restore holds back is decided before the report is recorded; the journal stays until the cleanup
	for _, s := range servers {
		if _, err := t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FenceDelete, RestoreID: r.in.RestoreID, KeepJournal: true}); err != nil {
			return fmt.Errorf("ending the marker on %s: %w", s, err)
		}
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("group %d restored from %s to timeline %d", r.in.GroupID, rep.Backup, rep.Timeline))
	return nil
}

// oldSize reads the size of the old data directory that the restore keeps.
func (t *Tasks) oldSize(ctx context.Context, server string, r *riRun, spec RepoSpec) (int64, bool) {
	rep, err := t.Restore.RestoreStep(ctx, server, r.stepReq(restoreinst.StepSize, spec))
	return rep.OldBytes, err == nil
}

func (t *Tasks) lineageOf(spec RepoSpec, group int, sysid string) engine.Lineage {
	return engine.Lineage{Repository: t.local(spec), GroupID: group, SystemIdentifier: sysid}
}

// restoreInstanceOnFail ends the restore row of a task that failed or was cancelled before its point of no return (after it the task is paused and this does not run) and
// takes the marker off every server.
func (t *Tasks) restoreInstanceOnFail(ctx context.Context, tk task.Task) {
	var in RestoreInstanceInput
	if json.Unmarshal(tk.Input, &in) != nil || in.RestoreID == 0 {
		return
	}
	if tk.Mark == MarkCommitted || tk.Mark == task.MarkUnreadable {
		// past the point of no return nothing is undone here: the marker and the old directories stay until the administrator rolls back or finishes
		return
	}
	if servers, err := t.Peers.Servers(ctx); err == nil && t.Restore != nil {
		for _, s := range servers {
			_, _ = t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FenceDelete, RestoreID: in.RestoreID})
		}
	}
	state := "failed"
	if tk.CancelRequested {
		state = "canceled"
	}
	reason := "the task ended"
	if tk.Error != nil {
		reason = tk.Error.Message
	}
	_ = t.Sys(ctx, func(c *pgx.Conn) error {
		r, err := catalog.GetRestore(ctx, c, in.RestoreID)
		if err != nil || r.State == "completed" {
			return nil
		}
		return catalog.FinishRestore(ctx, c, in.RestoreID, state, map[string]any{"error": reason})
	})
}

// ---------------------------------------------------------------- backup.restore.rollback and backup.restore.cleanup

// RestoreEndInput is the input of the two tasks that end a restore: the rollback of one that is paused (valid until a restored instance was promoted) and the cleanup of
// the old data directories of one that finished. For the restore of an instance it names one group; for the restore of a cluster (Cluster) it is the plan of every group.
type RestoreEndInput struct {
	RestoreID    int64            `json:"restoreId"`
	RepositoryID int64            `json:"repositoryId"`
	GroupID      int              `json:"groupId"`
	Plan         restoreplan.Plan `json:"plan"`
	// Cluster says that the restore is the restore of a cluster: every group of the plan is put back or cleaned up.
	Cluster bool `json:"cluster,omitempty"`
	// RestoreTaskID is the paused task that a rollback ends.
	RestoreTaskID int64  `json:"restoreTaskId,omitempty"`
	Role          string `json:"role"`
}

// groups are the groups the end of the restore is about, in the order of their numbers (the map group is the first).
func (in RestoreEndInput) groups() []restoreplan.GroupPlan {
	out := append([]restoreplan.GroupPlan(nil), in.Plan.Groups...)
	sort.Slice(out, func(i, k int) bool { return out[i].GroupID < out[k].GroupID })
	return out
}

func (t *Tasks) restoreEndDefinitions() []task.Definition {
	return []task.Definition{
		{Kind: KindRestoreRollback, Steps: []task.Step{
			{Name: "Check that no restored instance was promoted", Run: t.rbCheck},
			{Name: "Put the old data directories back and start the old instances", Run: t.rbPutBack},
			{Name: "End the marker and the paused restore", Run: t.rbEnd},
		}},
		{Kind: KindRestoreCleanup, Steps: []task.Step{
			{Name: "Remove the old data directories", Run: t.cleanupStep},
		}},
	}
}

func (t *Tasks) endLoad(ctx context.Context, env *task.Env) (RestoreEndInput, RepoSpec, error) {
	var in RestoreEndInput
	if err := checkHeld(ctx); err != nil {
		return in, RepoSpec{}, err
	}
	if err := decode(env, &in); err != nil {
		return in, RepoSpec{}, err
	}
	if t.Restore == nil || len(in.Plan.Groups) == 0 || (!in.Cluster && len(in.Plan.Groups) != 1) {
		return in, RepoSpec{}, fail("bad_input", "this server cannot end a restore, or the plan names no group")
	}
	for _, g := range in.Plan.Groups {
		if len(g.Backups) == 0 {
			return in, RepoSpec{}, fail("bad_input", "the plan of group %d names no backup", g.GroupID)
		}
	}
	_, spec, err := t.loadRepository(ctx, in.RepositoryID)
	return in, spec, err
}

func endStepReq(in RestoreEndInput, g restoreplan.GroupPlan, step string, spec RepoSpec) RestoreStepRequest {
	return RestoreStepRequest{Step: step, RestoreID: in.RestoreID, Group: g.GroupID, Repo: spec, SystemIdentifier: g.SystemIdentifier, Label: g.Backups[len(g.Backups)-1]}
}

func (t *Tasks) rbCheck(ctx context.Context, env *task.Env) error {
	in, spec, err := t.endLoad(ctx, env)
	if err != nil {
		return err
	}
	j, ok, err := restorestate.ReadJournal(t.DataDir)
	if err != nil {
		return err
	}
	if !ok || j.RestoreID != in.RestoreID {
		return fail("not_found", "this server holds no journal of restore %d", in.RestoreID)
	}
	for _, g := range in.groups() {
		if j.IsPromoted(g.GroupID) {
			return fail("restore_promoted", "the restored instance of group %d was promoted: the old data is an alternate history and a way back is a new restore", g.GroupID)
		}
	}
	return t.checkPromotedOnHosts(ctx, in, spec)
}

// checkPromotedOnHosts is the dry run before the first directory is moved: the journal here may be behind (a mirror write that failed, a promotion that the executor made after
// this copy), so every group is asked at the host that holds its restored instance, and one promoted group anywhere stops the rollback before it has changed anything.
func (t *Tasks) checkPromotedOnHosts(ctx context.Context, in RestoreEndInput, spec RepoSpec) error {
	prim, err := t.Peers.Primaries(ctx)
	if err != nil {
		return err
	}
	for _, g := range in.groups() {
		server, ok := prim[g.GroupID]
		if !ok {
			return fail("topology_changed", "the group %d has no primary in the catalogue", g.GroupID)
		}
		rep, err := t.Restore.RestoreStep(ctx, server, endStepReq(in, g, restoreinst.StepPromotedCheck, spec))
		if err != nil {
			return fmt.Errorf("asking %s whether the restored instance of group %d was promoted: %w", server, g.GroupID, err)
		}
		if rep.Promoted {
			return fail("restore_promoted", "the restored instance of group %d was promoted (%s says so): the old data is an alternate history and a way back is a new restore", g.GroupID, server)
		}
	}
	return nil
}

func (t *Tasks) rbPutBack(ctx context.Context, env *task.Env) error {
	in, spec, err := t.endLoad(ctx, env)
	if err != nil {
		return err
	}
	prim, err := t.Peers.Primaries(ctx)
	if err != nil {
		return err
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return err
	}
	// every restored instance is stopped and its old directory comes back, then the old instances of every group are started
	for _, g := range in.groups() {
		server, ok := prim[g.GroupID]
		if !ok {
			return fail("topology_changed", "the group %d has no primary in the catalogue", g.GroupID)
		}
		if _, err := t.Restore.RestoreStep(ctx, server, endStepReq(in, g, restoreinst.StepRollback, spec)); err != nil {
			return fmt.Errorf("putting the old directory of group %d back on %s: %w", g.GroupID, server, err)
		}
	}
	for _, g := range in.groups() {
		req := endStepReq(in, g, restoreinst.StepRelease, spec)
		req.Start = true
		for _, s := range servers {
			if _, err := t.Restore.RestoreStep(ctx, s, req); err != nil && !strings.Contains(err.Error(), "no_instance_here") {
				return fmt.Errorf("starting the old instances of group %d on %s: %w", g.GroupID, s, err)
			}
		}
	}
	if h, ok := t.Hooks.(ClusterHooks); ok && in.Cluster {
		// the clients that the restore held out are let in again
		if err := h.Release(ctx); err != nil {
			return fmt.Errorf("letting the clients in: %w", err)
		}
	}
	return nil
}

func (t *Tasks) rbEnd(ctx context.Context, env *task.Env) error {
	in, _, err := t.endLoad(ctx, env)
	if err != nil {
		return err
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return err
	}
	for _, s := range servers {
		if _, err := t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FenceDelete, RestoreID: in.RestoreID}); err != nil {
			return fmt.Errorf("ending the marker on %s: %w", s, err)
		}
	}
	if err := t.Sys(ctx, func(c *pgx.Conn) error {
		return catalog.FinishRestore(ctx, c, in.RestoreID, "rolledBack", map[string]any{"rolledBackAt": t.now().UTC(), "group": in.GroupID, "by": in.Role, "cluster": in.Cluster})
	}); err != nil {
		return err
	}
	if in.RestoreTaskID != 0 && t.CancelTask != nil {
		// the paused restore ends as cancelled; nothing is undone by that (the rollback just did what there was to do)
		_ = t.CancelTask(ctx, in.RestoreTaskID)
	}
	return nil
}

func (t *Tasks) cleanupStep(ctx context.Context, env *task.Env) error {
	in, spec, err := t.endLoad(ctx, env)
	if err != nil {
		return err
	}
	prim, err := t.Peers.Primaries(ctx)
	if err != nil {
		return err
	}
	var total int64
	var where []string
	for _, g := range in.groups() {
		server, ok := prim[g.GroupID]
		if !ok {
			return fail("topology_changed", "the group %d has no primary in the catalogue", g.GroupID)
		}
		rep, err := t.Restore.RestoreStep(ctx, server, endStepReq(in, g, restoreinst.StepCleanup, spec))
		if err != nil {
			return fmt.Errorf("removing the old directories of group %d on %s: %w", g.GroupID, server, err)
		}
		total += rep.OldBytes
		where = append(where, server)
	}
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return err
	}
	for _, s := range servers {
		_, _ = t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FenceDelete, RestoreID: in.RestoreID})
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("removed %d bytes on %s", total, strings.Join(where, ", ")))
	return t.Sys(ctx, func(c *pgx.Conn) error {
		r, err := catalog.GetRestore(ctx, c, in.RestoreID)
		if err != nil {
			return err
		}
		var doc map[string]any
		_ = json.Unmarshal(r.Result, &doc)
		if doc == nil {
			doc = map[string]any{}
		}
		doc["oldDirectories"] = []oldDir{}
		doc["cleanedAt"] = t.now().UTC()
		return catalog.FinishRestore(ctx, c, in.RestoreID, r.State, doc)
	})
}
