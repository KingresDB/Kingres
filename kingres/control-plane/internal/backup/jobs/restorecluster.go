// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/clusterhooks"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreledger"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/seqmargin"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The task backup.restore.cluster (design 13.2, built over the instance library): every group goes back to the coordinated restore point, together. It is the restore of an
// instance for each group, in one downtime, with what only a whole cluster needs around it: the hold of the clients, the sequences that are read before and after the clients
// are out and raised after the restore, the promotion of the map group last, the reconciliation of the system database, and a restore point and a full backup at the end. It
// runs from the same journal and marker as the instance restore (scope cluster).

// ClusterHooks is what a cluster restore needs of the cluster beyond the hooks of an instance restore. A Hooks that does not implement it cannot restore a cluster.
type ClusterHooks interface {
	RestoreHooks
	// Hold puts the hold rules on every instance (new clients cannot connect; the service and the replication can) and ends every client session.
	Hold(ctx context.Context) error
	// Release switches the hold rules off (Unquiesce).
	Release(ctx context.Context) error
	// Sequences reads the last_value of every sequence of every user database on every primary.
	Sequences(ctx context.Context) (seqmargin.Reading, error)
	// RaiseSequences sets the sequences forward.
	RaiseSequences(ctx context.Context, raises []seqmargin.Raise) error
	// Reconcile ends every task of the restored system database that is pending, running or paused as failed with the code superseded_by_restore (but not the task of the
	// restore itself), moves the schedules to the future, records this restore (with the id announced at the start) in the restored system database, and writes the row of the
	// restore's own task there (the database is the one of the restore point, which was written before the task existed). It is repeatable.
	Reconcile(ctx context.Context, restoreID int64, own *clusterhooks.OwnTask) error
	// StoreNetwork stores the network access rules in force when the restore began in the restored system database, before any kingresd restarts and writes the
	// stored rules to its instances (nil: nothing). It is repeatable.
	StoreNetwork(ctx context.Context, n *restorestate.NetworkSnapshot) error
	// FirstPoint takes a restore point inline and returns its name.
	FirstPoint(ctx context.Context) (string, error)
}

// ManagerRestarter is implemented by hooks that can ask every kingresd of the cluster to exit and be started again by the unit (design 13.2 step 10): the instances keep running,
// and the leader that comes back takes the term of the ledger forward and reads the restored system database. The step is in two halves so that the executor, which exits last,
// has written to its journal that the others were asked: RestartOthers asks every other server; RestartSelf exits this kingresd and does not return when it works.
type ManagerRestarter interface {
	RestartOthers(ctx context.Context) error
	RestartSelf(ctx context.Context) error
}

// The journal entries of the restart of the managers (a step that is run again after the executor came back does not ask again).
const (
	stepOthersRestarted = "managers-others-restarted"
	stepSelfRestarted   = "managers-self-restarted"
)

// RestoreClusterInput is the input of backup.restore.cluster.
type RestoreClusterInput struct {
	RestoreID    int64            `json:"restoreId"`
	RepositoryID int64            `json:"repositoryId"`
	Plan         restoreplan.Plan `json:"plan"`
	Role         string           `json:"role"`
}

type rcRun struct {
	t      *Tasks
	in     RestoreClusterInput
	groups []restoreplan.GroupPlan
	j      restorestate.Journal
	hooks  ClusterHooks
	env    *task.Env
	// resumed says that the run goes on from the journal after kingresd was started again (ContinueWindow).
	resumed bool
}

const mapGroup = 0

// The names of the steps that the row of the restore's own task needs to know (the steps before the one that writes it are done, it is running).
const (
	rcStepWindow = "Stop every instance, restore and replay every group and promote them, the map group last (point of no return)"
	rcStepClaim  = "Claim the map group and reconcile the system database"
)

func (t *Tasks) restoreClusterDefinition() task.Definition {
	return task.Definition{Kind: KindRestoreCluster, OnFail: t.restoreClusterOnFail, Committed: restoreCommitted, CanceledNote: restoreCanceledNote,
		Steps: []task.Step{
			{Name: "Check the plan and put the marker on every server", Interruptible: true, Run: t.rcFence},
			{Name: "Check every server", Interruptible: true, Run: t.rcPreflight},
			{Name: "Read the sequences and hold the clients", Interruptible: true, Run: t.rcHold},
			{Name: rcStepWindow, Irreversible: true, Run: t.rcWindow},
			{Name: rcStepClaim, Run: t.rcClaim},
			{Name: "Resolve the prepared transactions and the bucket moves", Run: t.rcResolve},
			{Name: "Release the archive and start every group on its managed settings", Run: t.rcEach(restoreinst.StepSettle)},
			{Name: "Raise the sequences", Run: t.rcSequences},
			{Name: "Rebuild the standbys", Run: t.rcStandbys},
			{Name: "Wait for the new timelines in the archive", Run: t.rcArchive},
			{Name: "Open the cluster, take the first restore point and start the first backup", Run: t.rcFinish},
		}}
}

// own is the restore's own task as the run holds it, for the row that Reconcile writes: the steps before the one that is named are done, that one is running.
func (r *rcRun) own(current string) *clusterhooks.OwnTask {
	tk := r.env.Task
	tk.State = task.Running
	def := r.t.restoreClusterDefinition()
	tk.Steps = make([]task.StepState, len(def.Steps))
	before := true
	for i, s := range def.Steps {
		st := task.StepPending
		switch {
		case s.Name == current:
			st, before = task.StepRunning, false
		case before:
			st = task.StepDone
		}
		tk.Steps[i] = task.StepState{Name: s.Name, State: st}
	}
	for i, s := range tk.Steps {
		if s.State == task.StepRunning {
			tk.Percent = float64(i) * 100 / float64(len(tk.Steps))
		}
	}
	return &clusterhooks.OwnTask{Task: tk, Lease: r.env.Lease(), LeaseFor: r.env.LeaseLength()}
}

func (t *Tasks) rcLoad(ctx context.Context, env *task.Env) (*rcRun, error) {
	// before anything: the claim by the poll loop writes its own detail over the note
	logLocalResume(env)
	if err := checkHeld(ctx); err != nil {
		return nil, err
	}
	var in RestoreClusterInput
	if err := decode(env, &in); err != nil {
		return nil, err
	}
	if t.Restore == nil {
		return nil, fail("unsupported_operation", "this server cannot restore a cluster")
	}
	h, ok := t.Hooks.(ClusterHooks)
	if !ok {
		return nil, fail("unsupported_operation", "this server cannot hold the clients, read the sequences or reconcile the system database: it cannot restore a cluster")
	}
	if in.Plan.Kind != restoreplan.KindCluster || len(in.Plan.Groups) == 0 {
		return nil, fail("bad_input", "the plan of a cluster restore names the groups of a restore point")
	}
	r := &rcRun{t: t, in: in, groups: append([]restoreplan.GroupPlan(nil), in.Plan.Groups...), hooks: h, env: env}
	sort.Slice(r.groups, func(i, k int) bool { return r.groups[i].GroupID < r.groups[k].GroupID })
	for _, g := range r.groups {
		if len(g.Backups) == 0 || g.RestoreLSN == "" || g.Target.Kind != "name" {
			return nil, fail("bad_input", "the plan of group %d has no backup, no restore point or no LSN of the point", g.GroupID)
		}
	}
	j, ok, err := restorestate.ReadJournal(t.DataDir)
	if err != nil {
		return nil, err
	}
	if ok && j.RestoreID == in.RestoreID {
		r.j = j
	} else {
		r.j = restorestate.Journal{RestoreID: in.RestoreID, TaskID: env.Task.ID, Kind: "cluster", Executor: t.Self, Input: env.Task.Input}
	}
	return r, nil
}

// LocalResumeNote starts the detail of a restore task that was resumed on a server without a sign-in (kingresd -resume-restore); who and why follow.
const LocalResumeNote = "resumed on the server by "

// logLocalResume writes into the log of the kingresd that runs the task that it was resumed on a server: there was no sign-in and no audit event.
func logLocalResume(env *task.Env) {
	if !strings.HasPrefix(env.Task.Detail, LocalResumeNote) {
		return
	}
	var in struct {
		RestoreID int64 `json:"restoreId"`
	}
	_ = json.Unmarshal(env.Task.Input, &in)
	slog.Warn("a paused restore was resumed on a server, without a sign-in", "restore", in.RestoreID, "task", env.Task.ID, "note", env.Task.Detail)
}

func (r *rcRun) marker() *restorestate.Marker {
	return &restorestate.Marker{RestoreID: r.in.RestoreID, Scope: restorestate.ScopeCluster}
}

func (r *rcRun) save(ctx context.Context, step, detail string) error {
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
		if s != r.t.Self {
			_, _ = r.t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FencePut, RestoreID: r.in.RestoreID, Marker: r.marker(), Journal: &cp})
		}
	}
	return nil
}

// markPromoted is riRun.markPromoted for the groups of a cluster restore.
func (r *rcRun) markPromoted(ctx context.Context, groups ...int) error {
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

// saveStrict writes the journal here and on every other server, and fails when one of them does not take it (see riRun.saveStrict).
func (r *rcRun) saveStrict(ctx context.Context) error {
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

// req makes the request of a step for one group: the chain, the named point on its timeline, and the LSN that the replay must reach.
func (r *rcRun) req(g restoreplan.GroupPlan, step string, spec RepoSpec) RestoreStepRequest {
	return RestoreStepRequest{Step: step, RestoreID: r.in.RestoreID, Group: g.GroupID, Repo: spec, SystemIdentifier: g.SystemIdentifier, Label: g.Backups[len(g.Backups)-1],
		Target: RestoreTarget{Kind: g.Target.Kind, Value: g.Target.Value, Timeline: g.Target.Timeline}, WantLSN: g.RestoreLSN, Hold: step == restoreinst.StepSwap, Network: r.j.Network}
}

func (r *rcRun) servers(ctx context.Context) (map[int]string, error) {
	prim := r.j.Primaries
	if len(prim) == 0 {
		var err error
		if prim, err = r.t.Peers.Primaries(ctx); err != nil {
			return nil, err
		}
		r.j.Primaries = prim
	}
	for _, g := range r.groups {
		if _, ok := prim[g.GroupID]; !ok {
			return nil, fail("topology_changed", "the group %d has no primary in the catalogue: the restore was planned for another topology", g.GroupID)
		}
	}
	return prim, nil
}

func (r *rcRun) spec(ctx context.Context) (RepoSpec, error) {
	// After the instances are stopped the system database is gone (the map group is one of them): the specification that was read before is in the journal.
	if len(r.j.Repo) > 0 {
		var spec RepoSpec
		if json.Unmarshal(r.j.Repo, &spec) == nil && spec.ID == r.in.RepositoryID {
			return spec, nil
		}
	}
	_, spec, err := r.t.loadRepository(ctx, r.in.RepositoryID)
	if err == nil {
		if b, merr := json.Marshal(spec); merr == nil {
			r.j.Repo = b
		}
	}
	return spec, err
}

// forEach runs a step for every group, in the order given, on the server of its primary.
func (r *rcRun) forEach(ctx context.Context, order []restoreplan.GroupPlan, step string, each func(g restoreplan.GroupPlan, server string, rep restoreinst.StepReply)) error {
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	prim, err := r.servers(ctx)
	if err != nil {
		return err
	}
	for _, g := range order {
		rep, err := r.t.restoreStepWait(ctx, prim[g.GroupID], r.req(g, step, spec))
		if err != nil {
			return fmt.Errorf("%s of group %d on %s: %w", step, g.GroupID, prim[g.GroupID], err)
		}
		if each != nil {
			each(g, prim[g.GroupID], rep)
		}
	}
	return nil
}

func (t *Tasks) rcFence(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
	if err != nil {
		return err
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
			t.unfence(ctx, r.in.RestoreID, servers)
			return fail("server_requirement_missing", "server %s did not take the marker of the restore, so nothing was changed: %s", s, err.Error())
		}
	}
	return r.save(ctx, "fence", "")
}

func (t *Tasks) rcPreflight(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
	if err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	prim, err := r.servers(ctx)
	if err != nil {
		return err
	}
	// again, now that the marker keeps every primary where it is: a switchover may have come after the plan, and nothing is stopped yet
	if err := r.placement(ctx, prim); err != nil {
		return err
	}
	// the rules of now, read while the system database is that of now: the restored one and the restored directories carry older ones
	if r.j.Network == nil {
		if r.j.Network, err = t.networkInForce(ctx); err != nil {
			return err
		}
	}
	need := int64(0)
	for _, sp := range r.in.Plan.Servers {
		if sp.DiskNeededBytes > need {
			need = sp.DiskNeededBytes
		}
	}
	for _, g := range r.groups {
		q := r.req(g, restoreinst.StepPreflight, spec)
		q.NeedBytes = need
		if _, err := t.Restore.RestoreStep(ctx, prim[g.GroupID], q); err != nil {
			if isFirstWAL(err) {
				return fail(engine.CodeWALMissing, "server %s cannot restore group %d, and nothing was stopped: %s", prim[g.GroupID], g.GroupID, err.Error())
			}
			return fail("scratch_no_room", "server %s cannot take the restore of group %d: %s", prim[g.GroupID], g.GroupID, err.Error())
		}
	}
	return r.save(ctx, "preflight", "")
}

// placement refuses a restore to a point at which a primary ran on another server than it does now (restoreplan.Placement).
func (r *rcRun) placement(ctx context.Context, now map[int]string) error {
	id := r.in.Plan.Request.Target.RestorePointID
	if id == nil {
		return nil
	}
	return r.t.Sys(ctx, func(c *pgx.Conn) error {
		point, err := catalog.GetRestorePoint(ctx, c, *id)
		if errors.Is(err, catalog.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var nodes []restoreplan.PointNode
		if len(point.Nodes) > 0 {
			if err := json.Unmarshal(point.Nodes, &nodes); err != nil {
				return fmt.Errorf("the nodes of restore point %d cannot be read: %w", point.ID, err)
			}
		}
		moved, uncertain, members, err := catalog.Placement(ctx, c, point.TakenAt, nodes, now)
		if err != nil {
			return fmt.Errorf("reading where the primaries ran at the restore point: %w", err)
		}
		if len(moved) > 0 {
			return fail(restoreplan.CodeTopologyChanged, "%s", restoreplan.MovedRefusalText(point.Name, moved, members))
		}
		if len(uncertain) > 0 {
			// not a refusal, and not silent: the last thing that is said before the clients are held
			_ = r.env.SetDetail(ctx, restoreplan.UncertainPlacementNote(uncertain))
		}
		return nil
	})
}

// networkInForce reads the network access rules of the system database.
func (t *Tasks) networkInForce(ctx context.Context) (n *restorestate.NetworkSnapshot, err error) {
	err = t.Sys(ctx, func(c *pgx.Conn) error {
		n, err = catalog.NetworkInForce(ctx, c)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("reading the network access rules: %w", err)
	}
	return n, nil
}

// seqFile is where the readings of the sequences are kept beside the journal (a separate file of its own: it can be large and it is not part of the journal's contract).
func (t *Tasks) seqFile(id int64, which string) string {
	return filepath.Join(t.DataDir, "restore", fmt.Sprintf("sequences-%d-%s.json", id, which))
}

type seqRow struct {
	Key         seqmargin.Key `json:"key"`
	Value       int64         `json:"value"`
	Increment   int64         `json:"increment,omitempty"`
	Min         int64         `json:"min,omitempty"`
	Max         int64         `json:"max,omitempty"`
	Cycle       bool          `json:"cycle,omitempty"`
	NeverCalled bool          `json:"neverCalled,omitempty"`
}

func (t *Tasks) writeSeq(id int64, which string, rd seqmargin.Reading) error {
	rows := make([]seqRow, 0, len(rd))
	for k, v := range rd {
		rows = append(rows, seqRow{Key: k, Value: v.Last, Increment: v.Increment, Min: v.Min, Max: v.Max, Cycle: v.Cycle, NeverCalled: v.NeverCalled})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Key.String() < rows[j].Key.String() })
	b, err := json.Marshal(map[string]any{"at": t.now().UTC(), "rows": rows})
	if err != nil {
		return err
	}
	p := t.seqFile(id, which)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (t *Tasks) readSeq(id int64, which string) (seqmargin.Reading, time.Time, error) {
	b, err := os.ReadFile(t.seqFile(id, which)) //nolint:gosec // below the data directory of kingresd
	if err != nil {
		return nil, time.Time{}, err
	}
	var doc struct {
		At   time.Time `json:"at"`
		Rows []seqRow  `json:"rows"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, time.Time{}, err
	}
	rd := seqmargin.Reading{}
	for _, r := range doc.Rows {
		rd[r.Key] = seqmargin.Seq{Last: r.Value, Increment: r.Increment, Min: r.Min, Max: r.Max, Cycle: r.Cycle, NeverCalled: r.NeverCalled}
	}
	return rd, doc.At, nil
}

// rcHold reads the sequences, holds the clients, and reads them again: the second reading is made when only the service role can write, so a value that a client took before
// is not above it (design 13.5).
func (t *Tasks) rcHold(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
	if err != nil {
		return err
	}
	first, err := r.hooks.Sequences(ctx)
	if err != nil {
		return fmt.Errorf("reading the sequences: %w", err)
	}
	// a preflight of an earlier build did not read the rules: the system database is still that of now
	if r.j.Network == nil {
		if r.j.Network, err = t.networkInForce(ctx); err != nil {
			return err
		}
	}
	if err := t.writeSeq(r.in.RestoreID, "first", first); err != nil {
		return err
	}
	if err := r.hooks.Hold(ctx); err != nil {
		_ = r.hooks.Release(context.WithoutCancel(ctx))
		return fmt.Errorf("holding the clients: %w", err)
	}
	final, err := r.hooks.Sequences(ctx)
	if err != nil {
		_ = r.hooks.Release(context.WithoutCancel(ctx))
		return fmt.Errorf("reading the sequences after the clients were put out: %w", err)
	}
	if err := t.writeSeq(r.in.RestoreID, "final", final); err != nil {
		return err
	}
	return r.save(ctx, "hold", fmt.Sprintf("%d sequences", len(final)))
}

func (t *Tasks) rcEach(step string) func(ctx context.Context, env *task.Env) error {
	return func(ctx context.Context, env *task.Env) error {
		r, err := t.rcLoad(ctx, env)
		if err != nil {
			return err
		}
		if err := r.forEach(ctx, r.groups, step, nil); err != nil {
			return err
		}
		return r.save(ctx, step, "")
	}
}

// promotionOrder puts the map group last: the other groups are promoted while it is still paused (design 13.2 step 9).
func promotionOrder(groups []restoreplan.GroupPlan) []restoreplan.GroupPlan {
	out := make([]restoreplan.GroupPlan, 0, len(groups))
	var last []restoreplan.GroupPlan
	for _, g := range groups {
		if g.GroupID == mapGroup {
			last = append(last, g)
		} else {
			out = append(out, g)
		}
	}
	return append(out, last...)
}

func (t *Tasks) rcClaim(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
	if err != nil {
		return err
	}
	prim, err := r.servers(ctx)
	if err != nil {
		return err
	}
	if err := r.hooks.Claim(ctx, mapGroup, prim[mapGroup]); err != nil {
		return fmt.Errorf("claiming the map group in the catalogue: %w", err)
	}
	if err := r.hooks.StoreNetwork(ctx, r.j.Network); err != nil {
		return fmt.Errorf("storing the network access rules in the restored system database: %w", err)
	}
	if mr, ok := r.hooks.(ManagerRestarter); ok {
		if !r.j.Done(stepOthersRestarted) {
			if err := mr.RestartOthers(ctx); err != nil {
				return fmt.Errorf("asking the other kingresd to restart: %w", err)
			}
			if err := r.save(ctx, stepOthersRestarted, ""); err != nil {
				return err
			}
		}
		if !r.j.Done(stepSelfRestarted) {
			// the entry is written first: the process is gone when the call works, and what comes back goes on from the journal at the reconciliation
			if err := r.save(ctx, stepSelfRestarted, ""); err != nil {
				return err
			}
			if err := mr.RestartSelf(ctx); err != nil {
				// the exit did not happen: the entry is taken back, so that the step that is run again asks again
				for i := range r.j.Steps {
					if r.j.Steps[i].Name == stepSelfRestarted {
						r.j.Steps[i].Done = false
					}
				}
				_ = r.save(ctx, "", "")
				return fmt.Errorf("restarting this kingresd: %w", err)
			}
		}
	}
	if err := r.hooks.Reconcile(ctx, r.in.RestoreID, r.own(rcStepClaim)); err != nil {
		return fmt.Errorf("reconciling the system database: %w", err)
	}
	return r.save(ctx, "claim", "")
}

func (t *Tasks) rcResolve(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
	if err != nil {
		return err
	}
	rep, err := r.hooks.Resolve(ctx)
	if err != nil {
		return fmt.Errorf("resolving the transactions that were left open: %w", err)
	}
	b, _ := json.Marshal(rep)
	return r.save(ctx, "resolve", string(b))
}

func (t *Tasks) rcSequences(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
	if err != nil {
		return err
	}
	first, _, err := t.readSeq(r.in.RestoreID, "first")
	if err != nil {
		return fmt.Errorf("the first reading of the sequences: %w", err)
	}
	final, _, err := t.readSeq(r.in.RestoreID, "final")
	if err != nil {
		return fmt.Errorf("the final reading of the sequences: %w", err)
	}
	restored, err := r.hooks.Sequences(ctx)
	if err != nil {
		return fmt.Errorf("reading the sequences of the restored cluster: %w", err)
	}
	plan := seqmargin.Plan(first, final, restored)
	if need := seqmargin.Needed(plan); len(need) > 0 {
		if err := r.hooks.RaiseSequences(ctx, need); err != nil {
			return fmt.Errorf("raising the sequences: %w", err)
		}
	}
	n, largest := seqmargin.Summary(plan)
	detail := fmt.Sprintf("%d raised, the largest jump %d", n, largest)
	// a sequence with less room than the margin is set to its limit and told here, never refused: the restore is past its point of no return
	if shorts := seqmargin.Shorts(plan); len(shorts) > 0 {
		names := make([]string, 0, len(shorts))
		for i, s := range shorts {
			if i == 10 {
				names = append(names, fmt.Sprintf("and %d more", len(shorts)-10))
				break
			}
			name := s.Key.String()
			if s.Cycle {
				name += " (it cycles: values may come again)"
			}
			names = append(names, name)
		}
		detail += fmt.Sprintf("; %d sequences have less room than the margin: %s", len(shorts), strings.Join(names, ", "))
	}
	return r.save(ctx, "sequences", detail)
}

func (t *Tasks) rcStandbys(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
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
	if err := r.rebuildStandbys(ctx, servers, spec); err != nil {
		return err
	}
	return r.save(ctx, "standbys", "")
}

// rebuildStandbys releases the standbys of every group before it rebuilds the first. A server answers for its standbys only while its first instance runs, and that
// instance can be the standby of a group that comes later (after a switchover or a failover): released group by group, the rebuild of an earlier group waited for a server
// that waited for the release of a later one, and the restore paused.
func (r *rcRun) rebuildStandbys(ctx context.Context, servers []string, spec RepoSpec) error {
	for _, g := range r.groups {
		q := r.req(g, restoreinst.StepRelease, spec)
		q.StandbysOnly = true
		for _, s := range servers {
			if _, err := r.t.restoreStepWait(ctx, s, q); err != nil && !strings.Contains(err.Error(), "no_instance_here") {
				return fmt.Errorf("releasing the standbys of group %d on %s: %w", g.GroupID, s, err)
			}
		}
	}
	for _, g := range r.groups {
		if err := r.hooks.RebuildStandbys(ctx, g.GroupID); err != nil {
			return fmt.Errorf("rebuilding the standbys of group %d: %w", g.GroupID, err)
		}
	}
	return nil
}

func (t *Tasks) rcArchive(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
	if err != nil {
		return err
	}
	spec, err := r.spec(ctx)
	if err != nil {
		return err
	}
	tls := map[int]uint32{}
	for _, part := range strings.Split(r.j.StepDetail("promote"), ",") {
		g, tl, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		gi, e1 := strconv.Atoi(g)
		n, e2 := strconv.ParseUint(tl, 10, 32)
		if e1 == nil && e2 == nil {
			tls[gi] = uint32(n)
		}
	}
	deadline := t.now().Add(t.archiveWait())
	for _, g := range r.groups {
		want := tls[g.GroupID]
		if want <= g.Target.Timeline {
			return fail("restore_failed", "the promotion of group %d did not make a new timeline (%d after %d)", g.GroupID, want, g.Target.Timeline)
		}
		lin := t.lineageOf(spec, g.GroupID, g.SystemIdentifier)
		for {
			st, err := t.Engine.ArchiveStatus(ctx, lin)
			found := false
			if err == nil {
				for _, tl := range st.Timelines {
					found = found || tl.Timeline >= want
				}
			}
			if found {
				break
			}
			if t.now().After(deadline) {
				return fail("archive_not_ready", "the archive of the new timeline %d of group %d is not in the repository: its archive_command does not push (an overridden value?) or is held", want, g.GroupID)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(t.pollEvery()):
			}
		}
	}
	return r.save(ctx, "archive", "")
}

type clusterReport struct {
	RestoredAt   time.Time      `json:"restoredAt"`
	RestorePoint string         `json:"restorePoint"`
	Groups       []int          `json:"groups"`
	Timelines    string         `json:"newTimelines"`
	Sequences    string         `json:"sequences"`
	Resolved     *ResolveReport `json:"resolved,omitempty"`
	FirstPoint   string         `json:"firstRestorePoint,omitempty"`
	FirstBackup  int64          `json:"firstBackupTask,omitempty"`
	// FirstBackupPending says that the restore still owes its first full backup (StartFirstBackups).
	FirstBackupPending bool     `json:"firstBackupPending,omitempty"`
	OldDirs            []oldDir `json:"oldDirectories"`
	Notes              []string `json:"notes"`
	LedgerOpen         []string `json:"ledgerOpen,omitempty"`
	// Ledger is what each ledger chain recorded after the point (design 16); absent when the hooks cannot read the chains.
	Ledger *restoreledger.Report `json:"ledger,omitempty"`
}

func (t *Tasks) rcFinish(ctx context.Context, env *task.Env) error {
	r, err := t.rcLoad(ctx, env)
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
	prim, _ := r.servers(ctx)
	rep := clusterReport{RestoredAt: t.now().UTC(), Timelines: r.j.StepDetail("promote"), Sequences: r.j.StepDetail("sequences")}
	if r.in.Plan.Point != nil {
		rep.RestorePoint = *r.in.Plan.Point
	}
	var rr ResolveReport
	if json.Unmarshal([]byte(r.j.StepDetail("resolve")), &rr) == nil && r.j.StepDetail("resolve") != "" {
		rep.Resolved = &rr
	}
	for _, g := range r.groups {
		rep.Groups = append(rep.Groups, g.GroupID)
		var bytes int64
		if sz, ok := t.oldSize(ctx, prim[g.GroupID], &riRun{t: t, in: RestoreInstanceInput{RestoreID: r.in.RestoreID, GroupID: g.GroupID}, gp: g}, spec); ok {
			bytes = sz
		}
		rep.OldDirs = append(rep.OldDirs, oldDir{Server: prim[g.GroupID], Bytes: bytes})
	}
	rep.Notes = []string{"The cluster is back at a point where no distributed transaction was half-committed; it is not one instant: the primaries' points are at slightly different moments.",
		"The sequences were raised above what the clients had been given; in an empty cluster the values after the point would be issued again.",
		"The ledger chains went back to the point: the publisher refuses to sign until an administrator accepts the restore (see the ledger alert); this restore does not write that acceptance.",
		"The old data directories are kept until backup.restore.cleanup removes them."}
	if r.j.Network == nil {
		rep.Notes = append(rep.Notes, "The network access rules in force are those of the restore point: check them and save the rules that you want again.")
	}
	rep.Ledger, rep.LedgerOpen = ledgerOf(ctx, r.hooks)
	// the clients come back before the fence ends, and the first point and the first backup are the last acts
	if err := r.hooks.Release(ctx); err != nil {
		return fmt.Errorf("opening the cluster to its clients: %w", err)
	}
	if name, err := r.hooks.FirstPoint(ctx); err != nil {
		rep.Notes = append(rep.Notes, "The first restore point after the restore was not taken: "+err.Error())
	} else {
		rep.FirstPoint = name
	}
	rep.FirstBackupPending = true // it is refused while this task is active: StartFirstBackups starts it afterwards
	rep.Notes = append(rep.Notes, fmt.Sprintf(firstBackupNotYet, "the cluster"))
	for _, g := range r.groups {
		q := r.req(g, restoreinst.StepRelease, spec)
		for _, s := range servers {
			if _, err := t.restoreStepWait(ctx, s, q); err != nil && !strings.Contains(err.Error(), "no_instance_here") {
				return fmt.Errorf("taking the restoring mark off the instances of group %d on %s: %w", g.GroupID, s, err)
			}
		}
	}
	if err := t.Sys(ctx, func(c *pgx.Conn) error { return catalog.FinishRestore(ctx, c, r.in.RestoreID, "completed", rep) }); err != nil {
		return fmt.Errorf("recording the restore: %w", err)
	}
	for _, s := range servers {
		if _, err := t.Restore.Fence(ctx, s, RestoreFenceRequest{Op: FenceDelete, RestoreID: r.in.RestoreID, KeepJournal: true}); err != nil {
			return fmt.Errorf("ending the marker on %s: %w", s, err)
		}
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("%d groups restored to %s", len(rep.Groups), rep.RestorePoint))
	return nil
}

// restoreClusterOnFail is the instance restore's: before the point of no return the marker comes off and the hold is released; after it nothing is undone.
func (t *Tasks) restoreClusterOnFail(ctx context.Context, tk task.Task) {
	if h, ok := t.Hooks.(ClusterHooks); ok && tk.Mark != MarkCommitted && tk.Mark != task.MarkUnreadable {
		_ = h.Release(ctx)
	}
	t.restoreInstanceOnFail(ctx, tk)
}

var _ = errors.New
