// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/metrics"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorepoint"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/switcher"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/tablerestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/walallowance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// backupParts are the pieces of the backup tasks of one server (internal/backup/jobs): the worker that does what a task asks of this server, the tasks and the start of
// them, which only the manager leader uses.
type backupParts struct {
	worker     *jobs.Worker
	dispatcher *jobs.Dispatcher
	// switcher is the part of this server in the switch-on; it also stages an instance that is made after the switch-on (design 9.3).
	switcher *switcher.Switcher
	tasks    *jobs.Tasks
	// credsReconcile brings the servers level with the records of the shared credential store (set when the store is up); the joiner gets its secrets through it.
	credsReconcile func(ctx context.Context) error
	starter        *jobs.Starter
	topology       jobs.Topology
	// service is the service of the operations; the schedules start their tasks through it.
	service *service.Service
	// pusher sends the settings of the archive to the servers.
	pusher *jobs.SettingsPusher

	mu sync.Mutex
	bg context.Context
}

// newBackupParts makes the pieces. eng is the engine of this server; the data directory and the PostgreSQL programs are those of this server.
func newBackupParts(svc *cluster.Service, node *setup.Manager, opsSvc *ops.Ops, eng *native.Engine, serverHost, dataDir, binDir string, log *slog.Logger) *backupParts {
	p := &backupParts{}
	clusterID := func() string { return node.Snapshot().ClusterID }
	sys := func(ctx context.Context, f func(c *pgx.Conn) error) error {
		c, err := svc.SystemConn(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
		return f(c)
	}
	p.worker = &jobs.Worker{Self: serverHost, Engine: eng, Instances: backupInstances{svc: svc, binDir: binDir}, DataDir: dataDir, Log: log.With("component", "backup-worker"),
		BG: p.background}
	topo := backupTopology{sys: sys}
	p.topology = topo
	p.dispatcher = &jobs.Dispatcher{Self: serverHost, Worker: p.worker, Topology: topo}
	p.tasks = &jobs.Tasks{Sys: sys, Peers: p.dispatcher, Engine: eng, ClusterID: clusterID, DataDir: dataDir}
	p.tasks.Points = restorepoint.Deps{Sys: sys, SysConnect: svc.SystemConn, ClusterID: clusterID,
		MapSession: func(ctx context.Context) (*pgx.Conn, error) { return mapSession(ctx, svc) },
		Store: func(ctx context.Context, id int64) (repo.Store, error) {
			var spec jobs.RepoSpec
			if err := sys(ctx, func(c *pgx.Conn) error {
				row, err := catalog.GetRepository(ctx, c, id)
				if err != nil {
					return err
				}
				spec, err = jobs.SpecOf(row, clusterID())
				return err
			}); err != nil {
				return nil, err
			}
			return eng.OpenStore(spec.Repository(filepath.Clean(dataDir), []string{filepath.Join(dataDir, "instances")}))
		},
		Groups: func(ctx context.Context) ([]int, error) {
			primaries, err := topo.Primaries(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]int, 0, len(primaries))
			for g := range primaries {
				out = append(out, g)
			}
			sort.Ints(out)
			return out, nil
		}}
	p.starter = &jobs.Starter{Engine: opsSvc.Engine, BG: p.background, Log: log.With("component", "backup-tasks")}
	p.switcher = &switcher.Switcher{Host: serverHost, Helper: eng.Helper(), DataDir: dataDir, S: switchServer{Manager: svc.Manager(), svc: svc}, Pending: pendingSettings(svc),
		SharedWAL: sharedWAL(svc), WalSpace: walSpace(serverHost, opsSvc), Log: log.With("component", "backup"),
		Busy: func(id int) bool {
			_, restoring := svc.Manager().Restoring(id)
			return restoring || svc.Manager().UnderMove(id)
		}}
	p.worker.Switch = p.switcher
	p.tasks.Restorer = &tablerestore.Runner{Eng: eng, BinDir: binDir, ScratchRoot: filepath.Join(dataDir, "restore-scratch")}
	p.tasks.RoleConn = restoreRoleConn(opsSvc)
	p.tasks.CancelRunning = cancelBackupTasks(opsSvc.Engine)
	p.tasks.Alerts = sysAlerts{sys: sys}
	return p
}

// settingsPusher sends the settings of the archive that the helper reads (compression, its level, the deadline, the push parallelism and the floor of free room) to the
// servers: every server gets the file of the cluster with its own overrides over it, and each server lays it over the state file of its instances. A change sends it at once; a
// server that cannot be reached, or that joined since, gets it at a later tick of the leader. Nothing happens while backup is off.
func (p *backupParts) settingsPusher(dataDir string, log *slog.Logger) *jobs.SettingsPusher {
	return &jobs.SettingsPusher{Peers: p.dispatcher, DataDir: dataDir, Log: log.With("component", "backup-settings"),
		Load: func(ctx context.Context) (on bool, st settings.Settings, over map[string]settings.ServerOverride, err error) {
			err = p.tasks.Sys(ctx, func(c *pgx.Conn) error {
				var e error
				if on, e = catalog.Enabled(ctx, c); e != nil || !on {
					return e
				}
				if st, e = catalog.LoadSettings(ctx, c); e != nil {
					return e
				}
				over, e = catalog.LoadServerOverrides(ctx, c)
				return e
			})
			return on, st, over, err
		}}
}

// writeMetrics writes the series of backup and restore (design 23) for the scrape of this server; nothing while the feature is off, and nothing when the system database
// cannot be read (a scrape never waits for it for long).
func (p *backupParts) writeMetrics(w io.Writer, svc *cluster.Service, dataDir, server string) {
	ctx, cancel := context.WithTimeout(p.background(), 5*time.Second)
	defer cancel()
	c, err := svc.SystemConn(ctx)
	if err != nil {
		return
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	_ = metrics.Write(ctx, w, c, filepath.Join(dataDir, "restore-scratch"), server, time.Now())
}

// background is the context of the jobs and the runs; setBackground gives it when kingresd has made it.
func (p *backupParts) background() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bg == nil {
		return context.Background()
	}
	return p.bg
}

func (p *backupParts) setBackground(ctx context.Context) {
	p.mu.Lock()
	p.bg = ctx
	p.mu.Unlock()
}

// connect gives the dispatcher the client of the internal API.
func (p *backupParts) connect(call jobs.Caller) { p.dispatcher.Call = call }

// register answers the internal calls of the backup tasks on this server.
func (p *backupParts) register(calls *callTable) {
	for _, key := range jobs.Calls {
		calls.Register(key, func(ctx context.Context, _ string, body []byte) (any, error) {
			return p.worker.HandleCall(ctx, key, body)
		})
	}
}

// backupTopology reads the servers and the primaries of the groups from the catalogue of the cluster.
type backupTopology struct {
	sys func(ctx context.Context, f func(c *pgx.Conn) error) error
}

func (t backupTopology) Servers(ctx context.Context) ([]string, error) {
	var out []string
	err := t.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT DISTINCT host FROM kingres.node WHERE is_active ORDER BY host`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}

func (t backupTopology) Primaries(ctx context.Context) (map[int]string, error) {
	out := map[int]string{}
	err := t.sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT group_id, host FROM kingres.node WHERE role = 'primary' AND is_active`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g int
			var h string
			if err := rows.Scan(&g, &h); err != nil {
				return err
			}
			out[g] = h
		}
		return rows.Err()
	})
	return out, err
}

// PrimaryNode reads the active primary node of a group and says where its instance lives on its server: the port is the one in the catalogue, and the instance directory is the
// first one of the server (cluster.NodeID) when the node is the oldest active node on its host (the instance that the server was made with), and the directory of the group
// (instance.StandbyDirID) otherwise (a standby that became the primary keeps its directory).
func (t backupTopology) PrimaryNode(ctx context.Context, group int) (jobs.Node, error) {
	var n jobs.Node
	err := t.sys(ctx, func(c *pgx.Conn) error {
		var home bool
		if err := c.QueryRow(ctx, `SELECT n.port, n.node_id = (SELECT min(m.node_id) FROM kingres.node m WHERE m.host = n.host AND m.is_active)
			FROM kingres.node n WHERE n.group_id = $1 AND n.role = 'primary' AND n.is_active`, group).Scan(&n.Port, &home); err != nil {
			return err
		}
		n.ID = instance.StandbyDirID(int32(group)) //nolint:gosec // a shard group number is small
		if home {
			n.ID = cluster.NodeID
		}
		return nil
	})
	return n, err
}

var _ jobs.NodeTopology = backupTopology{}

// backupInstances finds the primary of a group among the instances of this server.
type backupInstances struct {
	svc    *cluster.Service
	binDir string
}

func (b backupInstances) PrimaryOf(ctx context.Context, group int) (jobs.Primary, error) {
	li, ok := b.svc.PrimaryOf(int32(group))   //nolint:gosec // a shard group number is small
	if !ok || li.Role.Group != int32(group) { //nolint:gosec // as above
		return jobs.Primary{}, jobs.ErrNoPrimaryHere
	}
	acc, err := b.svc.BackupAccessOf(li.ID)
	if err != nil {
		return jobs.Primary{}, err
	}
	c, err := b.svc.InstanceConn(ctx, li.ID, "postgres")
	if err != nil {
		return jobs.Primary{}, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var sid string
	if err := c.QueryRow(ctx, `SELECT system_identifier::text FROM pg_control_system()`).Scan(&sid); err != nil {
		return jobs.Primary{}, err
	}
	return jobs.Primary{SystemIdentifier: sid, Ref: engine.InstanceRef{ID: li.ID, Role: "primary", BinDir: b.binDir, Host: acc.Socket, Port: acc.Port, User: instance.ServiceRole,
		Password: engine.Secret(acc.Password)}}, nil
}

// definitions are the task definitions that the engine registers.
func (p *backupParts) definitions() []task.Definition { return p.tasks.Definitions() }

// startScheduler runs the tick that starts the scheduled runs, expiries and restore points (design 11.1), on the manager leader only.
func (p *backupParts) startScheduler(ctx context.Context, wg *sync.WaitGroup, isLeader func(ctx context.Context) bool, log *slog.Logger) {
	t := &schedule.Ticker{Sys: p.tasks.Sys, Starter: service.ScheduleStarter{S: p.service}, IsLeader: isLeader, Every: time.Minute, Log: log.With("component", "backup-schedule"), Alerts: sysAlerts{sys: p.tasks.Sys}}
	if p.pusher != nil {
		t.Sync = p.pusher.Sync
	}
	wg.Add(1)
	go func() { defer wg.Done(); t.Run(ctx) }()
}

// startResumer runs the resumer of the tasks that the poll loop took over, on the manager leader only.
func (p *backupParts) startResumer(ctx context.Context, wg *sync.WaitGroup, isLeader func(ctx context.Context) bool) {
	r := &jobs.Resumer{Starter: p.starter, IsLeader: isLeader, Every: 30 * time.Second}
	wg.Add(1)
	go func() { defer wg.Done(); r.Run(ctx) }()
}

// mapSession opens the session of a restore point: a connection of the service role to the system database of the map group primary (the one database that every sharded cluster has the sharding extension in; the database postgres has none, and the restore point of the upgrade, phase 19, is taken here too), with the schema of the sharding
// extension checked (K29: the schema kingres of a database can be a tenant's until it is proved the extension's). A cluster without the extension has no coordinated
// point to take.
func mapSession(ctx context.Context, svc *cluster.Service) (*pgx.Conn, error) {
	c, err := svc.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return nil, err
	}
	info, err := extguard.Verify(ctx, c, extguard.Shard)
	if err != nil {
		_ = c.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	if !info.Present {
		_ = c.Close(context.WithoutCancel(ctx))
		return nil, restorepoint.ErrNoSharding
	}
	return c, nil
}

// restoreRoleConn opens the session in which a table or a database restore loads its object: the signed-in database role of the person who asked, in the database that is
// restored into. A role with the SUPERUSER, REPLICATION or BYPASSRLS attribute, or with access to the files, programs or logs of the server, is refused, as it is for the
// import of a database (design 15.1): the restore never uses more right than an ordinary role has.
func restoreRoleConn(o *ops.Ops) jobs.RoleConnector {
	return func(ctx context.Context, database, role string) (*pgx.Conn, error) {
		if o.Roles == nil {
			return nil, errors.New("this server cannot act as the signed-in database role")
		}
		c, err := o.ConnectClient(ctx, database, role)
		if err != nil {
			return nil, fmt.Errorf("connecting as the role %s to the database %s: %w", role, database, err)
		}
		var bad bool
		if err := c.QueryRow(ctx, cluster.DangerousActorSQL, cluster.DangerousPredefinedRoles, nil).Scan(&bad); err != nil {
			_ = c.Close(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("checking the role %s: %w", role, err)
		}
		if bad {
			_ = c.Close(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("the role %s has the SUPERUSER, REPLICATION or BYPASSRLS attribute or reaches the files or programs of the server: a restore is loaded by an ordinary role", role)
		}
		if _, err := c.Exec(ctx, "SET search_path = pg_catalog"); err != nil {
			_ = c.Close(context.WithoutCancel(ctx))
			return nil, err
		}
		return c, nil
	}
}

// walAllowance is the term of backup in the size of the WAL device (design 9.4a, rule 1): archive.walAllowanceSegments for each instance while backup is on, nothing while it
// is off or when the settings cannot be read now (the size check then runs without it, as it did before the feature existed).
func (p *backupParts) walAllowance(ctx context.Context) walcheck.AllowanceFunc {
	var segments int
	var on bool
	if err := p.tasks.Sys(ctx, func(c *pgx.Conn) error {
		var e error
		if on, e = catalog.Enabled(ctx, c); e != nil || !on {
			return e
		}
		st, e := catalog.LoadSettings(ctx, c)
		segments = st.Archive.WalAllowanceSegment
		return e
	}); err != nil {
		return nil
	}
	return walallowance.Func(on, segments)
}

// continueRestore goes on with the part of a cluster restore in which the system database is stopped, from the journal of this server, when kingresd was started again in the
// middle of it (design 13.3). The task engine cannot: its store is one of the stopped instances. It tries again every ten seconds while the part is unfinished and ends when
// there is nothing to go on with.
func (p *backupParts) continueRestore(ctx context.Context, wg *sync.WaitGroup, log *slog.Logger) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			ran, err := p.tasks.ContinueWindow(jobs.WithHeld(ctx))
			if err == nil {
				if ran {
					log.Info("a restore was continued from its journal, or ended because it was rolled back")
				}
				return
			}
			// another server ends a restore that was rolled back: this one asks again, in silence, in case it becomes the leader
			if !errors.Is(err, jobs.ErrEndsOnTheLeader) {
				log.Error("continuing a cluster restore from its journal", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
		}
	}()
}

// leaderTerm is the term of this server as the manager leader, from the scheduler that is wired later (false while there is none).
func leaderTerm(o *ops.Ops) func() (int64, bool) {
	return func() (int64, bool) {
		if o == nil || o.LedgerTerm == nil {
			return 0, false
		}
		t, ok := o.LedgerTerm()
		return int64(t), ok
	}
}

// secretServers reads which servers hold the active generation of a secret of the shared credential store, for the task backup.repository.credentials.
func secretServers(c *credsvc.Service) jobs.SecretServers {
	return func(ctx context.Context, id string) ([]jobs.CredentialServer, error) {
		v, err := c.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		out := make([]jobs.CredentialServer, 0, len(v.Servers))
		for _, s := range v.Servers {
			out = append(out, jobs.CredentialServer{ServerID: s.ServerID, State: s.State, Generation: s.ActiveGen})
		}
		return out, nil
	}
}
