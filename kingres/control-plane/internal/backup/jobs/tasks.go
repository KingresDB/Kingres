// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// LimitsOf makes the limits of the scratch restore from the settings (verification.amcheckRelations, verification.maxGigabytes, restore.keepScratchOnFailure and
// restore.scratchPerServer).
func LimitsOf(s settings.Settings) engine.Limits {
	return engine.Limits{AmcheckRelations: s.Verification.AmcheckRelations, MaxBytes: int64(s.Verification.MaxGigabytes) << 30, KeepScratchOnFailure: s.Restore.KeepScratchOnFailure,
		ScratchPerServer: s.Restore.ScratchPerServer}
}

// withLimits puts the limits of the settings in the context of an engine call that starts a scratch instance. Settings that cannot be read leave the defaults.
func (t *Tasks) withLimits(ctx context.Context) context.Context {
	st := settings.Defaults()
	_ = t.Sys(ctx, func(c *pgx.Conn) error {
		s, err := catalog.LoadSettings(ctx, c)
		if err == nil {
			st = s
		}
		return err
	})
	return engine.WithLimits(ctx, LimitsOf(st))
}

// Tasks builds the definitions of the tasks that this package runs.
type Tasks struct {
	// Sys runs f on a connection to the system database.
	Sys func(ctx context.Context, f func(c *pgx.Conn) error) error
	// Peers reaches the servers.
	Peers Peers
	// Engine is the engine of the leader: expiry and verification read the repository from it.
	Engine engine.Engine
	// ClusterID names this cluster (the identity file of a repository). DataDir is the data directory of kingresd on this server.
	ClusterID func() string
	DataDir   string
	// PollEvery is how often a running backup is asked for its state (default 2 seconds).
	PollEvery time.Duration
	// Points takes the restore points of a run and of the schedules; nil on a server that cannot (the run then says so).
	Points PointTaker
	// SecretServers reads which servers hold the active generation of a secret of the shared credential store; nil on a server that cannot (the task then says so).
	SecretServers SecretServers
	// SweepAge is how long an incomplete backup must have been left alone before its objects are swept (default 2 hours): a backup that a job still writes is never swept.
	SweepAge time.Duration
	// CancelRunning cancels the backup tasks that are running, except the task with the id given (the switch-off itself), and returns how many it cancelled; nil
	// cancels nothing.
	CancelRunning func(ctx context.Context, except int64) (int, error)
	// Restorer and RoleConn restore a table or a database into the live cluster as the role of the person who asked; nil on a server that cannot.
	Restorer Restorer
	RoleConn RoleConnector
	// Restore reaches the servers for the restore of an instance; Hooks is what the restore needs of the cluster (nil leaves those parts out and the report says
	// so). Self is the name of this server (the executor of a restore), ArchiveWait the longest wait for the archive of the new timeline (default 10 minutes).
	Restore     RestorePeers
	Hooks       RestoreHooks
	Self        string
	ArchiveWait time.Duration
	// LeaderTerm is the term of this server as the manager leader (false: it is not the leader); nil where there is only one server to speak of.
	LeaderTerm func() (int64, bool)
	// CancelTask ends a task by cancelling it (the engine's Cancel); the rollback of a restore ends the paused restore with it.
	CancelTask func(ctx context.Context, id int64) error
	// Alerts raises and clears the alerts of the feature that the tasks own (restorePointFailing); nil raises none.
	Alerts AlertSink
	Now    func() time.Time
}

func (t *Tasks) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tasks) sweepAge() time.Duration {
	if t.SweepAge > 0 {
		return t.SweepAge
	}
	return 2 * time.Hour
}

// sweep removes what failed backups left in the repository (design 10.2): the objects of a backup with no complete marker that nothing has written to for SweepAge. A failure
// of the sweep is told, never fatal: the leftovers are only objects.
func (t *Tasks) sweep(ctx context.Context, spec RepoSpec) ([]engine.Swept, string) {
	gone, err := t.Engine.Sweep(ctx, t.local(spec), t.now().Add(-t.sweepAge()))
	if err != nil {
		return gone, err.Error()
	}
	return gone, ""
}

func (t *Tasks) pollEvery() time.Duration {
	if t.PollEvery > 0 {
		return t.PollEvery
	}
	return 2 * time.Second
}

// Definitions returns the definitions of the kinds of this package.
func (t *Tasks) Definitions() []task.Definition {
	return append([]task.Definition{t.probeDefinition(), t.expireDefinition(), t.runDefinition(), t.verifyDefinition(), t.restorePointDefinition(), t.rebuildDefinition(), t.enableDefinition(), t.disableDefinition(), t.restoreInstanceDefinition(), t.restoreClusterDefinition(), t.credentialsDefinition()}, append(t.restoreEndDefinitions(), t.restoreDefinitions()...)...)
}

// failure is the error of a step that carries the code of the task's failure.
type failure struct {
	code, msg string
	retry     bool
}

func (f *failure) Error() string       { return f.msg }
func (f *failure) TaskCode() string    { return f.code }
func (f *failure) TaskRetryable() bool { return f.retry }

func fail(code, format string, a ...any) error {
	return &failure{code: code, msg: fmt.Sprintf(format, a...)}
}

func decode(env *task.Env, v any) error {
	if err := json.Unmarshal(env.Task.Input, v); err != nil {
		return fail("bad_input", "the input of the task cannot be read")
	}
	return nil
}

// loadRepository reads a repository row and its specification.
func (t *Tasks) loadRepository(ctx context.Context, id int64) (catalog.Repository, RepoSpec, error) {
	var row catalog.Repository
	var spec RepoSpec
	err := t.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		if row, err = catalog.GetRepository(ctx, c, id); err != nil {
			return err
		}
		spec, err = SpecOf(row, t.ClusterID())
		return err
	})
	if errors.Is(err, catalog.ErrNotFound) {
		return row, spec, fail("not_found", "the repository %d does not exist", id)
	}
	return row, spec, err
}

// local is the repository as the leader's own engine opens it.
func (t *Tasks) local(s RepoSpec) engine.Repository {
	return s.Repository(filepath.Clean(t.DataDir), []string{filepath.Join(t.DataDir, "instances")})
}

// ---------------------------------------------------------------- backup.repository.probe

// ProbeInput is the input of backup.repository.probe.
type ProbeInput struct {
	RepositoryID int64 `json:"repositoryId"`
}

func (t *Tasks) probeDefinition() task.Definition {
	return task.Definition{Kind: KindProbe, Steps: []task.Step{{Name: "Probe the repository on every server and record the result", Interruptible: true, Run: t.probeStep}}}
}

// probeDoc is what the repository keeps of its last probe (last_probe): one entry per server.
type probeDoc struct {
	At      time.Time            `json:"at"`
	OK      bool                 `json:"ok"`
	Servers []engine.ProbeResult `json:"servers"`
	Warning []string             `json:"warnings,omitempty"`
	Failed  []string             `json:"failed,omitempty"`
}

func (t *Tasks) probeStep(ctx context.Context, env *task.Env) error {
	var in ProbeInput
	if err := decode(env, &in); err != nil {
		return err
	}
	_, spec, err := t.loadRepository(ctx, in.RepositoryID)
	if err != nil {
		return err
	}
	doc, _, err := t.probeAll(ctx, in.RepositoryID, spec)
	if err != nil {
		return err
	}
	_ = env.SetDetail(ctx, probeSummary(doc))
	return nil
}

// probeAll probes the repository from every server, records the result and says what failed (the detail is the first failure).
func (t *Tasks) probeAll(ctx context.Context, repositoryID int64, spec RepoSpec) (probeDoc, string, error) {
	servers, err := t.Peers.Servers(ctx)
	if err != nil {
		return probeDoc{}, "", fmt.Errorf("reading the servers of the cluster: %w", err)
	}
	if len(servers) == 0 {
		return probeDoc{}, "", fail("no_servers", "the cluster lists no server to probe from")
	}
	var mb int
	if err := t.Sys(ctx, func(c *pgx.Conn) error {
		st, err := catalog.LoadSettings(ctx, c)
		mb = st.Probe.Megabytes
		return err
	}); err != nil {
		return probeDoc{}, "", fmt.Errorf("reading the settings: %w", err)
	}
	sort.Strings(servers)
	results := make([]engine.ProbeResult, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := t.Peers.Probe(ctx, s, ProbeRequest{Repo: spec, Megabytes: mb})
			if err != nil {
				// A server that cannot be asked has not shown that it can use the repository: that is a failed probe of that server, not a failed task.
				r = engine.ProbeResult{ProbeResult: repo.ProbeResult{Server: s, Steps: []repo.ProbeStep{{Name: "reach the server", Error: err.Error()}}}}
			}
			results[i] = r
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return probeDoc{}, "", ctx.Err()
	}
	doc := probeDoc{At: t.now().UTC(), OK: true, Servers: results}
	detail := ""
	for _, r := range results {
		if !r.OK {
			doc.OK = false
			msg := r.Server + ": " + failedStep(r)
			doc.Failed = append(doc.Failed, msg)
			if detail == "" {
				detail = msg
			}
		}
		for _, w := range r.Warnings {
			doc.Warning = appendUnique(doc.Warning, w.Code)
		}
	}
	if err := t.Sys(ctx, func(c *pgx.Conn) error { return catalog.RecordProbe(ctx, c, repositoryID, doc.OK, detail, doc) }); err != nil {
		return doc, detail, fmt.Errorf("recording the probe: %w", err)
	}
	return doc, detail, nil
}

func failedStep(r engine.ProbeResult) string {
	for _, s := range r.Steps {
		if !s.OK && s.Error != "" {
			return s.Name + ": " + s.Error
		}
	}
	return "the probe failed"
}

func probeSummary(d probeDoc) string {
	if d.OK {
		return fmt.Sprintf("the repository works from all %d servers", len(d.Servers))
	}
	return "the repository does not work from: " + strings.Join(d.Failed, "; ")
}

func appendUnique(s []string, v string) []string {
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

// ---------------------------------------------------------------- backup.expire

// ExpireInput is the input of backup.expire.
type ExpireInput struct {
	RepositoryID int64 `json:"repositoryId"`
}

// ExpirePlan is what an expiry keeps and removes over every lineage of a repository.
type ExpirePlan struct {
	Kept       []string          `json:"kept"`
	Expired    []string          `json:"expired"`
	Reasons    map[string]string `json:"reasons,omitempty"`
	WALDeleted int               `json:"walFilesDeleted"`
	// Held lists the lineages (by group) that were left alone and why.
	Held []string `json:"held,omitempty"`
}

// ExpireRepository applies the retention policy to every lineage of the repository (or, with dryRun, only says what it would do). A backup is named by its label, with
// "gN:" in front when two lineages hold the same label. Nothing is deleted from a lineage in the hold after a failed verification (design 11.3).
func ExpireRepository(ctx context.Context, c catalog.DB, eng engine.Engine, spec RepoSpec, local engine.Repository, now time.Time, dryRun bool) (ExpirePlan, error) {
	plan := ExpirePlan{Kept: []string{}, Expired: []string{}, Reasons: map[string]string{}}
	policy, err := catalog.GetRetention(ctx, c, spec.ID)
	if err != nil {
		return plan, err
	}
	lineages, err := catalog.ListLineages(ctx, c)
	if err != nil {
		return plan, err
	}
	seen := map[string]bool{}
	name := func(group int, label string) string {
		if seen[label] {
			return fmt.Sprintf("g%d:%s", group, label)
		}
		seen[label] = true
		return label
	}
	for _, l := range lineages {
		if l.RepositoryID != spec.ID || l.State == "retired" {
			continue
		}
		prot, err := catalog.ProtectionOf(ctx, c, l.ID, now)
		if err != nil {
			return plan, err
		}
		if prot.RecentVerifyFailure && !dryRun {
			plan.Held = append(plan.Held, fmt.Sprintf("group %d: a verification failed less than %s ago, nothing is deleted", l.GroupID, catalog.VerifyFailureHold))
			continue
		}
		lin := engine.Lineage{Repository: local, GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier}
		res, err := eng.Expire(ctx, lin, engine.RetentionPlan{Policy: policy, Now: now, Protect: prot.Labels, DryRun: dryRun})
		if err != nil {
			return plan, fmt.Errorf("group %d: %w", l.GroupID, err)
		}
		names := map[string]string{}
		for _, k := range res.Kept {
			names[k] = name(l.GroupID, k)
			plan.Kept = append(plan.Kept, names[k])
		}
		for _, k := range res.Expired {
			names[k] = name(l.GroupID, k)
			plan.Expired = append(plan.Expired, names[k])
		}
		for k, why := range res.Reasons {
			if n, ok := names[k]; ok {
				plan.Reasons[n] = why
			}
		}
		plan.WALDeleted += res.WALDeleted
		if !dryRun {
			if err := catalog.MarkExpired(ctx, c, l.ID, res.Expired); err != nil {
				return plan, err
			}
		}
	}
	return plan, nil
}

func (t *Tasks) expireDefinition() task.Definition {
	return task.Definition{Kind: KindExpire, Steps: []task.Step{{Name: "Apply the retention policy", Interruptible: true, Run: t.expireStep}}}
}

func (t *Tasks) expireStep(ctx context.Context, env *task.Env) error {
	if err := checkHeld(ctx); err != nil {
		return err
	}
	var in ExpireInput
	if err := decode(env, &in); err != nil {
		return err
	}
	_, spec, err := t.loadRepository(ctx, in.RepositoryID)
	if err != nil {
		return err
	}
	var plan ExpirePlan
	var swept []engine.Swept
	var sweepErr string
	err = t.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		// the leftovers of failed backups go first: the expiry never runs beside a backup (Conflict), so nothing it sweeps is being written
		swept, sweepErr = t.sweep(ctx, spec)
		plan, err = ExpireRepository(ctx, c, t.Engine, spec, t.local(spec), t.now(), false)
		return err
	})
	if err != nil {
		return fail("expire_failed", "%v", err)
	}
	d := fmt.Sprintf("expired %d backups, kept %d, deleted %d WAL files", len(plan.Expired), len(plan.Kept), plan.WALDeleted)
	if len(swept) > 0 {
		d += fmt.Sprintf("; swept the objects of %d incomplete backups", len(swept))
	}
	if sweepErr != "" {
		d += "; the sweep failed: " + sweepErr
	}
	if len(plan.Held) > 0 {
		d += "; " + strings.Join(plan.Held, "; ")
	}
	_ = env.SetDetail(ctx, d)
	return nil
}

// ---------------------------------------------------------------- backup.run

// RunInput is the input of backup.run. Groups are the groups to back up, resolved when the run was asked for.
type RunInput struct {
	RepositoryID   int64  `json:"repositoryId"`
	Kind           string `json:"kind"`
	Groups         []int  `json:"groups"`
	FallbackToFull bool   `json:"fallbackToFull"`
	Trigger        string `json:"trigger"`
	// ControlServers are the servers whose control files the run writes (design 10.5); empty when the setting backup.controlFilesEnabled is off.
	ControlServers []string `json:"controlServers,omitempty"`
	// ScheduleID is the schedule that started the run, 0 for a run an administrator asked for.
	ScheduleID int64 `json:"scheduleId,omitempty"`
	// Parallel is how many groups are backed up at once (the setting backup.maxParallelGroups when the run was asked for; 0 and 1 mean one after the other).
	Parallel int `json:"parallel,omitempty"`
}

// batches cuts the groups of a run into the sets that are backed up together: one group each, or as many as the run's parallelism allows.
func (in RunInput) batches() [][]int {
	n := in.Parallel
	if n < 1 {
		n = 1
	}
	var out [][]int
	for i := 0; i < len(in.Groups); i += n {
		end := i + n
		if end > len(in.Groups) {
			end = len(in.Groups)
		}
		out = append(out, in.Groups[i:end])
	}
	return out
}

func (t *Tasks) runDefinition() task.Definition {
	return task.Definition{Kind: KindRun, Dynamic: func(raw json.RawMessage) ([]task.Step, error) {
		var in RunInput
		if err := json.Unmarshal(raw, &in); err != nil || len(in.Groups) == 0 {
			return nil, errors.New("a backup run needs the groups it backs up")
		}
		steps := []task.Step{{Name: "Record the run", Run: t.startRunStep}, {Name: "Take the restore point before the run", Interruptible: true, Run: t.pointStep(sectionPointBefore, "beforeRun")}}
		for _, b := range in.batches() {
			name := fmt.Sprintf("Back up group %d", b[0])
			if len(b) > 1 {
				ids := make([]string, len(b))
				for i, g := range b {
					ids[i] = fmt.Sprint(g)
				}
				name = "Back up groups " + strings.Join(ids, ", ")
			}
			steps = append(steps, task.Step{Name: name, Interruptible: true, Run: t.groupsStep(b)})
		}
		for _, s := range in.ControlServers {
			steps = append(steps, task.Step{Name: "Control files on server " + s, Interruptible: true, Run: t.controlStep(s)})
		}
		steps = append(steps, task.Step{Name: "Take the restore point after the run", Interruptible: true, Run: t.pointStep(sectionPointAfter, "afterRun")})
		return append(steps, task.Step{Name: "Finish the run", Run: t.finishRunStep}), nil
	}, OnFail: t.runOnFail}
}

func (t *Tasks) startRunStep(ctx context.Context, env *task.Env) error {
	if err := checkHeld(ctx); err != nil {
		return err
	}
	var in RunInput
	if err := decode(env, &in); err != nil {
		return err
	}
	if _, _, err := t.loadRepository(ctx, in.RepositoryID); err != nil {
		return err
	}
	return t.Sys(ctx, func(c *pgx.Conn) error {
		if _, err := catalog.RunOfTask(ctx, c, env.Task.ID); err == nil {
			return nil // repeated after a change of the leader: the run is there
		} else if !errors.Is(err, catalog.ErrNotFound) {
			return err
		}
		// a run is recorded as a schedule's or as one that was asked for (backup_run and the contract know no other): the first backup after a restore is asked for by the
		// restore, which the actor names
		trigger := in.Trigger
		if trigger != "schedule" {
			trigger = "manual"
		}
		id := env.Task.ID
		var sid *int64
		if in.ScheduleID != 0 {
			sid = &in.ScheduleID
		}
		_, err := catalog.StartScheduledRun(ctx, c, &id, trigger, sid, in.Kind, in.RepositoryID, env.Task.CreatedBy)
		return err
	})
}

// groupDoc is what the totals of a run keep of one group.
type groupDoc struct {
	State    string `json:"state"`
	Label    string `json:"label,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Server   string `json:"server,omitempty"`
	Instance int    `json:"instance,omitempty"`
	Source   string `json:"source,omitempty"`
	Note     string `json:"note,omitempty"`
	Code     string `json:"code,omitempty"`
	Error    string `json:"error,omitempty"`
}

// groupsStep backs up a set of groups at the same time (backup.maxParallelGroups): each group is a run of its own on the server of its primary, so the set takes as long as
// its slowest group. A failed group is recorded in the run and does not stop the others; an error of the engine of the tasks (a lost lease, a cancel) stops the set.
func (t *Tasks) groupsStep(groups []int) func(ctx context.Context, env *task.Env) error {
	if len(groups) == 1 {
		return t.groupStep(groups[0])
	}
	return func(ctx context.Context, env *task.Env) error {
		errs := make([]error, len(groups))
		var wg sync.WaitGroup
		for i, g := range groups {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = t.groupStep(g)(ctx, env)
			}()
		}
		wg.Wait()
		return errors.Join(errs...)
	}
}

func (t *Tasks) groupStep(group int) func(ctx context.Context, env *task.Env) error {
	return func(ctx context.Context, env *task.Env) error {
		if err := checkHeld(ctx); err != nil {
			return err
		}
		var in RunInput
		if err := decode(env, &in); err != nil {
			return err
		}
		_, spec, err := t.loadRepository(ctx, in.RepositoryID)
		if err != nil {
			return err
		}
		var runID int64
		var st = struct {
			s      string
			source string
			opts   RunOptions
			cap    int
			n      int
			full   bool
		}{}
		err = t.Sys(ctx, func(c *pgx.Conn) error {
			run, err := catalog.RunOfTask(ctx, c, env.Task.ID)
			if err != nil {
				return err
			}
			runID = run.ID
			if g, err := catalog.RunGroups(ctx, c, runID); err == nil {
				if raw, ok := g[group]; ok {
					var d groupDoc
					if json.Unmarshal(raw, &d) == nil && d.State == "complete" {
						st.s = "done" // the step was finished before the leader changed
						return nil
					}
				}
			}
			cfg, err := catalog.LoadSettings(ctx, c)
			if err != nil {
				return err
			}
			policy, err := catalog.GetRetention(ctx, c, in.RepositoryID)
			if err != nil {
				return err
			}
			st.source = cfg.Backup.Source
			st.opts = RunOptions{Fast: cfg.Backup.CheckpointFast, SwitchWALSeconds: cfg.Backup.SwitchWalSeconds, EndSegmentDeadlineSeconds: cfg.Backup.EndSegmentDeadlineSecs,
				FallbackToFull: in.FallbackToFull}
			if cfg.Backup.RateLimitMegabytesPerSec > 0 {
				st.opts.RateLimitBytesPerSec = int64(cfg.Backup.RateLimitMegabytesPerSec) << 20
			}
			st.cap = policy.IncrementalPerFull
			st.n, st.full, err = catalog.IncrementalsSinceFull(ctx, c, in.RepositoryID, group)
			return err
		})
		if err != nil {
			return fmt.Errorf("reading the catalogue: %w", err)
		}
		if st.s == "done" {
			return nil
		}
		kind, note := in.Kind, ""
		if kind == string(engine.Incremental) && st.full && st.cap > 0 && st.n >= st.cap {
			kind, note = string(engine.Full), fmt.Sprintf("a full backup, because the chain already holds %d incremental backups (retention.incrementalPerFull)", st.n)
		}

		out := t.runGroup(ctx, env, spec, in, group, kind, st.opts, st.source)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		doc := groupDoc{Kind: kind, Note: note}
		if out.note != "" {
			doc.Note = strings.TrimSpace(doc.Note + " " + out.note)
		}
		var rec *repo.BackupRecord
		if out.err != nil {
			doc.State, doc.Error, doc.Code, doc.Server = "failed", out.err.Error(), out.code, out.server
		} else {
			rec = out.status.Record
			doc.State, doc.Label, doc.Kind, doc.Server, doc.Instance, doc.Source = "complete", rec.Label, rec.Kind, out.server, out.status.InstanceID, out.status.Role
			if rec.FallbackReason != "" {
				doc.Note = rec.FallbackReason
			}
		}
		err = t.Sys(ctx, func(c *pgx.Conn) error {
			if rec != nil {
				l, err := catalog.EnsureLineage(ctx, c, in.RepositoryID, repo.Lineage{GroupID: group, SystemIdentifier: out.status.SystemIdentifier}, env.Task.CreatedBy)
				if err != nil {
					return err
				}
				if _, err := catalog.UpsertBackup(ctx, c, l.ID, &runID, *rec, env.Task.CreatedBy); err != nil {
					return err
				}
			}
			return catalog.SetRunGroup(ctx, c, runID, group, doc)
		})
		if err != nil {
			return fmt.Errorf("recording the backup of group %d: %w", group, err)
		}
		_ = env.SetDetail(ctx, fmt.Sprintf("group %d: %s %s", group, doc.State, firstNonEmpty(doc.Label, doc.Error)))
		return nil
	}
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

type groupOutcome struct {
	status RunStatus
	server string
	source string // primary or standby
	note   string
	code   string
	err    error
}

// withServerRate lays the read rate that one server has of its own (the override of backup.rateLimitMegabytesPerSecond for that server; 0 means none) over the options of a
// run. A catalogue that cannot be read leaves the rate of the cluster.
func (t *Tasks) withServerRate(ctx context.Context, server string, opts RunOptions) RunOptions {
	var over map[string]settings.ServerOverride
	if err := t.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		over, err = catalog.LoadServerOverrides(ctx, c)
		return err
	}); err != nil {
		return opts
	}
	if r := over[server].RateLimitMBps; r != nil {
		opts.RateLimitBytesPerSec = int64(*r) << 20
	}
	return opts
}

// maxJobRetries is how many times runOn starts a job again under a numbered key after a failed one (the last failed job is then the failure of the group).
const maxJobRetries = 5

// runOn has a server take the backup (of the primary of the group, or of a ready standby that runs there) and follows it to its end. A job that the server does not know is
// started; a job that vanishes while it is followed (the server restarted) is a failure of the group.
func (t *Tasks) runOn(ctx context.Context, env *task.Env, spec RepoSpec, group int, kind string, opts RunOptions, server, source, primaryServer, key string) groupOutcome {
	out := groupOutcome{server: server, source: source}
	st, err := t.Peers.Status(ctx, server, StatusRequest{Key: key})
	base := key
	// A step that runs again finds the job of its earlier attempt under the same key. The earlier attempt of a step that was recorded ended with its result in the
	// run and the step never repeats; a failed job here is therefore the leftover of an attempt that was cut (the task lease was lost and the step cancelled
	// the job, or the process went), and taking it over would put its "context canceled" or "unexpected EOF" into the run as the failure of this attempt.
	// The attempt starts again under a key of its own. The keys of the retries are numbered (key-r1, key-r2, ...) and looked at in order, so that a step that is
	// run again while a retry is still running finds that retry and follows it, instead of starting a second job for the same group and repository (a time in
	// the key would be a new key after every crash).
	for n := 1; err == nil && st.State == JobFailed && n <= maxJobRetries; n++ {
		key = fmt.Sprintf("%s-r%d", base, n)
		st, err = t.Peers.Status(ctx, server, StatusRequest{Key: key})
	}
	if err == nil && st.State == JobUnknown {
		opts = t.withServerRate(ctx, server, opts)
		st, err = t.Peers.Start(ctx, server, RunRequest{Key: key, Repo: spec, Group: group, Kind: kind, Source: source, PrimaryServer: primaryServer, RunOptions: opts})
	}
	for {
		if err != nil {
			if ctx.Err() != nil {
				t.cancelJob(server, key)
				out.err = ctx.Err()
				return out
			}
			out.err = fmt.Errorf("asking %s: %w", server, err)
			return out
		}
		switch st.State {
		case JobDone:
			if st.Record == nil {
				out.err = errors.New("the server reported a finished backup with no record")
			}
			out.status = st
			return out
		case JobFailed:
			out.status, out.code, out.err = st, st.Code, errors.New(st.Error)
			return out
		case JobUnknown:
			out.err = fmt.Errorf("%s lost the backup job (the server restarted?)", server)
			return out
		}
		_ = env.SetDetail(ctx, fmt.Sprintf("group %d on %s: %s, %d files, %d bytes", group, server, st.Phase, st.Files, st.Bytes))
		select {
		case <-ctx.Done():
			t.cancelJob(server, key)
			out.err = ctx.Err()
			return out
		case <-time.After(t.pollEvery()):
		}
		st, err = t.Peers.Status(ctx, server, StatusRequest{Key: key})
	}
}

func (t *Tasks) cancelJob(server, key string) {
	cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, _ = t.Peers.Status(cctx, server, StatusRequest{Key: key, Cancel: true})
}

func (t *Tasks) finishRunStep(ctx context.Context, env *task.Env) error {
	if err := checkHeld(ctx); err != nil {
		return err
	}
	var in RunInput
	if err := decode(env, &in); err != nil {
		return err
	}
	// what a failed group left behind goes before the run is closed; this run is the only writer of backups (the subject cluster/backup), and a backup younger than SweepAge is left
	var swept []engine.Swept
	var sweepErr string
	if _, spec, lerr := t.loadRepository(ctx, in.RepositoryID); lerr == nil {
		swept, sweepErr = t.sweep(ctx, spec)
	}
	var state string
	var bad []string
	err := t.Sys(ctx, func(c *pgx.Conn) error {
		run, err := catalog.RunOfTask(ctx, c, env.Task.ID)
		if err != nil {
			return err
		}
		groups, err := catalog.RunGroups(ctx, c, run.ID)
		if err != nil {
			return err
		}
		ok := 0
		docs := map[string]groupDoc{}
		for _, g := range in.Groups {
			var d groupDoc
			if raw, has := groups[g]; has {
				_ = json.Unmarshal(raw, &d)
			}
			docs[fmt.Sprint(g)] = d
			if d.State == "complete" {
				ok++
			} else {
				bad = append(bad, fmt.Sprintf("group %d: %s", g, firstNonEmpty(d.Error, "no backup was taken")))
			}
		}
		switch {
		case ok == len(in.Groups):
			state = "complete"
		case ok == 0:
			state = "failed"
		default:
			state = "partial"
		}
		totals := map[string]any{"groups": docs, "complete": ok, "failed": len(in.Groups) - ok}
		if len(swept) > 0 {
			totals["swept"] = swept
		}
		if sweepErr != "" {
			totals["sweepError"] = sweepErr
		}
		return catalog.FinishRun(ctx, c, run.ID, state, totals)
	})
	if err != nil {
		return fmt.Errorf("finishing the run: %w", err)
	}
	if state != "complete" {
		return fail("run_"+state, "the backup run is %s: %s", state, strings.Join(bad, "; "))
	}
	// A run whose restore point after it was not taken ends with a warning (issue 69): the detail of the task is what the operator reads.
	var after pointDoc
	if perr := t.Sys(ctx, func(c *pgx.Conn) error {
		run, err := catalog.RunOfTask(ctx, c, env.Task.ID)
		if err != nil {
			return err
		}
		raw, err := catalog.RunSection(ctx, c, run.ID, sectionPointAfter)
		if err != nil || len(raw) == 0 {
			after = pointDoc{State: "failed", Note: "the step of the restore point did not record a point"}
			return nil
		}
		_ = json.Unmarshal(raw, &after)
		return nil
	}); perr == nil {
		if w := notBaseWarning(after); w != "" {
			_ = env.SetDetail(ctx, w)
		}
	}
	return nil
}

// runOnFail ends a run that a task left open (a cancel, or a failure of a step that was not the last).
func (t *Tasks) runOnFail(ctx context.Context, tk task.Task) {
	var swept []engine.Swept
	var in RunInput
	if json.Unmarshal(tk.Input, &in) == nil {
		if _, spec, err := t.loadRepository(ctx, in.RepositoryID); err == nil {
			swept, _ = t.sweep(ctx, spec)
		}
	}
	_ = t.Sys(ctx, func(c *pgx.Conn) error {
		run, err := catalog.RunOfTask(ctx, c, tk.ID)
		if err != nil || run.State != "running" {
			return nil
		}
		state := "failed"
		if tk.Error != nil && tk.Error.Code == task.CodeCanceled {
			state = "canceled"
		}
		groups, _ := catalog.RunGroups(ctx, c, run.ID)
		done := 0
		for _, raw := range groups {
			var d groupDoc
			if json.Unmarshal(raw, &d) == nil && d.State == "complete" {
				done++
			}
		}
		if done > 0 && state == "failed" {
			state = "partial"
		}
		totals := map[string]any{"complete": done, "groupsRecorded": len(groups)}
		if len(swept) > 0 {
			totals["swept"] = swept
		}
		return catalog.FinishRun(ctx, c, run.ID, state, totals)
	})
}

// ---------------------------------------------------------------- backup.verify

// VerifyInput is the input of backup.verify.
type VerifyInput struct {
	BackupID int64 `json:"backupId"`
	Level    int   `json:"level"`
}

func (t *Tasks) verifyDefinition() task.Definition {
	return task.Definition{Kind: KindVerify, Steps: []task.Step{{Name: "Verify the backup", Interruptible: true, Run: t.verifyStep}}, OnFail: t.verifyOnFail}
}

func (t *Tasks) verifyStep(ctx context.Context, env *task.Env) error {
	if err := checkHeld(ctx); err != nil {
		return err
	}
	var in VerifyInput
	if err := decode(env, &in); err != nil {
		return err
	}
	if in.Level < int(engine.VerifyRepository) || in.Level > int(engine.VerifyCombined) {
		return fail("bad_input", "the level of a verification is 1, 2 or 3")
	}
	var b catalog.Backup
	var spec RepoSpec
	var lin catalog.Lineage
	err := t.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		if b, err = catalog.GetBackup(ctx, c, in.BackupID); err != nil {
			return err
		}
		lineages, err := catalog.ListLineages(ctx, c)
		if err != nil {
			return err
		}
		found := false
		for _, l := range lineages {
			if l.ID == b.LineageID {
				lin, found = l, true
			}
		}
		if !found {
			return catalog.ErrNotFound
		}
		row, err := catalog.GetRepository(ctx, c, lin.RepositoryID)
		if err != nil {
			return err
		}
		if spec, err = SpecOf(row, t.ClusterID()); err != nil {
			return err
		}
		return catalog.SetBackupState(ctx, c, b.ID, "verifying")
	})
	if errors.Is(err, catalog.ErrNotFound) {
		return fail("not_found", "the backup %d does not exist", in.BackupID)
	}
	if err != nil {
		return err
	}
	res, verr := t.Engine.Verify(t.withLimits(ctx), engine.Lineage{Repository: t.local(spec), GroupID: lin.GroupID, SystemIdentifier: lin.SystemIdentifier},
		engine.BackupRef{Lineage: engine.Lineage{Repository: t.local(spec), GroupID: lin.GroupID, SystemIdentifier: lin.SystemIdentifier}, Label: b.Label}, engine.VerifyLevel(in.Level))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if verr != nil {
		res = engine.VerifyResult{Level: engine.VerifyLevel(in.Level), Failure: verr.Error(), Steps: []engine.VerifyStep{{Name: "verification", Detail: verr.Error()}}}
	}
	err = t.Sys(ctx, func(c *pgx.Conn) error {
		return catalog.RecordVerification(ctx, c, b.ID, in.Level, verr == nil && res.OK, res, env.Task.CreatedBy)
	})
	if err != nil {
		return fmt.Errorf("recording the verification: %w", err)
	}
	if verr != nil || !res.OK {
		return fail("verify_failed", "the verification of %s failed: %s", b.Label, firstNonEmpty(res.Failure, fmt.Sprint(verr)))
	}
	_ = env.SetDetail(ctx, "verified: "+res.Proves)
	return nil
}

// verifyOnFail puts a backup that a cancelled or crashed verification left in "verifying" back to "complete".
func (t *Tasks) verifyOnFail(ctx context.Context, tk task.Task) {
	var in VerifyInput
	if json.Unmarshal(tk.Input, &in) != nil {
		return
	}
	_ = t.Sys(ctx, func(c *pgx.Conn) error {
		b, err := catalog.GetBackup(ctx, c, in.BackupID)
		if err != nil || b.State != "verifying" {
			return nil
		}
		return catalog.SetBackupState(ctx, c, b.ID, "complete")
	})
}
