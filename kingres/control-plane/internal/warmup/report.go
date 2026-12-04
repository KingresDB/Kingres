// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The size report (design section 13, "What the report reads"): per server and per instance, the memory of the instance and the warm set against it.
// A refresh reads every server (the inspect call) and stores the report; a GET returns the stored one with its time and never reads a server. A figure
// that was not read is null, never zero, and a resident figure is always read from the buffers.

// reportKey is the key of the stored report in kingres_cp.cluster_setting.
const reportKey = "warmup.report"

// Report is the schema WarmupReport.
type Report struct {
	GeneratedAt *time.Time     `json:"generatedAt"`
	Exact       bool           `json:"exact"`
	Servers     []ReportServer `json:"servers"`
	WarmSet     ReportWarmSet  `json:"warmSet"`
}

// ReportWarmSet is the warm set against what the instances can hold.
type ReportWarmSet struct {
	Bytes *int64 `json:"bytes"`
	Fits  *bool  `json:"fits"`
}

// ReportServer is one server of the report.
type ReportServer struct {
	ServerID                string           `json:"serverId"`
	Name                    *string          `json:"name"`
	Reachable               bool             `json:"reachable"`
	PhysicalMemoryMegabytes *int64           `json:"physicalMemoryMegabytes"`
	QuotaMegabytes          *int64           `json:"quotaMegabytes"`
	Profile                 string           `json:"profile"`
	MemoryOverrides         []string         `json:"memoryOverrides"`
	RestartPending          bool             `json:"restartPending"`
	AdviceStale             bool             `json:"adviceStale"`
	Instances               []InstanceMemory `json:"instances"`
}

// InstanceMemory is one instance of the report (schema InstanceMemory).
type InstanceMemory struct {
	InstanceID           int    `json:"instanceId"`
	Role                 string `json:"role"`
	ShardGroupID         int    `json:"shardGroupId"`
	SharedBuffersBytes   *int64 `json:"sharedBuffersBytes"`
	EffectiveCacheBytes  *int64 `json:"effectiveCacheSizeBytes"`
	MaintenanceWorkBytes *int64 `json:"maintenanceWorkMemBytes"`
	WorkMemBytes         *int64 `json:"workMemBytes"`
	ShareMegabytes       *int64 `json:"shareMegabytes"`
	Staged               any    `json:"staged"`
	// MaxConnections is max_connections of the instance (the memory calculator counts the backends with it); 0 when it was not read.
	MaxConnections    int         `json:"maxConnections,omitempty"`
	BudgetBytes       int64       `json:"budgetBytes"`
	WarmSetBytes      int64       `json:"warmSetBytes"`
	WarmSetExact      bool        `json:"warmSetExact"`
	Fits              bool        `json:"fits"`
	Buffers           *BuffersRow `json:"buffers"`
	ResidentWarmBytes *int64      `json:"residentWarmBytes"`
	ObservedAt        *time.Time  `json:"observedAt"`
}

// BuffersRow is R6.
type BuffersRow struct {
	Used         int64   `json:"used"`
	Unused       int64   `json:"unused"`
	Dirty        int64   `json:"dirty"`
	Pinned       int64   `json:"pinned"`
	AverageUsage float64 `json:"averageUsage"`
}

var reportMu sync.Mutex // single flight: a second refresh waits and then reads what the first stored

// ErrReportBusy is returned when a refresh is already running and the caller does not wait.
var ErrReportBusy = errors.New("a reading is running")

// StoredReport returns the last stored report; a cluster that never read one gets an empty report with no time (a GET never reads a server).
func (c *Core) StoredReport(ctx context.Context) (Report, error) {
	var raw []byte
	err := c.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, reportKey).Scan(&raw)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Report{Servers: []ReportServer{}}, nil
	}
	if err != nil {
		return Report{}, err
	}
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		return Report{Servers: []ReportServer{}}, nil
	}
	if r.Servers == nil {
		r.Servers = []ReportServer{}
	}
	return r, nil
}

func i64(n int64) *int64 { return &n }

// RefreshReport reads the servers now (single flight, bounded by the timeout of the caller's context), joins the answers to the policies of the
// databases that are switched on, and stores the report. A server that cannot be read is listed with reachable false.
func (c *Core) RefreshReport(ctx context.Context, insp Inspector, exact bool, now time.Time) (Report, error) {
	reportMu.Lock()
	defer reportMu.Unlock()
	s, err := c.Reader.Read(ctx)
	if err != nil {
		return Report{}, UnreadableProblem()
	}
	dbs, err := c.databasesOn(ctx)
	if err != nil {
		return Report{}, err
	}
	var ps []boundPolicy
	if len(dbs) > 0 {
		if ps, err = c.policiesOf(ctx, dbs); err != nil {
			return Report{}, err
		}
	}
	enabled, err := c.enabledPolicyIDs(ctx)
	if err != nil {
		return Report{}, err
	}
	var live []boundPolicy
	for _, p := range ps {
		if enabled[p.ID] && p.Binding == "ok" {
			live = append(live, p)
		}
	}
	readingDB := ""
	if len(dbs) > 0 {
		readingDB = "postgres"
	}
	servers, err := insp.Inspect(ctx, wire.WarmInspectRequest{Databases: refsOf(live), Exact: exact, ReadBuffers: exact && readingDB != "", ReadingDatabase: readingDB, MaxRelations: s.Limits.MaxRelationsPerPolicy, ReadMemory: true})
	if err != nil {
		return Report{}, problem.New(problem.WarmupBusy, "A server could not be read for the report; try again.").WithRetryAfter(5)
	}
	figs, err := c.figures(ctx, servers, s)
	if err != nil {
		return Report{}, err
	}
	budget := map[Key]int64{}
	for _, f := range figs {
		budget[Key{f.ServerID, f.InstanceID}] = f.BudgetBytes()
	}
	rep := Report{Exact: exact, Servers: []ReportServer{}}
	t := now.UTC()
	rep.GeneratedAt = &t
	var total int64
	allFit := true
	for _, sv := range servers {
		rs := ReportServer{ServerID: sv.ServerID, Reachable: true, Profile: "balanced", MemoryOverrides: []string{}, Instances: []InstanceMemory{}}
		facts := map[int]wire.WarmMemoryInstance{}
		if sv.Memory != nil {
			if sv.Memory.PhysicalMegabytes > 0 {
				rs.PhysicalMemoryMegabytes = i64(sv.Memory.PhysicalMegabytes)
			}
			for _, m := range sv.Memory.Instances {
				facts[m.InstanceID] = m
				if m.QuotaMegabytes > 0 {
					rs.QuotaMegabytes = i64(max(int64(m.QuotaMegabytes), derefOr(rs.QuotaMegabytes)))
				}
				if m.Profile != "" {
					rs.Profile = m.Profile
				}
				for _, n := range m.Overrides {
					if !slices.Contains(rs.MemoryOverrides, n) {
						rs.MemoryOverrides = append(rs.MemoryOverrides, n)
					}
				}
				if len(m.Staged) > 0 {
					rs.RestartPending = true
				}
			}
			sort.Strings(rs.MemoryOverrides)
		}
		for _, in := range sv.Instances {
			if in.Error != "" {
				rs.Reachable = false
				continue
			}
			im := InstanceMemory{InstanceID: in.InstanceID, Role: in.Role, ShardGroupID: in.Group, ObservedAt: &t, WarmSetExact: true, Staged: nil}
			if m, ok := facts[in.InstanceID]; ok {
				im.MaxConnections = m.MaxConnections
				if m.ShareMegabytes > 0 {
					im.ShareMegabytes = i64(int64(m.ShareMegabytes))
				}
				if len(m.Staged) > 0 {
					im.Staged = m.Staged
				}
			}
			bs := int64(8192)
			if b, ok := in.Settings["block_size"]; ok {
				bs = unitBytes(b.Setting, "")
			}
			get := func(name string) *int64 {
				v, ok := in.Settings[name]
				if !ok {
					return nil
				}
				return i64(unitBytes(v.Setting, v.Unit))
			}
			im.SharedBuffersBytes, im.EffectiveCacheBytes, im.MaintenanceWorkBytes, im.WorkMemBytes = get("shared_buffers"), get("effective_cache_size"), get("maintenance_work_mem"), get("work_mem")
			im.BudgetBytes = budget[Key{sv.ServerID, in.InstanceID}]
			var resident int64
			haveResident := false
			for _, p := range in.Policies {
				if p.State != "ok" {
					continue
				}
				im.WarmSetBytes += p.ExpectedBytes
				if !p.ExpectedExact {
					im.WarmSetExact = false
				}
				if p.ResidentBytes != nil {
					resident += *p.ResidentBytes
					haveResident = true
				}
			}
			im.Fits = im.WarmSetBytes <= im.BudgetBytes
			allFit = allFit && im.Fits
			total += im.WarmSetBytes
			if haveResident {
				im.ResidentWarmBytes = i64(resident)
			}
			if in.Totals != nil {
				im.Buffers = &BuffersRow{Used: in.Totals.Used, Unused: in.Totals.Unused, Dirty: in.Totals.Dirty, Pinned: in.Totals.Pinned, AverageUsage: in.Totals.AverageUsage}
			}
			_ = bs
			rs.Instances = append(rs.Instances, im)
		}
		sort.Slice(rs.Instances, func(i, j int) bool { return rs.Instances[i].InstanceID < rs.Instances[j].InstanceID })
		rep.Servers = append(rep.Servers, rs)
	}
	sort.Slice(rep.Servers, func(i, j int) bool { return rep.Servers[i].ServerID < rep.Servers[j].ServerID })
	if len(live) > 0 {
		rep.WarmSet = ReportWarmSet{Bytes: i64(total), Fits: &allFit}
	}
	raw, _ := json.Marshal(rep)
	err = c.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, reportKey, raw)
		return err
	})
	return rep, err
}

func (c *Core) enabledPolicyIDs(ctx context.Context) (map[int64]bool, error) {
	out := map[int64]bool{}
	err := c.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id FROM kingres_cp.warm_policy WHERE enabled`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out[id] = true
		}
		return rows.Err()
	})
	return out, err
}

func derefOr(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}
