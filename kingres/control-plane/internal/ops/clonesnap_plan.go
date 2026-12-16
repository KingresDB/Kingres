// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/storageprobe"
)

// The plan of a clone (phase 23, design sections 16 and 17): each server builds the storage report of the instances it runs, the leader asks every server for it and
// makes the plan from the answers (clonesnap.BuildPlan). The plan is the one operation of the phase that is a GET with a side effect (the probe), so it is limited.

// The limits of the plan (16.4).
const (
	// ClonePlanInterval is the least time between two plans of one database (429 rate_limited under it).
	ClonePlanInterval = 10 * time.Second
	// storageReportBudget bounds the probes of one report: a call between servers has 30 seconds, and a probe that has no time left leaves the speed unmeasured.
	storageReportBudget = 20 * time.Second
)

// StorageReporter is the part of the fanout that asks another server for its storage report (membership.Manager implements it, the internal call POST /storage/report).
type StorageReporter interface {
	StorageReport(ctx context.Context, server, database string) ([]clonesnap.InstanceStorage, error)
}

// clonePlanLimiter remembers when each database was last planned.
type clonePlanLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// allow says whether db may be planned now; when not, wait is the time to wait.
func (l *clonePlanLimiter) allow(db string, now time.Time) (ok bool, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t, seen := l.last[db]; seen && now.Sub(t) < ClonePlanInterval {
		return false, ClonePlanInterval - now.Sub(t)
	}
	if l.last == nil {
		l.last = map[string]time.Time{}
	}
	for k, t := range l.last {
		if now.Sub(t) >= ClonePlanInterval {
			delete(l.last, k)
		}
	}
	l.last[db] = now
	return true, 0
}

// ClonePlanRequest is what getDatabaseClonePlan asks.
type ClonePlanRequest struct {
	Database string
	// Mode is "data" or "structure" (empty: data). From is the id of a snapshot (empty: the live database). Strategy is "auto", "fileCopy" or "walLog" (empty: auto).
	Mode     string
	From     string
	Strategy string
	// skipLimit leaves out the limit of one plan in ten seconds: the request of a clone makes its own plan right after the administrator made one to confirm.
	skipLimit bool
	// snapshot says that the plan is for a snapshot (createDatabaseSnapshot): the switch that decides is databaseSnapshots.enabled and not clone.enabled.
	snapshot bool
}

// DatabaseClonePlan is getDatabaseClonePlan, made by the leader: the settings, the rate limit, the storage report of every server and the plan.
func (o *Ops) DatabaseClonePlan(ctx context.Context, req ClonePlanRequest) (clonesnap.Plan, error) {
	if req.Mode == "" {
		req.Mode = clonesnap.ModeData
	}
	if req.Strategy == "" {
		req.Strategy = "auto"
	}
	var bad []problem.FieldError
	if req.Mode != clonesnap.ModeData && req.Mode != clonesnap.ModeStructure {
		bad = append(bad, field("mode", "must be data or structure", "invalid"))
	}
	if req.Strategy != "auto" && req.Strategy != clonesnap.StrategyFileCopy && req.Strategy != clonesnap.StrategyWalLog {
		bad = append(bad, field("strategy", "must be auto, fileCopy or walLog", "invalid"))
	}
	if len(bad) > 0 {
		return clonesnap.Plan{}, problem.Validation("The request is invalid.", bad...)
	}
	s, err := o.CloneSnapshotSettings(ctx)
	if err != nil {
		return clonesnap.Plan{}, err
	}
	if req.snapshot && !s.DatabaseSnapshots.Enabled {
		return clonesnap.Plan{}, problem.New(problem.CloneSnapshotDisabled, "Snapshots of databases are turned off. An administrator turns them on in the settings of clone and snapshot (databaseSnapshots.enabled).")
	}
	if !req.snapshot && !s.Clone.Enabled {
		return clonesnap.Plan{}, problem.New(problem.CloneSnapshotDisabled, "Clone is turned off. An administrator turns it on in the settings of clone and snapshot (clone.enabled).")
	}
	names, err := o.databaseNames(ctx)
	if err != nil {
		return clonesnap.Plan{}, err
	}
	found := false
	for _, n := range names {
		found = found || n == req.Database
	}
	if !found {
		return clonesnap.Plan{}, problem.New(problem.NotFound, "The database does not exist.")
	}
	if protectedDB[req.Database] {
		return clonesnap.Plan{}, problem.New(problem.Unprocessable, "This database is part of the system and cannot be cloned.")
	}
	// A clone from a snapshot (12.5): the copy is of the snapshot's own database, nothing is closed, and the checks of 13.2 that concern the snapshot are refusals of the plan.
	var from *goBackRow
	storageDB := req.Database
	if req.From != "" {
		id, perr := strconv.ParseInt(req.From, 10, 64)
		if perr != nil || id < 1 {
			return clonesnap.Plan{}, problem.New(problem.NotFound, "The snapshot does not exist.")
		}
		row, err := o.goBackRowOf(ctx, req.Database, id)
		if err != nil {
			return clonesnap.Plan{}, err
		}
		from, storageDB = &row, row.Physical
	}
	if ok, wait := o.planLimit.allow(req.Database, time.Now()); !req.skipLimit && !ok {
		secs := int(wait/time.Second) + 1
		return clonesnap.Plan{}, problem.New(problem.RateLimited, fmt.Sprintf("The plan of this database was asked for less than %d seconds ago; the probe writes files on every server.", int(ClonePlanInterval/time.Second))).WithRetryAfter(secs)
	}
	reports, unreachable, mixed := o.collectStorageReports(ctx, storageDB)
	in := clonesnap.PlanInput{Mode: req.Mode, Source: req.Database, From: req.From, Settings: s.Clone, Requested: req.Strategy, Reports: reports, Unreachable: unreachable, Mixed: mixed}
	if from != nil {
		plan := clonesnap.BuildPlan(in)
		plan.Refusals = append(plan.Refusals, o.snapshotCloneRefusals(ctx, *from)...)
		return plan, nil
	}
	if rec, err := o.readClosure(ctx, req.Database); err != nil {
		return clonesnap.Plan{}, err
	} else if rec != nil {
		in.ClosedByTask = rec.Task
	}
	plan := clonesnap.BuildPlan(in)
	// The ledger is refused by the task itself (7.4, N10), after it has closed the source and copied it; the plan says so up front, so that nothing is closed for a clone that cannot end.
	if !req.snapshot {
		if n, refused := liveLedgerRefusal(o.snapshotSettings(ctx, req.Database)); refused {
			plan.Refusals = append(plan.Refusals, n)
		}
	}
	return plan, nil
}

// snapshotCloneRefusals are the refusals of 13.2 that a clone from a snapshot has too (12.5): the snapshot is not ready or not there on every group, the cluster is not as it was
// when the snapshot was taken (the catalog of the clone would name old primaries), and the snapshot has the ledger extension (7.4, C-c). The live database is not looked at:
// it is neither closed nor touched.
func (o *Ops) snapshotCloneRefusals(ctx context.Context, row goBackRow) []clonesnap.Note {
	var out []clonesnap.Note
	net := o.closureNet()
	topo, err := net.Topology(ctx)
	if err != nil {
		return []clonesnap.Note{{Code: string(problem.ServerUnreachable), Detail: "the topology of the cluster could not be read: " + err.Error()}}
	}
	if ok, detail := o.snapshotReadyCheck(ctx, net, topo.groups(), row); !ok {
		out = append(out, clonesnap.Note{Code: checkSnapshotNotReady, Detail: detail})
	}
	if ok, detail := snapshotTopologyCheck(row, topo); !ok {
		out = append(out, clonesnap.Note{Code: checkTopologyChanged, Detail: detail})
	}
	if _, has := row.Settings.Extensions[extguard.Ledger]; has {
		out = append(out, clonesnap.Note{Code: checkLedgerInUse, Detail: "the snapshot has the ledger extension; a clone from it is refused"})
	}
	return out
}

// collectStorageReports asks this server and every other active server, all at once. A server that cannot be asked is returned in the second list (a refusal of the
// plan, never a skip).
func (o *Ops) collectStorageReports(ctx context.Context, db string) (reports []clonesnap.InstanceStorage, unreachable, mixed []string) {
	type answer struct {
		server string
		in     []clonesnap.InstanceStorage
		err    error
	}
	servers := []string{o.ServerHost}
	if o.Fanout != nil {
		others, err := o.Fanout.Others(ctx)
		if err != nil {
			return nil, []string{"(the list of servers)"}, nil
		}
		for _, s := range others {
			servers = append(servers, s.ID)
		}
	}
	out := make(chan answer, len(servers))
	for _, s := range servers {
		go func(server string) {
			a := answer{server: server}
			switch {
			case server == o.ServerHost:
				var r clonesnap.StorageReport
				r, a.err = o.StorageReportLocal(ctx, db)
				a.in = r.Instances
			case o.storageReporter() != nil:
				a.in, a.err = o.storageReporter().StorageReport(ctx, server, db)
			default:
				a.err = fmt.Errorf("this server cannot ask another server")
			}
			out <- a
		}(s)
	}
	for range servers {
		a := <-out
		if a.err != nil {
			if unsupportedCall(a.err) {
				mixed = append(mixed, a.server)
				continue
			}
			unreachable = append(unreachable, a.server)
			continue
		}
		for _, i := range a.in {
			i.ServerID = a.server
			reports = append(reports, i)
		}
	}
	sort.Strings(unreachable)
	sort.Strings(mixed)
	return reports, unreachable, mixed
}

func (o *Ops) storageReporter() StorageReporter {
	if o.storageReporterOverride != nil {
		return o.storageReporterOverride
	}
	r, _ := o.Fanout.(StorageReporter)
	return r
}

// StorageReportLocal is the answer of the internal call POST /storage/report: one entry for each instance this server runs (16.1). An instance that is not running or
// is not complete is an error, because its size cannot be told: the leader then counts the server as one that could not be asked.
func (o *Ops) StorageReportLocal(ctx context.Context, db string) (clonesnap.StorageReport, error) {
	if !dbNameRE.MatchString(db) {
		return clonesnap.StorageReport{}, fmt.Errorf("not a database name")
	}
	if o.storageReportOverride != nil {
		in, err := o.storageReportOverride(ctx, db)
		return clonesnap.StorageReport{Instances: in}, err
	}
	if o.Local == nil || o.Local.Manager() == nil {
		return clonesnap.StorageReport{}, fmt.Errorf("this server has no managed instance")
	}
	m := o.Local.Manager()
	pctx, cancel := context.WithTimeout(ctx, storageReportBudget)
	defer cancel()
	type result struct {
		in  clonesnap.InstanceStorage
		err error
	}
	list := o.Local.LocalInstances()
	res := make([]result, len(list))
	var wg sync.WaitGroup
	for k, li := range list {
		wg.Add(1)
		go func(k int, li instanceView) {
			defer wg.Done()
			res[k].in, res[k].err = o.storageOfInstance(ctx, pctx, m, li, db)
		}(k, instanceView{ID: li.ID, Port: li.Port, Group: int32(li.Role.Group), Standby: li.Role.Role == instance.RoleStandby, Unfinished: li.Unfinished})
	}
	wg.Wait()
	var out clonesnap.StorageReport
	for _, r := range res {
		if r.err != nil {
			return clonesnap.StorageReport{}, r.err
		}
		out.Instances = append(out.Instances, r.in)
	}
	return out, nil
}

// instanceView is the part of a local instance that the report needs.
type instanceView struct {
	ID         int
	Port       int
	Group      int32
	Standby    bool
	Unfinished bool
}

// storageOfInstance reads statfs, the probe and the database of one instance. ctx is the call's; pctx is the budget of the probe.
func (o *Ops) storageOfInstance(ctx, pctx context.Context, m *instance.Manager, li instanceView, db string) (clonesnap.InstanceStorage, error) {
	in := clonesnap.InstanceStorage{ServerID: o.ServerHost, InstanceID: int32(li.ID), GroupID: li.Group, Role: clonesnap.RolePrimary}
	if li.Standby {
		in.Role = clonesnap.RoleStandby
	}
	if li.Unfinished || li.Port == 0 {
		return in, fmt.Errorf("instance %d is not complete", li.ID)
	}
	dir, err := m.DataDir(li.ID)
	if err != nil {
		return in, err
	}
	fs, err := storageprobe.StatFS(dir)
	if err != nil {
		return in, fmt.Errorf("instance %d: %w", li.ID, err)
	}
	in.DataDirTotalBytes, in.DataDirFreeBytes, in.DeviceID, in.FsType = fs.TotalBytes, fs.FreeBytes, fs.Device, fs.Type
	in.WalDeviceID, in.WalDirFreeBytes = fs.Device, fs.FreeBytes
	if wfs, err := storageprobe.StatFS(filepath.Join(dir, "pg_wal")); err == nil {
		in.WalDeviceID, in.WalDirFreeBytes = wfs.Device, wfs.FreeBytes
	}

	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := o.Local.InstanceConn(cctx, li.ID, "postgres")
	if err != nil {
		return in, fmt.Errorf("instance %d: %w", li.ID, err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	facts, err := readDatabaseFacts(cctx, c, db)
	if err != nil {
		return in, fmt.Errorf("instance %d: %w", li.ID, err)
	}
	in.DatabaseBytes, in.FileCopyMethodEffective, in.FileCopyMethodHasClone, in.TablespaceInUse, in.ReplayLagBytes = facts.Bytes, facts.Method, facts.HasClone, facts.Tablespace, facts.ReplayLag
	in.RemoteApply = facts.RemoteApply

	key := probeKey(fs.Device, dir)
	r := o.probeWithin(ctx, pctx, key, func(bctx context.Context) storageprobe.Result {
		return storageprobe.Probe(bctx, dir, storageprobe.SampleBytes(storageprobe.MemoryBytes()))
	})
	in.BlocksShare, in.CopyBytesPerSecond = r.Share, r.CopyBytesPerSecond
	if !r.At.IsZero() {
		at := r.At
		in.ProbedAt = &at
	}
	return in, nil
}

// databaseFacts is what the report reads from an instance of the database db.
type databaseFacts struct {
	Bytes       int64
	Method      string
	HasClone    bool
	Tablespace  bool
	ReplayLag   int64
	RemoteApply []string
}

// readDatabaseFacts reads, in the database postgres of an instance: the size of db (pg_database_size works on a standby too), the value of file_copy_method and whether this
// build offers the value clone (P5), whether db has objects in a tablespace other than the default (16.4) and, on a standby, the WAL it has received and not yet replayed.
func readDatabaseFacts(ctx context.Context, c interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, db string) (databaseFacts, error) {
	var f databaseFacts
	var tablespaces int
	err := c.QueryRow(ctx, `SELECT
		coalesce((SELECT pg_database_size(oid) FROM pg_database WHERE datname = $1), -1),
		coalesce(current_setting('file_copy_method', true), ''),
		coalesce((SELECT 'clone' = ANY(enumvals) FROM pg_settings WHERE name = 'file_copy_method'), false),
		(SELECT count(*) FROM pg_tablespace t, LATERAL pg_tablespace_databases(t.oid) AS d(dboid)
		  WHERE t.spcname NOT IN ('pg_default', 'pg_global') AND d.dboid = (SELECT oid FROM pg_database WHERE datname = $1)),
		CASE WHEN pg_is_in_recovery() THEN coalesce(pg_wal_lsn_diff(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn()), 0)::bigint ELSE 0 END,
		coalesce((SELECT pg_catalog.array_agg(x ORDER BY x) FROM (
			SELECT 'the setting of the instance'::text AS x WHERE pg_catalog.current_setting('synchronous_commit') = 'remote_apply'
			UNION ALL
			SELECT (CASE WHEN s.setdatabase = 0 THEN 'every database' ELSE 'database ' || coalesce(d.datname::text, s.setdatabase::text) END) || (CASE WHEN s.setrole = 0 THEN '' ELSE ', role ' || coalesce(r.rolname::text, s.setrole::text) END)
			  FROM pg_catalog.pg_db_role_setting s LEFT JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase LEFT JOIN pg_catalog.pg_roles r ON r.oid = s.setrole, LATERAL pg_catalog.unnest(s.setconfig) c(cfg)
			 WHERE c.cfg = 'synchronous_commit=remote_apply') q), '{}'::text[])`, db).
		Scan(&f.Bytes, &f.Method, &f.HasClone, &tablespaces, &f.ReplayLag, &f.RemoteApply)
	if err != nil {
		return f, err
	}
	if f.Bytes < 0 {
		return f, fmt.Errorf("the database does not exist here")
	}
	f.Tablespace = tablespaces > 0
	return f, nil
}

// CleanProbeFiles removes the files that a probe left when it was killed, below every instance of this server (kingresd calls it at its start).
func (o *Ops) CleanProbeFiles() int {
	if o.Local == nil || o.Local.Manager() == nil {
		return 0
	}
	n := 0
	for _, li := range o.Local.LocalInstances() {
		if dir, err := o.Local.Manager().DataDir(li.ID); err == nil {
			if _, err := os.Stat(dir); err == nil {
				n += storageprobe.CleanStale(dir)
			}
		}
	}
	return n
}

// DatabaseClonePlanOf is DatabaseClonePlan with the parts of the request as separate arguments (the form the HTTP layer calls).
func (o *Ops) DatabaseClonePlanOf(ctx context.Context, db, mode, from, strategy, purpose string) (clonesnap.Plan, error) {
	return o.DatabaseClonePlan(ctx, ClonePlanRequest{Database: db, Mode: mode, From: from, Strategy: strategy, snapshot: purpose == "snapshot"})
}

// probeKey is what the probes are kept under: the device of the data directory, so that the instances of one server on the same file system (the primary of a
// group and the standby of another) share one probe. The cache runs one probe at a time, so a probe for each instance made the plan of a server wait for two of
// them, 8 seconds each (C03: the plan of a clone took 20 seconds). A directory whose device is not known is its own key.
func probeKey(device, dir string) string {
	if device == "" {
		return dir
	}
	return "device:" + device
}

// liveLedgerRefusal is the refusal of a clone of a database that has the ledger extension (7.4, N10), read from the settings document of the live database
// (snapshotSettings). A document that cannot be read gives no refusal: the task checks again on its private copy.
func liveLedgerRefusal(settingsDoc string) (clonesnap.Note, bool) {
	set, err := settingsOfDoc([]byte(settingsDoc))
	if err != nil {
		return clonesnap.Note{}, false
	}
	if _, has := set.Extensions[extguard.Ledger]; !has {
		return clonesnap.Note{}, false
	}
	return clonesnap.Note{Code: checkLedgerInUse, Detail: "the database has the ledger extension; a clone of it is refused"}, true
}

// probeDetachedLimit bounds a probe that runs past the budget of the plan that started it: the measurement itself stops after its own sample budget, this is the outer bound.
const probeDetachedLimit = 60 * time.Second

// probeWithin returns the probe of key, waiting for it only as long as pctx (the budget of the report) allows. A probe that the budget cuts off is not abandoned and not
// forgotten: it goes on under its own limit, detached from the plan, and its result is kept for the next plan (a plan that is always asked inside the budget of a slow disk used to
// measure, forget and measure again for ever, so the speed was never known). The answer of a plan that ran out of time is an unmeasured result.
func (o *Ops) probeWithin(ctx, pctx context.Context, key string, run func(context.Context) storageprobe.Result) storageprobe.Result {
	done := make(chan storageprobe.Result, 1)
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeDetachedLimit)
	go func() {
		defer cancel()
		r, _ := o.probes.Get(key, func() storageprobe.Result {
			res := run(bctx)
			if bctx.Err() != nil {
				// the outer bound passed: what it measured is not whole
				res.CopyBytesPerSecond = 0
			}
			return res
		})
		if bctx.Err() != nil {
			o.probes.Forget(key)
		}
		done <- r
	}()
	select {
	case r := <-done:
		return r
	case <-pctx.Done():
		select {
		case r := <-done:
			return r
		default:
			return storageprobe.Result{Share: clonesnap.ShareUnknown}
		}
	}
}
