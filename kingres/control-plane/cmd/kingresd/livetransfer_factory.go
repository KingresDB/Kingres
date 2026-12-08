// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scram"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// liveRecord is what the factory reads of a transfer: the identity, the database, the connection, the end of the role's life and what the request adopted.
type liveRecord struct {
	ID           int64
	Direction    string
	Mode         string
	Database     string
	ConnectionID int64
	NameHex      string
	ClusterID    string
	ExpiresAt    time.Time
	// Pin is the groups and tables that the start fixed (nil for a record that has none).
	Pin      *livePin
	RootCert string // options.sslRootCert: the path of the cluster root certificate on the target; empty means system
	Adopt    map[string]bool
}

// readLiveRecord reads the record of an outgoing push from the system database.
func readLiveRecord(records livetransfer.Records) func(ctx context.Context, id int64) (liveRecord, error) {
	return func(ctx context.Context, id int64) (liveRecord, error) {
		r := liveRecord{ID: id}
		err := records.Run(ctx, func(tx pgx.Tx) error {
			var conn *int64
			var exp *time.Time
			var mode *string
			var opts, plan []byte
			if err := tx.QueryRow(ctx, `SELECT direction, mode, database_name, connection_id, name_hex, cluster_id, expires_at, options, progress -> 'plan' FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).
				Scan(&r.Direction, &mode, &r.Database, &conn, &r.NameHex, &r.ClusterID, &exp, &opts, &plan); err != nil {
				return err
			}
			if conn != nil {
				r.ConnectionID = *conn
			}
			if mode != nil {
				r.Mode = *mode
			}
			if exp != nil {
				r.ExpiresAt = *exp
			}
			var o struct {
				AdoptTables []string `json:"adoptTables"`
				SSLRootCert string   `json:"sslRootCert"`
			}
			_ = json.Unmarshal(opts, &o)
			r.RootCert = o.SSLRootCert
			if len(plan) > 0 && string(plan) != "null" {
				var p livePin
				if err := json.Unmarshal(plan, &p); err != nil {
					return fmt.Errorf("the pinned plan of the transfer cannot be read")
				}
				r.Pin = &p
			}
			r.Adopt = map[string]bool{}
			for _, t := range o.AdoptTables {
				r.Adopt[t] = true
			}
			return nil
		})
		return r, err
	}
}

// livePlan is what the factory cannot read from the record: where the tables are on the groups and how the structure of each is made. It is the seam to the topology.
type livePlan struct {
	Tables   []livetransfer.Table
	Groups   []livetransfer.GroupPlan
	MapGroup int
	// RoleHosts are the hosts that the subscriptions connect to (the binding of the role's secret) and ClusterRoot the digest of the root certificate that they verify with;
	// RootCert is what sslrootcert says on the target.
	RoleHosts   []string
	ClusterRoot string
	RootCert    string
	Structure   func(livetransfer.Table) ([]livetransfer.Stmt, error)
	// Support reads the types, domains and sequences that the tables need (the dump is read at the first call).
	Support func() (livetransfer.Support, error)
	Source  livetransfer.Source
}

// liveWorld reads the plan of a transfer from the cluster.
type liveWorld interface {
	Plan(ctx context.Context, r liveRecord) (livePlan, error)
}

// noLiveWorld is the world of a build that has no mapping of the tables to the groups and no source adapter yet: every step that needs them says so, and the steps
// that need only the secrets are already run through the factory.
type noLiveWorld struct{}

func (noLiveWorld) Plan(context.Context, liveRecord) (livePlan, error) {
	return livePlan{}, problem.New(problem.UnsupportedOp, "The placement of the tables on the groups and the adapter of the source are not built yet.")
}

type liveConnUse interface {
	Use(ctx context.Context, id int64) (transferconn.Connection, transferconn.Secrets, error)
	Peek(ctx context.Context, id int64) (transferconn.Connection, transferconn.Secrets, error)
}

type liveRoleVault interface {
	Ensure(ctx context.Context, p livetransfer.RoleParams) (string, error)
	Open(ctx context.Context, p livetransfer.RoleParams) (string, error)
}

// liveTargetCloser is the target of a run and what ends its session.
type liveTargetCloser interface {
	livetransfer.Target
	Close(ctx context.Context)
}

// liveFactory builds the OutRun of a transfer from its record: the connection and its secrets are read from the credential store for the row as it is now
// (transferconn.Service.Use), the password of the role is the stored one (livetransfer.RoleVault.Ensure; a new leader reads the same), the target is the adapter that
// keeps a statement with the password on a session of its own (transferconn.Target), and what the topology says comes from the world. An error about a secret keeps its
// reason (credential_missing, binding_mismatch) in the chain, so that the driver can pause the transfer.
type liveFactory struct {
	records livetransfer.Records
	read    func(ctx context.Context, id int64) (liveRecord, error)
	conns   liveConnUse
	vault   liveRoleVault
	world   liveWorld
	guard   *transferconn.Guard
	// settings reads the cluster settings of the live transfer.
	settings func(ctx context.Context) (api.LiveTransferSettings, error)
	// target makes the adapter of the other server; nil makes transferconn.Target.
	target func(c transferconn.Connection, s transferconn.Secrets, timeout time.Duration) liveTargetCloser
	// rotState reads the generation of the role that the record holds (nil: the first); rotation makes the secret side of a rotation (nil: the run cannot rotate).
	rotState func(ctx context.Context, id int64) (livetransfer.RotationState, error)
	rotation func(id int64, params func(gen int) livetransfer.RoleParams) livetransfer.Rotator
}

// roleGen reads the generation of the role of a transfer.
func (f liveFactory) roleGen(ctx context.Context, id int64) (int, error) {
	if f.rotState == nil {
		return 1, nil
	}
	st, err := f.rotState(ctx, id)
	return st.RoleGen, err
}

func (f liveFactory) Open(ctx context.Context, id int64) (*livetransfer.OutRun, error) {
	if f.conns == nil || f.vault == nil || f.read == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server runs no credential store, so the steps of a push cannot read their secrets.")
	}
	rec, err := f.read(ctx, id)
	if err != nil {
		return nil, err
	}
	if rec.Direction != "out" || rec.Mode != "push" || (rec.ConnectionID == 0 && !livetransfer.TargetOptional(ctx)) {
		return nil, problem.New(problem.UnsupportedOp, "Only the outgoing push has steps that are built.")
	}
	world := f.world
	if world == nil {
		world = noLiveWorld{}
	}
	plan, err := world.Plan(ctx, rec)
	if err != nil {
		return nil, err
	}
	optional := livetransfer.TargetOptional(ctx)
	var conn transferconn.Connection
	var secrets transferconn.Secrets
	connErr := fmt.Errorf("the transfer has no connection")
	if rec.ConnectionID != 0 {
		conn, secrets, connErr = f.conns.Use(ctx, rec.ConnectionID)
	}
	if connErr != nil && !optional {
		return nil, connErr
	}
	gen, err := f.roleGen(ctx, id)
	if err != nil {
		return nil, err
	}
	params := func(g int) livetransfer.RoleParams {
		role, _ := livetransfer.RoleNameGen(id, g)
		return livetransfer.RoleParams{TransferID: id, Role: role, Hosts: plan.RoleHosts, SSLMode: transferconn.SSLVerifyFull, ClusterRoot: plan.ClusterRoot}
	}
	password, err := f.vault.Ensure(ctx, params(gen))
	var verifier string
	if err == nil {
		verifier, err = scram.Verifier(password)
	}
	if err != nil {
		if !optional {
			return nil, err
		}
		password, verifier = "", "" // a removal does not need the password
	}
	set := api.LiveTransferSettings{}
	if f.settings != nil {
		if set, err = f.settings(ctx); err != nil {
			return nil, err
		}
	}
	timeout := time.Duration(set.ConnectTimeoutSeconds) * time.Second
	var tgt liveTargetCloser
	switch {
	case connErr != nil:
		tgt = goneTarget{}
	case f.target != nil:
		tgt = f.target(conn, secrets, timeout)
	default:
		tgt = &transferconn.Target{Guard: f.guard, Conn: conn, Secrets: secrets, Timeout: timeout}
	}
	major, super, workers, err := readTargetFacts(ctx, tgt)
	if err != nil {
		tgt.Close(ctx)
		if !optional {
			return nil, err
		}
		tgt, major, super, workers = goneTarget{}, 0, false, 2
	}
	run := &livetransfer.OutRun{
		Identity: livetransfer.Identity{ID: id, NameHex: rec.NameHex, ClusterID: rec.ClusterID}, Database: rec.Database, Tables: plan.Tables, Groups: plan.Groups, MapGroup: plan.MapGroup,
		Verifier: verifier, Password: password, ValidUntil: rec.ExpiresAt, SyncWorkers: workers, RootCert: plan.RootCert, TargetMajor: major, TargetSuper: super,
		Structure: plan.Structure, Support: plan.Support, Adopt: rec.Adopt, MaxRetained: set.MaxRetainedWalBytes,
		Journal: livetransfer.RecordsJournal{Records: f.records, TransferID: id}, Source: plan.Source, Target: tgt,
		OnSubscribed: recordEndpoints(f.records, id),
		RoleGen:      gen, MakeVerifier: scram.Verifier,
	}
	if f.rotState != nil {
		run.MayRotate = func(ctx context.Context) error {
			st, err := f.rotState(ctx, id)
			if err != nil {
				return err
			}
			if st.State != livetransfer.StateCopying && st.State != livetransfer.StateStreaming {
				return livetransfer.ErrNotRotatable
			}
			return nil
		}
	}
	if f.rotation != nil {
		run.Rotation = f.rotation(id, params)
	}
	return run, nil
}

// Credentials says whether the secrets of a transfer open now, and does nothing else: the binding of the login is checked and the login and the role's password are
// opened (Service.Peek and RoleVault.Open), with no new password made, no time of use written and no connection to the target. The pass of the keeper takes back a paused
// transfer by this look; the whole Open happens only when its run really goes on.
func (f liveFactory) Credentials(ctx context.Context, id int64) error {
	if f.conns == nil || f.vault == nil || f.read == nil {
		return problem.New(problem.UnsupportedOp, "This server runs no credential store.")
	}
	rec, err := f.read(ctx, id)
	if err != nil {
		return err
	}
	world := f.world
	if world == nil {
		world = noLiveWorld{}
	}
	plan, err := world.Plan(ctx, rec)
	if err != nil {
		return err
	}
	if _, _, err := f.conns.Peek(ctx, rec.ConnectionID); err != nil {
		return err
	}
	gen, err := f.roleGen(ctx, id)
	if err != nil {
		return err
	}
	role, err := livetransfer.RoleNameGen(id, gen)
	if err != nil {
		return err
	}
	_, err = f.vault.Open(ctx, livetransfer.RoleParams{TransferID: id, Role: role, Hosts: plan.RoleHosts, SSLMode: transferconn.SSLVerifyFull, ClusterRoot: plan.ClusterRoot})
	return err
}

// readTargetFacts asks the target for what the run needs to know of it: the major version, whether the login is a superuser (it decides whether the session settings
// that keep the password out of the log can be set) and the number of tablesync workers per subscription (the connection limit of the role).
func readTargetFacts(ctx context.Context, t livetransfer.Target) (major int, super bool, workers int, err error) {
	v, err := t.QueryText(ctx, livetransfer.Stmt{SQL: "SHOW server_version_num"})
	if err != nil {
		return 0, false, 0, err
	}
	n, perr := strconv.Atoi(strings.TrimSpace(v))
	if perr != nil || n < 100000 {
		return 0, false, 0, fmt.Errorf("%w", &livetransfer.TargetError{Code: "version_unreadable"})
	}
	su, err := t.QueryText(ctx, livetransfer.Stmt{SQL: "SELECT rolsuper::text FROM pg_catalog.pg_roles WHERE rolname = current_user"})
	if err != nil {
		return 0, false, 0, err
	}
	w, err := t.QueryText(ctx, livetransfer.Stmt{SQL: "SHOW max_sync_workers_per_subscription"})
	if err != nil {
		return 0, false, 0, err
	}
	workers, perr = strconv.Atoi(strings.TrimSpace(w))
	if perr != nil || workers < 0 {
		workers = 2
	}
	return n / 10000, su == "true", workers, nil
}
