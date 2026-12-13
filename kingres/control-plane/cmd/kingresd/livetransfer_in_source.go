// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// The source of an incoming transfer (design section 11): every read of it is made through the egress rule, in a read-only session, with the timeouts of the
// settings. Nothing here changes the source; the slot and the publication are made by the steps, on a replication connection.

// liveInSource reaches the source of an incoming transfer.
type liveInSource struct {
	conns    liveConnUse
	guard    *transferconn.Guard
	settings func(ctx context.Context) (api.LiveTransferSettings, error)
	ops      *ops.Ops
}

// openSQL opens a read-only session on the source. The caller closes it.
func (s liveInSource) openSQL(ctx context.Context, connID int64, database string) (*pgx.Conn, transferconn.Connection, error) {
	c, sec, err := s.conns.Use(ctx, connID)
	if err != nil {
		return nil, c, err
	}
	if c.Purpose != "source" {
		return nil, c, livetransfer.ErrNoSource
	}
	if database != "" {
		c.Database = database
	}
	set, err := s.settings(ctx)
	if err != nil {
		return nil, c, err
	}
	conn, err := s.guard.Open(ctx, c, sec, time.Duration(set.ConnectTimeoutSeconds)*time.Second, map[string]string{"application_name": "kingres-transfer"})
	if err != nil {
		return nil, c, err
	}
	if err := intransfer.ReadOnlySession(ctx, conn); err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return nil, c, err
	}
	return conn, c, nil
}

// openReplication opens a replication connection (replication=database) to the source. The caller closes it.
func (s liveInSource) openReplication(ctx context.Context, connID int64, database string) (*pgconn.PgConn, error) {
	c, sec, err := s.conns.Use(ctx, connID)
	if err != nil {
		return nil, err
	}
	if c.Purpose != "source" {
		return nil, livetransfer.ErrNoSource
	}
	if database != "" {
		c.Database = database
	}
	set, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	return s.guard.OpenReplication(ctx, c, sec, time.Duration(set.ConnectTimeoutSeconds)*time.Second, map[string]string{"application_name": "kingres-transfer"})
}

// liveInRead is what a read of the source gives to the preview, the start and the recheck.
type liveInRead struct {
	Facts      intransfer.SourceFacts
	Input      livetransfer.InInput
	Report     livetransfer.Report
	Tables     []livetransfer.InTableReport
	Selected   []string
	Structure  intransfer.Structure
	Choices    []livetransfer.InTableChoice
	Extensions []ops.ImportExtension
	Problems   []string
}

// read reads the facts of the source, applies the choices of the request, takes the structure and builds the report. withDump false skips pg_dump (the
// recheck compares the facts only).
func (s liveInSource) read(ctx context.Context, req livetransfer.InStartRequest, withDump bool) (liveInRead, error) {
	var out liveInRead
	conn, c, err := s.openSQL(ctx, req.ConnectionID, req.SourceDatabase)
	if err != nil {
		return out, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var want []string
	for _, ch := range req.Tables {
		if !ch.Excluded {
			want = append(want, ch.Schema+"."+ch.Name)
		}
	}
	sort.Strings(want)
	in, facts, err := intransfer.ReadSourceFacts(ctx, conn, intransfer.Selection{Tables: want, Publication: req.SourcePublication})
	if err != nil {
		return out, err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return out, err
	}
	prop := intransfer.Propose(facts, 128)
	reports, selected, problems := intransfer.ApplyChoices(facts, prop, req.Tables)
	out.Facts, out.Tables, out.Problems = facts, reports, problems
	var allowed []string
	for _, e := range facts.Extensions {
		if archive.AllowedExtension(e) {
			allowed = append(allowed, e)
			out.Extensions = append(out.Extensions, ops.ImportExtension{Name: e, Schema: "public"})
		}
	}
	bp := intransfer.BuildParams{CopyWorkers: set.CopyWorkers, AllowedExt: allowed}
	for _, r := range reports {
		if r.State != "excluded" && r.Proposal != nil && r.Proposal.Ledger != "" {
			if bp.Ledger == nil {
				bp.Ledger = map[string]string{}
				// the ledger tables are made at the finish, but the extension is installed with the private database
				out.Extensions = append(out.Extensions, ops.ImportExtension{Name: "kingres_ledger", Schema: "kingres"})
			}
			bp.Ledger[r.Schema+"."+r.Name] = r.Proposal.Ledger
		}
	}
	if withDump {
		pre, post, derr := s.dump(ctx, req, c, facts.Major)
		if derr != nil {
			return out, derr
		}
		norm, refused, nerr := intransfer.NormaliseSource(pre, post)
		if nerr != nil {
			return out, nerr
		}
		bp.RefusedSchema = refused
		if len(refused) == 0 {
			if out.Structure, err = intransfer.SplitStructure(norm, selected); err != nil {
				return out, err
			}
			bp.RefusedSchema = append(bp.RefusedSchema, out.Structure.Refused...)
			// the allow-list of the import for the functions that expressions call (the whole check, against pg_proc, is made when the structure is made)
			var all strings.Builder
			for _, part := range [][]string{out.Structure.Pre, out.Structure.Indexes, out.Structure.ForeignKeys} {
				for _, s := range part {
					if strings.TrimSpace(s) != "" {
						all.WriteString(s + ";\n")
					}
				}
			}
			fns, ferr := ops.FunctionsOf(all.String())
			if ferr != nil {
				return out, ferr
			}
			for _, f := range fns {
				if ops.DeniedExpressionFunction(f) {
					bp.RefusedSchema = append(bp.RefusedSchema, "function_not_allowed:"+f)
				}
			}
		}
	}
	out.Input = intransfer.BuildInInput(in, selected, bp)
	out.Selected = selected
	out.Report = livetransfer.PreflightIn(out.Input, req.Acknowledge)
	out.Choices = req.Tables
	return out, nil
}

// dump runs pg_dump on the source through the checked address; the TLS files are written for the run and removed.
func (s liveInSource) dump(ctx context.Context, req livetransfer.InStartRequest, c transferconn.Connection, major int) (pre, post string, err error) {
	_, sec, uerr := s.conns.Use(ctx, req.ConnectionID)
	if uerr != nil {
		return "", "", uerr
	}
	if s.ops == nil || s.ops.Transfer == nil || s.ops.Transfer.PGBinDir == "" {
		return "", "", problem.New(problem.UnsupportedOp, "The programs of PostgreSQL are not known to this server, so the structure of the source cannot be dumped.")
	}
	chk, cerr := s.guard.Check(ctx, c.Host)
	if cerr != nil || len(chk.Addrs) == 0 {
		return "", "", &livetransfer.TargetError{Code: transferconn.CodeAddressRefused}
	}
	work := filepath.Join(s.ops.Transfer.Dir, "in-dump")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return "", "", err
	}
	dir, err := os.MkdirTemp(work, "d")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	p := intransfer.DumpParams{BinDir: s.ops.Transfer.PGBinDir, WorkDir: dir, Host: c.Host, HostAddr: chk.Addrs[0].String(), Port: c.Port, Database: c.Database, User: c.User,
		Password: string(sec[transferconn.SecretPassword]), SSLMode: c.SSLMode, SourceMajor: major}
	if req.SourceDatabase != "" {
		p.Database = req.SourceDatabase
	}
	for name, file := range map[string]*string{transferconn.SecretRootCertificate: &p.RootCertFile, transferconn.SecretClientCertificate: &p.ClientCertFile, transferconn.SecretClientKey: &p.ClientKeyFile} {
		if len(sec[name]) == 0 {
			continue
		}
		f := filepath.Join(dir, name+".pem")
		if err := os.WriteFile(f, sec[name], 0o600); err != nil {
			return "", "", err
		}
		*file = f
	}
	return intransfer.DumpStructure(ctx, p)
}
