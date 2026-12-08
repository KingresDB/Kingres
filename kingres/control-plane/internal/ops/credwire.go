// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The wiring of the shared credential store to the control plane (design 7, 9): the records in the system database, the servers as the leader sees them, the roles
// that can read the files, and the events of a server to the audit log.

// credRecords are the records of the system database, read and written as the service role.
func (o *Ops) credRecords() credsvc.PGRecords {
	return credsvc.PGRecords{Run: func(ctx context.Context, f func(tx pgx.Tx) error) error { return o.asService(ctx, sysdb.Database, f) }}
}

// credReader is the read side that a receiving server uses; the database may not answer, and a push must not wait for it for long.
type credReader struct{ r credsvc.RecordStore }

func (c credReader) Get(ctx context.Context, id string) (credsvc.Record, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rec, ok, err := c.r.Get(ctx, id)
	if err != nil && notHosted(err) {
		return rec, ok, credsvc.ErrRecordsNotHosted
	}
	return rec, ok, err
}

// notHosted tells a server whose instance has no database kingres_system (SQLSTATE 3D000) or no table of the records from a database that cannot be reached.
func notHosted(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code == "3D000" || pe.Code == "42P01"
	}
	m := err.Error()
	return strings.Contains(m, "does not exist") && strings.Contains(m, "kingres_system")
}

// credDirectory lists the servers: every server of the cluster, and the ones that host an instance of the map group (the audience of the transfer kinds).
type credDirectory struct{ o *Ops }

func (d credDirectory) Servers(ctx context.Context) (credsvc.Servers, error) {
	o := d.o
	all := append([]string{o.ServerHost}, ids(o.others(ctx))...)
	sort.Strings(all[1:])
	sv := credsvc.Servers{All: all}
	var hosts []string
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) (err error) {
		hosts, err = credsvc.MapGroupHosts(ctx, tx)
		return err
	})
	if err != nil {
		return sv, err // the audience is not guessed: a pass of the leader that cannot read it does nothing
	}
	if len(hosts) == 0 {
		// No catalog (a server on its own) is its own map group; but a cluster whose catalog lists no host must not shrink the audience to nothing (a pass would
		// then remove the transfer secrets from the servers that need them): the pass does nothing until the catalog can be read.
		if len(all) > 1 {
			return sv, errors.New("the map group of the cluster cannot be read from the catalog")
		}
		hosts = []string{o.ServerHost}
	}
	sv.MapGroup = hosts
	return sv, nil
}

// CredDBRoles lists the roles that can read the files of the store (design 6.7): a superuser, or a member of pg_read_server_files or pg_execute_server_program,
// other than the role of the service itself.
func (o *Ops) CredDBRoles(ctx context.Context) ([]string, error) {
	var out []string
	err := o.asServiceRO(ctx, sysdb.Database, func(tx pgx.Tx) (err error) {
		out, err = credsvc.RolesThatCanReadTheStore(ctx, tx, instance.ServiceRole)
		return err
	})
	return out, err
}

type credEvents struct{ o *Ops }

func (e credEvents) PushRefused(id string, kind secretstore.Kind, reason string) {
	e.o.CredAudit(context.Background(), credsvc.Event{Action: credsvc.ActionPushRefused, ID: id, Kind: kind, Result: "refused", Detail: reason})
}
func (e credEvents) BindingMismatch(id string, kind secretstore.Kind) {
	e.o.CredAudit(context.Background(), credsvc.Event{Action: credsvc.ActionMismatch, ID: id, Kind: kind, Result: "refused"})
}
func (e credEvents) Unreadable(id string, kind secretstore.Kind) {
	e.o.CredAudit(context.Background(), credsvc.Event{Action: credsvc.ActionUnreadable, ID: id, Kind: kind, Result: "unreadable"})
}

// StartCredStore connects the store of this server to the control plane: it builds the receiving side (for the internal calls) and, with peers, the leader's
// service. owners is the registry that the phases fill in; backupRoots are the paths that a file backup of the product carries. It returns the local part for the
// membership manager. The alert sink of the service is set where the leader's scheduler is built (SetCredAlerts).
func (o *Ops) StartCredStore(store *secretstore.Store, peers credsvc.Peers, owners credsvc.Owners, backupRoots []string) (*credsvc.Local, error) {
	if store == nil {
		return nil, errors.New("this server has no store for secrets")
	}
	recs := o.credRecords()
	local := &credsvc.Local{Store: store, ServerID: o.ServerHost, Records: credReader{credsvc.PGRecords{Run: o.asSystemCopy}}, Events: credEvents{o}, BackupRoots: backupRoots}
	// The receiver checks that it is in the audience of a transfer kind when the catalog can be read; when it cannot, the leader's choice stands (design 7.2).
	local.InMapGroup = func(ctx context.Context) bool {
		sv, err := credDirectory{o}.Servers(ctx)
		if err != nil {
			return false // fail closed: a transfer secret is not taken on a server that cannot tell that it belongs to the audience
		}
		return slices.Contains(sv.MapGroup, o.ServerHost)
	}
	o.Creds = &credsvc.Service{Term: func() (int64, bool) {
		if o.LedgerTerm == nil {
			return 0, false
		}
		t, ok := o.LedgerTerm()
		return int64(t), ok
	}, Self: o.ServerHost, Local: local, Peers: peers, Dir: credDirectory{o}, Records: recs, Owners: owners, Audit: o.CredAudit, DBRoles: o.CredDBRoles}
	// the service exists even when the start of the store is not clean (a lost key, a stale file): the leader reports it and the alerts say it
	return local, local.Start(context.Background())
}

// SetCredAlerts gives the service the alert sink of the manager leader.
func (o *Ops) SetCredAlerts(a partsched.Alerts) {
	if o.Creds != nil {
		o.Creds.Alerts = a
	}
}

// asSystemCopy runs f in a transaction on the copy of the system database that this server reads: the standby of the map group that it runs when it runs one and no
// primary of the group (the home instance of such a server has no rows of the records of the credential store), else the system database as asService reaches it.
func (o *Ops) asSystemCopy(ctx context.Context, f func(tx pgx.Tx) error) error {
	if o.Service == nil {
		return problem.New(problem.UnsupportedOp, "This server has no managed instance.")
	}
	// a connector that knows no map-group copy (a test double) has the system database where ServiceConn reaches it
	copier, isCopier := o.Service.(interface {
		MapGroupCopyConn(ctx context.Context, db string) (*pgx.Conn, bool, error)
	})
	if !isCopier {
		return o.asService(ctx, sysdb.Database, f)
	}
	c, ok, err := copier.MapGroupCopyConn(ctx, sysdb.Database)
	if !ok {
		return o.asService(ctx, sysdb.Database, f)
	}
	if errors.Is(err, cluster.ErrNoMapGroupInstance) {
		// this server holds no copy of the map group: the record cannot be read here by design, so the other checks of the push stand (ADR 0078)
		return credsvc.ErrRecordsNotHosted
	}
	if err != nil {
		return connectProblem(err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return inTx(ctx, c, f)
}
