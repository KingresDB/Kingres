// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcrun"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsettings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// cdcSourceTimeout is the time one connection to a source may take to open.
const cdcSourceTimeout = 15 * time.Second

// cdcSessionParams are the session settings of every connection to a source: the text forms the decoder and the snapshot reader rely on.
var cdcSessionParams = map[string]string{"TimeZone": "UTC", "DateStyle": "ISO", "extra_float_digits": "3", "bytea_output": "hex"}

// cdcDialers builds the connections to the source of a mirror from its stored login (through the guard of the address rule, SCRAM only). It is the Sources of the
// task layer and the Dial of the runner.
type cdcDialers struct {
	sources *cdcsource.Service
	guard   *transferconn.Guard
}

func (d *cdcDialers) open(ctx context.Context, id int64, replication bool) (*pgx.Conn, error) {
	src, sec, err := d.sources.Use(ctx, id)
	if err != nil {
		return nil, err
	}
	c := transferconn.Connection{Name: src.Name, Purpose: transferconn.PurposeSource, Host: src.Host, Port: src.Port, Database: src.Database, User: src.User,
		SSLMode: src.SSLMode, HasPassword: len(sec[cdcsource.SecretPassword]) > 0}
	s := transferconn.Secrets{}
	for k, v := range sec {
		s[k] = v
	}
	params := map[string]string{}
	for k, v := range cdcSessionParams {
		params[k] = v
	}
	if replication {
		params["replication"] = "database"
	}
	return d.guard.Open(ctx, c, s, cdcSourceTimeout, params)
}

// Dialer implements cdcruntime.Sources.
func (d *cdcDialers) Dialer(_ context.Context, m cdcstore.Mirror) (cdcnative.Dialer, error) {
	id := m.SourceID
	return cdcnative.Dialer{
		Query: func(ctx context.Context) (*pgx.Conn, error) { return d.open(ctx, id, false) },
		Replication: func(ctx context.Context) (*pgconn.PgConn, error) {
			c, err := d.open(ctx, id, true)
			if err != nil {
				return nil, err
			}
			return c.PgConn(), nil
		},
	}, nil
}

// newCdcSupervisor makes the supervisor of the runners of the PostgreSQL mirrors.
func newCdcSupervisor(records cdcstore.Records, d *cdcDialers, dbz *cdcrun.Debezium, settings func(ctx context.Context) (cdcsettings.Settings, error), service func(ctx context.Context, db string) (*pgx.Conn, error), metrics *cdcrun.Metrics, maxRetained func(ctx context.Context) int64, log *slog.Logger) *cdcrun.Supervisor {
	return &cdcrun.Supervisor{
		Records: records, Log: log, Metrics: metrics, MaxRetainedBytes: maxRetained,
		Runner: func(ctx context.Context, m cdcstore.Mirror) (*cdcrun.Runner, error) {
			src, err := records.GetSource(ctx, m.SourceID)
			if err != nil {
				return nil, err
			}
			if src.Kind != "postgres" {
				if dbz == nil {
					return nil, nil
				}
				db := m.Database
				r := &cdcrun.Runner{Store: records, MirrorID: m.ID, Log: log, Metrics: metrics, Open: dbz.Open,
					Target: func(ctx context.Context) (*pgx.Conn, error) { return service(ctx, db) }}
				tuneCdcRunner(ctx, r, settings)
				return r, nil
			}
			dial, err := d.Dialer(ctx, m)
			if err != nil {
				return nil, err
			}
			db := m.Database
			r := &cdcrun.Runner{Store: records, MirrorID: m.ID, Dial: dial, Log: log, Metrics: metrics,
				Target: func(ctx context.Context) (*pgx.Conn, error) { return service(ctx, db) }}
			tuneCdcRunner(ctx, r, settings)
			return r, nil
		},
		ObserveSlot: func(ctx context.Context, m cdcstore.Mirror) (cdcnative.SlotState, error) {
			if src, err := records.GetSource(ctx, m.SourceID); err != nil || src.Kind != "postgres" {
				return cdcnative.SlotState{}, cdcrun.ErrNoSlot
			}
			c, err := d.open(ctx, m.SourceID, false)
			if err != nil {
				return cdcnative.SlotState{}, err
			}
			defer c.Close(context.WithoutCancel(ctx))
			return cdcnative.ReadSlot(ctx, c, m.ID)
		},
	}
}

// tuneCdcRunner gives a runner the cluster settings that shape its work: the rows of a snapshot chunk, the idle heartbeat, the size of a group, and how far the reading side may
// run ahead of the commits. inflightBytes is counted in events at one KiB for an event, as the bound of the reading side counts events and not bytes (review of phase 25 M1).
func tuneCdcRunner(ctx context.Context, r *cdcrun.Runner, settings func(ctx context.Context) (cdcsettings.Settings, error)) {
	if settings == nil {
		return
	}
	s, err := settings(ctx)
	if err != nil {
		return
	}
	r.ChunkRows = int(s.Int("snapshot.chunkRows"))
	r.HeartbeatEvery = time.Duration(s.Int("heartbeatSeconds")) * time.Second
	r.MaxTxns = int(s.Int("applyGroupTx"))
	r.MaxInflightEvents = int(s.Int("inflightBytes") / 1024)
	r.BatchRows = int(s.Int("applyBatchRows"))
	r.MaxTps = int(s.Int("applyMaxTps"))
	r.StructurePoll = time.Duration(s.Int("structurePollSeconds")) * time.Second
}
