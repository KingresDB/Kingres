// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/hostcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The host report (phase 20, design section 16): per server the huge pages and the memory settings of the host, read by the leader from each server over
// the internal call POST /host/report and stored with the time (the cluster setting warmup.hostReport). getHostReport answers from the store and reads no
// server; refreshHostReport reads now. A reading is a reading, never a setting: nothing decides by it but what the page shows.

const hostReportKey = "warmup.hostReport"

// HostRemote reads the huge pages and the memory settings of a server (this server's own answer comes from this machine, another one's over the
// internal API).
type HostRemote interface {
	HostReport(ctx context.Context, server string) (hostcheck.HugePagesInfo, error)
}

// HostServerReport is one server of the report; HugePages is nil when the server could not be read.
type HostServerReport struct {
	ServerID  string                   `json:"serverId"`
	Reachable bool                     `json:"reachable"`
	HugePages *hostcheck.HugePagesInfo `json:"hugePages,omitempty"`
}

// HostReport is the schema HostReport of the contract (0.40.0, a placeholder number).
type HostReport struct {
	GeneratedAt *time.Time         `json:"generatedAt"`
	Servers     []HostServerReport `json:"servers"`
}

// hostReportMu serialises the refreshes: a second caller waits for the first and returns what it stored (single flight).
var hostReportMu sync.Mutex

// GetHostReport returns the stored report with its time; before the first reading it is empty and has no time. No server is read.
func (o *Ops) GetHostReport(ctx context.Context) (HostReport, error) {
	out := HostReport{Servers: []HostServerReport{}}
	var raw []byte
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, hostReportKey).Scan(&raw)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if json.Unmarshal(raw, &out) != nil || out.Servers == nil {
		return HostReport{Servers: []HostServerReport{}}, nil
	}
	return out, nil
}

// RefreshHostReport reads every server now, stores the report and returns it. A server that cannot be read is in it as not reachable; the others are
// kept. Single flight: a refresh that finds another one running waits for it and returns the report it stored.
func (o *Ops) RefreshHostReport(ctx context.Context) (HostReport, error) {
	started := time.Now()
	hostReportMu.Lock()
	defer hostReportMu.Unlock()
	if cur, err := o.GetHostReport(ctx); err == nil && cur.GeneratedAt != nil && cur.GeneratedAt.After(started) {
		return cur, nil // another refresh finished while this one waited
	}
	servers := o.preloadServers(ctx)
	out := HostReport{Servers: make([]HostServerReport, len(servers))}
	var wg sync.WaitGroup
	for i, s := range servers {
		out.Servers[i] = HostServerReport{ServerID: s}
		if o.Host == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			info, err := o.Host.HostReport(c, s)
			if err != nil {
				return
			}
			out.Servers[i].Reachable, out.Servers[i].HugePages = true, &info
		}()
	}
	wg.Wait()
	now := time.Now().UTC()
	out.GeneratedAt = &now
	raw, err := json.Marshal(out)
	if err != nil {
		return out, err
	}
	err = o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, hostReportKey, raw)
		return err
	})
	return out, err
}
