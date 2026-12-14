// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// PGSourceTestTimeout bounds the one connection that a test of a PostgreSQL source makes.
const PGSourceTestTimeout = 10 * time.Second

// PGProber is the connection test of phase 24 (transferconn.Guard.Probe): a mirror of a PostgreSQL source is read by the same native reader, so the same checks tell whether the
// source can be mirrored (address rule, TLS, login, database, version 15 to 19, wal_level, REPLICATION).
type PGProber func(ctx context.Context, c transferconn.Connection, s transferconn.Secrets, timeout time.Duration) transferconn.ProbeResult

// TestPGSource tests a source of kind postgres on this server and answers as testCdcSource does. The login is opened here (the secret never leaves this function), the test is
// read-only and creates nothing on the source. The checks are those of phase 24 under the names the probe gives them; the preflight of a mirror adds the rest (tables,
// publication, free slots, pg_logical_emit_message).
func TestPGSource(ctx context.Context, probe PGProber, use func(ctx context.Context, id int64) (cdcstore.Source, cdcsource.Secrets, error), src cdcstore.Source) (api.CdcSourceTest, error) {
	src, sec, err := use(ctx, src.ID)
	if err != nil {
		return api.CdcSourceTest{}, err
	}
	c := transferconn.Connection{Name: src.Name, Purpose: transferconn.PurposeSource, Host: src.Host, Port: src.Port, Database: src.Database, User: src.User,
		SSLMode: src.SSLMode, HasPassword: len(sec[cdcsource.SecretPassword]) > 0}
	s := transferconn.Secrets{}
	for k, v := range sec {
		s[k] = v
	}
	res := probe(ctx, c, s, PGSourceTestTimeout)
	out := api.CdcSourceTest{Code: res.Code, Checks: []api.CdcSourceCheck{}}
	if res.Version > 0 {
		v := fmt.Sprintf("%d.%d", res.Version/10000, res.Version%10000)
		out.ServerVersion = &v
	}
	for _, ch := range res.Checks {
		out.Checks = append(out.Checks, api.CdcSourceCheck{Name: ch.Name, OK: ch.OK})
	}
	return out, nil
}
