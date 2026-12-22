// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/audit"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdckeeper"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcruntime"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsettings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/hostfacts"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store/pgstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// cdcSecretSweepAge is how long a secret of a source stays on the list before the sweep removes it when no row names it: longer than any write of a login takes (the same
// reasoning as liveSecretSweepAge).
const cdcSecretSweepAge = 20 * time.Minute

// wireCdcSecrets puts the sources of mirrors (phase 25) on the shared credential store (rule C12, design F4): the owner of the kind cdc-source is registered with the store and the
// kind is opened. A process that runs no store (nil o.Creds) leaves the kind closed, so no source can be saved there. It returns the records of the feature.
func wireCdcSecrets(o *ops.Ops) cdcstore.Records {
	records := cdcstore.Records{Run: o.SystemTx}
	if o.Creds == nil || o.CredOwners == nil {
		return records
	}
	o.CredOwners.Register(cdcsource.OwnerKind, cdcsource.OwnerProvider{Records: records})
	secretstore.SetKindAvailable(secretstore.KindCDCSource, true)
	return records
}

// sweepCdcSecrets removes the secrets that were put on the list and that no source names (the keeper's pass calls it); what cannot be removed stays for the next pass.
func sweepCdcSecrets(ctx context.Context, o *ops.Ops, records cdcstore.Records, log *slog.Logger) {
	if o.Creds == nil {
		return
	}
	removed, failed, err := cdcsource.Sweep(ctx, cdcsource.Pending{Records: records}, cdcSecretSweepAge, func(ctx context.Context, id string) error {
		if _, err := o.Creds.Delete(ctx, "system", id); err != nil && !errors.Is(err, credsvc.ErrNotFound) && !errors.Is(err, credsvc.ErrDeleted) {
			return err
		}
		return nil
	})
	if err != nil {
		log.Warn("the sweep of the secrets of the sources failed", "error", err)
		return
	}
	if removed > 0 || len(failed) > 0 {
		log.Info("the sweep of the secrets of the sources", "removed", removed, "left", len(failed))
	}
}

// cdcKeeperEvery is the period of the keeper pass of the mirrors. The design names 5 s; the pass reads the catalog of every node for every mirror, so this first
// increment takes 10 s (a pass that finds nothing changed does one read per node and mirror).
const cdcKeeperEvery = 10 * time.Second

// wireCdc connects the mirrors (phase 25) to the manager leader: the driver of the task kinds, the runtime that the handlers call, the keeper job (guard audit and repair,
// the alerts, the audit events, the metrics), the sweep of the pending secrets, and the hook that makes the guard on the target of a bucket move before the move starts.
// Parts that need the runner (the source, the snapshot, the stream) are not wired here: their task kinds answer runner_unavailable.
func wireCdc(sched *scheduler.Scheduler, o *ops.Ops, sys func(ctx context.Context, f func(c *pgx.Conn) error) error, pg *pgstore.Store, records cdcstore.Records, stateDir string, container bool, clusterID func() string, log *slog.Logger) (*cdcruntime.Runtime, error) {
	// Cluster-unique names at the source (ADR 0086, decision 8): the boundary is read once from kingres_cp.cdc_naming and kept when it is read.
	var firstUnique atomic.Int64
	cdcnative.SetNaming(clusterID, func() (int64, bool) {
		if v := firstUnique.Load(); v > 0 {
			return v, true
		}
		var v int64
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := sys(ctx, func(c *pgx.Conn) error {
			return c.QueryRow(ctx, `SELECT first_unique_mirror_id FROM kingres_cp.cdc_naming`).Scan(&v)
		}); err != nil || v <= 0 {
			return 0, false
		}
		firstUnique.Store(v)
		return v, true
	})
	nodes := &cdcNodes{topology: cachedTopology(pg.ReplicationTopology, 5*time.Second), dial: pg.ConnectGroupPrimary,
		service: func(ctx context.Context, db string) (*pgx.Conn, error) { return o.Service.ServiceConn(ctx, db) }}
	auditFn := func(ctx context.Context, action string, details map[string]any) {
		if o.Audit != nil {
			o.Audit(ctx, audit.Event{Actor: "system", Source: "system", Action: action, ResourceType: "cdc", ResourceID: "keeper", Outcome: audit.OutcomeSuccess, Details: details})
		}
	}
	driver := &cdcruntime.Driver{Records: records, Nodes: nodes, ServiceRole: instance.ServiceRole, Audit: auditFn}
	driver.Run = records
	driver.Cut = records
	driver.Target = func(ctx context.Context, db string) (*pgx.Conn, error) { return o.Service.ServiceConn(ctx, db) }
	driver.Settings = func(ctx context.Context) (cdcsettings.Settings, error) {
		var s cdcsettings.Settings
		err := sys(ctx, func(c *pgx.Conn) error {
			var e error
			s, e = cdcsettings.Load(ctx, c)
			return e
		})
		return s, err
	}
	o.CdcDriver = driver
	// On Kubernetes with KINGRES_CDC_SOCKET set the runner is the sidecar of the pod: its report replaces the package files (ADR 0086).
	sidecar := container && os.Getenv("KINGRES_CDC_SOCKET") != ""
	o.CdcSidecar, o.CdcVersion = sidecar, version
	cdcCapabilityHook(o)
	if o.CdcCapability == nil {
		o.CdcCapability = o.CdcCapabilityFromPackages
		if sidecar {
			o.CdcCapability = o.CdcCapabilityFromSidecars
		}
	}
	setting := func(ctx context.Context) (map[string]any, error) {
		cs, err := pg.ClusterSettings(ctx)
		return cs.Cdc, err
	}
	var supervisor *cdcrun.Supervisor
	runMetrics := &cdcrun.Metrics{}
	runtime := &cdcruntime.Runtime{Records: records, StartFn: o.StartTask, Container: container, Sidecar: sidecar}
	runtime.CheckStartFn = driver.CheckStart
	runtime.Capability = func(ctx context.Context) ([]string, error) { no, _, err := o.CdcCapability(ctx); return no, err }
	if o.Creds != nil {
		guard := &transferconn.Guard{ClusterAddrs: func(ctx context.Context) ([]netip.Addr, error) { return transferconn.ClusterAddrs(ctx, pg.Servers) }}
		sources := &cdcsource.Service{Records: records, Local: o.Creds.Local, Guard: guard}
		dialers := &cdcDialers{sources: sources, guard: guard}
		driver.Sources = dialers
		driver.Observer = debeziumObserver{d: dialers}
		dbz := newDebezium(dialers, records, driver.Settings, stateDir, func(ctx context.Context) (int64, int64) {
			var q, m int64
			_ = sys(ctx, func(c *pgx.Conn) error {
				s, err := livetransfer.Load(ctx, c)
				if err == nil {
					q, m = s.SpoolQuotaBytes, s.SpoolMemBytes
				}
				return err
			})
			return q, m
		}, log)
		driver.Dbz = dbz
		supervisor = newCdcSupervisor(records, dialers, dbz, driver.Settings, func(ctx context.Context, db string) (*pgx.Conn, error) { return o.Service.ServiceConn(ctx, db) }, runMetrics,
			func(ctx context.Context) int64 {
				s, _ := setting(ctx)
				if v, ok := s["maxRetainedWalBytes"].(float64); ok && v > 0 {
					return int64(v)
				}
				return 20 << 30
			}, log)
		driver.Stream = supervisor.Activity
		supervisor.OnCutoverViolation = driver.CutoverWritersActive
		supervisor.MaxMirrors = func(ctx context.Context) int {
			limit := 0
			if s, err := driver.Settings(ctx); err == nil {
				limit = int(s.Int("maxMirrors"))
			}
			// the sidecar holds at most maxRunners JVMs (its report): kingresd never asks for more, a mirror over it waits as over cdc.maxMirrors (ADR 0086, decision 9)
			if sidecar {
				if m := o.CdcHostLocal(ctx).MaxRunners; m != nil && *m > 0 && (limit == 0 || int(*m) < limit) {
					limit = int(*m)
				}
			}
			return limit
		}
		supervisor.MaxRestarts = func(ctx context.Context) int {
			if s, err := driver.Settings(ctx); err == nil {
				return int(s.Int("runnerMaxRestarts"))
			}
			return 0
		}
		runtime.TestSourceFn = cdcruntime.DebeziumTest{
			Address: func(ctx context.Context, host string) error { _, err := guard.Check(ctx, host); return err },
			Servers: o.CdcServers,
			Probe:   dialers.probeSource,
		}.Test
		runtime.PGTestFn = func(ctx context.Context, src cdcstore.Source) (api.CdcSourceTest, error) {
			return cdcruntime.TestPGSource(ctx, guard.Probe, sources.Use, src)
		}
	}

	// The report of this server for listCdcServers and the internal call POST /host/cdc (design section 17): the package, the runtime, the drivers, the socket, the memory, and the
	// runners that this server runs now.
	hostReader := hostfacts.Reader{}
	o.CdcHost = func() api.CdcServer {
		st := hostReader.CdcHost()
		if sidecar {
			st = hostReader.CdcSidecarHost(nil)
		}
		if supervisor != nil {
			st.Runners = supervisor.Running()
		}
		return st
	}
	runtime.ServersFn = o.CdcServers
	// The free memory of this server's runner against what one more runner needs (cdc.runnerHeapMB plus a margin of 512 MiB); the leader starts the runners on its own server.
	runtime.FreeMemory = func(ctx context.Context) (int64, int64, bool) {
		free := o.CdcHostLocal(ctx).FreeMemoryBytes
		if free == nil {
			return 0, 0, false
		}
		heap := int64(512)
		if s, err := driver.Settings(ctx); err == nil {
			if v := s.Int("runnerHeapMB"); v > 0 {
				heap = int64(v)
			}
		}
		return *free, (heap + 512) << 20, true
	}

	keeper := &cdckeeper.Keeper{
		Records: records, Nodes: nodes, Sink: cdcAlerts{sysAlerts{sys: sys}}, ServiceRole: instance.ServiceRole,
		LagWarnSeconds: func(ctx context.Context) (int, error) {
			s, err := setting(ctx)
			if v, ok := s["lagWarnSeconds"].(float64); ok {
				return int(v), err
			}
			return 0, err
		},
		Audit: auditFn,
		AutoRepair: func(ctx context.Context) bool {
			s, _ := setting(ctx)
			on, _ := s["guardRepair"].(bool)
			return on
		},
		AuditEvery: func(ctx context.Context) time.Duration {
			s, _ := setting(ctx)
			if v, ok := s["guardAuditSeconds"].(float64); ok && v > 0 {
				return time.Duration(v) * time.Second
			}
			return 0
		},
		Cutover: func(ctx context.Context, id int64) string {
			c, err := records.OpenCutover(ctx, id)
			if err != nil || c.LastCode == nil {
				return ""
			}
			return *c.LastCode
		},
		Packages: func(ctx context.Context) []string {
			no, _, err := o.CdcCapability(ctx)
			if err != nil {
				return nil
			}
			return no
		},
		SourceKind: func(ctx context.Context, id int64) string {
			if s, err := records.GetSource(ctx, id); err == nil {
				return s.Kind
			}
			return "postgres"
		},
		Event: records.AppendEvent,
		Repair: func(ctx context.Context, id int64) error {
			_, err := runtime.Start(ctx, cdcruntime.KindGuardRepair, id, cdcstore.Actor{Name: "system"}, nil)
			return err
		},
	}
	if o.Creds != nil {
		cs := transferconn.NewCredStore(o.Creds)
		keeper.Unsealed = cs.NotReady
	}
	if supervisor != nil {
		keeper.Observed = supervisor.Observed
	}
	o.CdcMetrics = func(w io.Writer) {
		keeper.Metrics.WriteText(w)
		runMetrics.WriteText(w)
	}
	o.CdcGuardReady = func(ctx context.Context, database string, group int32) error {
		return keeper.EnsureServer(ctx, database, "group:"+strconv.Itoa(int(group)))
	}
	if err := sched.Add(scheduler.Job{Name: "cdc.secretsweep", Every: liveSecretSweepEvery, Jitter: 0.1,
		Run: func(ctx context.Context, _ scheduler.Term) error {
			sweepCdcSecrets(ctx, o, records, log)
			return nil
		}}); err != nil {
		return nil, err
	}
	err := sched.Add(scheduler.Job{Name: "cdc.keeper", Every: cdcKeeperEvery, Jitter: 0.1,
		Run: func(ctx context.Context, _ scheduler.Term) error {
			if on, _ := func() (bool, error) { s, err := setting(ctx); on, _ := s["enabled"].(bool); return on, err }(); supervisor != nil && !on {
				supervisor.StopAll() // rule C1: off means no goroutine of the feature
			} else if supervisor != nil {
				// the runners belong to the term: ctx ends with it
				if err := supervisor.Reconcile(ctx); err != nil {
					log.Warn("the runners of the mirrors could not be reconciled", "error", err)
				}
			}
			if ms, err := records.ListMirrors(ctx); err == nil {
				for _, m := range ms { // the record position of design section 22: a failure is not a failure of the pass
					if err := driver.RecordProgress(ctx, m); err != nil {
						log.Debug("the progress of a mirror could not be recorded", "mirror", m.ID, "error", err)
					}
				}
			}
			if _, err := keeper.Pass(ctx); err != nil {
				log.Warn("a pass of the keeper of the mirrors failed", "error", err)
				return err
			}
			return nil
		}})
	return runtime, err
}
