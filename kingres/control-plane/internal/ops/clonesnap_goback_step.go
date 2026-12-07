// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The kinds of POST /clone/step of a going back to a snapshot (design 13.3): swap (step 6 and the revert of a swap), carry (step 7, a form of props) and endstandby
// (step 8). Like every kind they name the instance, validate every name as an identifier, refuse the protected databases and act only on databases that carry the markers of
// their own names and that the service role owns.

// ErrNotStandby is the answer of endstandby for an instance that is not in recovery.
var ErrNotStandby = errors.New("this instance is not a standby")

// snapshotTemplateName checks the name of a database that a going back by copy may use as the template of a copy: a snapshot.
func snapshotTemplateName(name string) error {
	if !dbNameRE.MatchString(name) || protectedDB[name] || !strings.HasPrefix(name, importdb.SnapshotPrefix) {
		return fmt.Errorf("%w: the template must be a snapshot", ErrCloneStep)
	}
	return nil
}

// swapNames checks the three names of a swap: the live name is a client's, Incoming is a snapshot or a copy of one, Before is a snapshot name.
func swapNames(req clonesnap.StepRequest) error {
	p := req.Params
	if !dbNameRE.MatchString(req.Database) || protectedDB[req.Database] || importdb.HasPrefix(req.Database) {
		return fmt.Errorf("%w: this is not a name a live database can have", ErrCloneStep)
	}
	if err := privateCopyName(p.Incoming); err != nil {
		return err
	}
	if !strings.HasPrefix(p.Incoming, importdb.SnapshotPrefix) && !strings.HasPrefix(p.Incoming, importdb.ClonePrefix) {
		return fmt.Errorf("%w: the incoming database must be a snapshot or a copy of one", ErrCloneStep)
	}
	if err := snapshotTemplateName(p.Before); err != nil {
		return err
	}
	if p.Incoming == p.Before {
		return fmt.Errorf("%w: the incoming and the kept database are the same", ErrCloneStep)
	}
	if p.Task < 1 || !nonceFormat(p.Nonce) || p.OrigLimit == nil || *p.OrigLimit < -1 {
		return fmt.Errorf("%w: the swap needs the task, the nonce and the original connection limit of the closure", ErrCloneStep)
	}
	return nil
}

// stepSwap is the swap of the names of 13.3 step 6 and its reversal. Forward: the live database (closed by the stamp of this closure) is renamed to Before, hidden, marked
// and given to the service role; Incoming takes the live name, accepts connections with the limit 0 and carries the stamp, so that the closure's own opening (the original
// limit and comment of the old live database) finishes it. Everything is one transaction. A swap that was made already is read as done.
func (o *Ops) stepSwap(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	if err := swapNames(req); err != nil {
		return clonesnap.StepResult{}, err
	}
	p := req.Params
	forward := false
	switch p.Direction {
	case clonesnap.SwapForward:
		forward = true
	case clonesnap.SwapBack:
	default:
		return clonesnap.StepResult{}, fmt.Errorf("%w: the direction of the swap is not valid", ErrCloneStep)
	}
	stamp := clonesnap.FormatStamp(clonesnap.Stamp{Task: p.Task, Nonce: p.Nonce, OrigLimit: *p.OrigLimit})
	liveSt, err := databaseStateOf(ctx, c, req.Database)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	inSt, err := databaseStateOf(ctx, c, p.Incoming)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	beSt, err := databaseStateOf(ctx, c, p.Before)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	var origOwner string
	if p.Props != nil {
		origOwner = p.Props.Owner
	}
	live, in, be := sqlx.MustIdent(req.Database), sqlx.MustIdent(p.Incoming), sqlx.MustIdent(p.Before)
	var self string
	if err := c.QueryRow(ctx, `SELECT current_user::pg_catalog.text`).Scan(&self); err != nil {
		return clonesnap.StepResult{}, err
	}
	svc, err := sqlx.NewIdent(self)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	var stmts []*sqlx.Builder
	if forward {
		if beSt.Exists && beSt.Comment == importdb.Marker(p.Before) && beSt.ServiceOwned && liveSt.Exists && !inSt.Exists {
			return clonesnap.StepResult{Primary: true}, nil // done by an earlier run
		}
		switch {
		case !liveSt.Exists || liveSt.Comment != stamp:
			return clonesnap.StepResult{}, errors.New("the live database is not closed by this closure")
		case !inSt.Exists || inSt.Comment != importdb.Marker(p.Incoming) || !inSt.ServiceOwned:
			return clonesnap.StepResult{}, errors.New("the incoming database does not carry its marker or is not owned by the service role")
		case beSt.Exists:
			return clonesnap.StepResult{}, errDatabaseExists
		}
		stmts = []*sqlx.Builder{
			stmt().Text("ALTER DATABASE").ID(live).Text("RENAME TO").ID(be),
			stmt().Text("ALTER DATABASE").ID(be).Text("OWNER TO").ID(svc),
			stmt().Text("ALTER DATABASE").ID(be).Text("ALLOW_CONNECTIONS false CONNECTION LIMIT 0"),
			stmt().Text("COMMENT ON DATABASE").ID(be).Text("IS").Lit(importdb.Marker(p.Before)),
			stmt().Text("ALTER DATABASE").ID(in).Text("RENAME TO").ID(live),
			stmt().Text("ALTER DATABASE").ID(live).Text("ALLOW_CONNECTIONS true CONNECTION LIMIT 0"),
			stmt().Text("COMMENT ON DATABASE").ID(live).Text("IS").Lit(stamp),
		}
	} else {
		if inSt.Exists && inSt.Comment == importdb.Marker(p.Incoming) && !beSt.Exists {
			return clonesnap.StepResult{Primary: true}, nil // reverted already
		}
		switch {
		case !liveSt.Exists || liveSt.Comment != stamp:
			return clonesnap.StepResult{}, errors.New("the live database is not the one this swap made")
		case !beSt.Exists || beSt.Comment != importdb.Marker(p.Before) || !beSt.ServiceOwned:
			return clonesnap.StepResult{}, errors.New("the kept database does not carry its marker or is not owned by the service role")
		case inSt.Exists:
			return clonesnap.StepResult{}, errDatabaseExists
		case origOwner == "":
			return clonesnap.StepResult{}, fmt.Errorf("%w: the owner of the old live database is needed to put it back", ErrCloneStep)
		}
		owner, err := sqlx.NewIdent(origOwner)
		if err != nil {
			return clonesnap.StepResult{}, err
		}
		stmts = []*sqlx.Builder{
			stmt().Text("ALTER DATABASE").ID(live).Text("RENAME TO").ID(in),
			stmt().Text("ALTER DATABASE").ID(in).Text("OWNER TO").ID(svc),
			stmt().Text("ALTER DATABASE").ID(in).Text("ALLOW_CONNECTIONS false CONNECTION LIMIT 0"),
			stmt().Text("COMMENT ON DATABASE").ID(in).Text("IS").Lit(importdb.Marker(p.Incoming)),
			stmt().Text("ALTER DATABASE").ID(be).Text("RENAME TO").ID(live),
			stmt().Text("ALTER DATABASE").ID(live).Text("OWNER TO").ID(owner),
			stmt().Text("ALTER DATABASE").ID(live).Text("ALLOW_CONNECTIONS true CONNECTION LIMIT 0"),
			stmt().Text("COMMENT ON DATABASE").ID(live).Text("IS").Lit(stamp),
		}
	}
	var last error
	for attempt := 0; attempt < 40; attempt++ {
		// The sessions of the live database are ended (the service role's own included: a rename needs none); one that came back makes the statement fail with 55006, the
		// transaction is rolled back and the whole swap is tried again.
		if _, err := c.Exec(ctx, `SELECT pg_catalog.pg_terminate_backend(pid) FROM pg_catalog.pg_stat_activity WHERE datname = $1::pg_catalog.text AND pid <> pg_catalog.pg_backend_pid()`, req.Database); err != nil {
			return clonesnap.StepResult{}, err
		}
		last = swapTx(ctx, c, stmts)
		var pe *pgconn.PgError
		if last == nil || !errors.As(last, &pe) || pe.Code != "55006" {
			break
		}
		select {
		case <-ctx.Done():
			return clonesnap.StepResult{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	if last != nil {
		return clonesnap.StepResult{}, last
	}
	return clonesnap.StepResult{Primary: true, Renamed: true}, nil
}

// swapTxHook is called by a test before each statement of a swap (its index): an error stops the swap there, to show that the statements are one transaction.
var swapTxHook func(i int) error

// swapTx runs the statements of a swap in one transaction.
func swapTx(ctx context.Context, c *pgx.Conn, stmts []*sqlx.Builder) error {
	tx, err := c.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for i, s := range stmts {
		if h := swapTxHook; h != nil {
			if err := h(i); err != nil {
				return err
			}
		}
		if err := run(ctx, tx, s); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// stepCarry is 13.3 step 7: the owner, the exact ACL and the settings of the old live database go onto the database that took the name. It acts only on a database that
// carries the stamp of this closure, and every part is idempotent.
func (o *Ops) stepCarry(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	p, pr := req.Params, req.Params.Props
	if !dbNameRE.MatchString(req.Database) || protectedDB[req.Database] || importdb.HasPrefix(req.Database) {
		return clonesnap.StepResult{}, fmt.Errorf("%w: this database name cannot be changed", ErrCloneStep)
	}
	if p.Task < 1 || !nonceFormat(p.Nonce) || p.OrigLimit == nil || *p.OrigLimit < -1 || pr.Owner == "" {
		return clonesnap.StepResult{}, fmt.Errorf("%w: carrying the properties needs the closure and the owner", ErrCloneStep)
	}
	st, err := databaseStateOf(ctx, c, req.Database)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	if !st.Exists || st.Comment != clonesnap.FormatStamp(clonesnap.Stamp{Task: p.Task, Nonce: p.Nonce, OrigLimit: *p.OrigLimit}) {
		return clonesnap.StepResult{}, errors.New("the database is not closed by this closure")
	}
	db, err := sqlx.NewIdent(req.Database)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	owner, err := sqlx.NewIdent(pr.Owner)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	if st.Owner != pr.Owner {
		if err := run(ctx, c, stmt().Text("ALTER DATABASE").ID(db).Text("OWNER TO").ID(owner)); err != nil {
			return clonesnap.StepResult{}, err
		}
	}
	if pr.GrantsExact {
		// The old ACL was explicit: the new database gets exactly it (a database that never had one keeps the default).
		if err := run(ctx, c, stmt().Text("REVOKE ALL ON DATABASE").ID(db).Text("FROM PUBLIC")); err != nil {
			return clonesnap.StepResult{}, err
		}
		for _, g := range pr.Grants {
			if err := o.grantOn(ctx, c, db, g); err != nil {
				return clonesnap.StepResult{}, err
			}
		}
	}
	for _, s := range pr.Settings {
		if err := setOn(ctx, c, db, s); err != nil {
			return clonesnap.StepResult{}, err
		}
	}
	return clonesnap.StepResult{Primary: true}, nil
}

// readerConn opens the service connection of endstandby to the named instance of this server, whatever its role.
func (o *Ops) readerConn(ctx context.Context, instanceID int) (*pgx.Conn, error) {
	if o.cloneConnOverride != nil {
		return o.cloneConnOverride(ctx, instanceID, "postgres")
	}
	if o.Local == nil || o.Local.Manager() == nil {
		return nil, ErrNotStandby
	}
	for _, li := range o.Local.LocalInstances() {
		if li.ID == instanceID && !li.Unfinished && li.Port != 0 {
			return o.Local.InstanceConn(ctx, instanceID, "postgres")
		}
	}
	return nil, ErrNotStandby
}

// stepEndReaders ends the sessions of the standbys that are bound to the database of the oid (13.3 step 8): a rename replays on a standby without ending them, so a reader
// would stay bound to the old oid and read the discarded data for ever. With an instance it acts on that instance, with the instance 0 on every standby instance of this
// server; it acts only on an instance that is in recovery and ends no session of another database.
func (o *Ops) stepEndReaders(ctx context.Context, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	if req.Params.ReaderOid == 0 {
		return clonesnap.StepResult{}, fmt.Errorf("%w: the oid of the database is needed", ErrCloneStep)
	}
	ids := []int{req.Instance}
	all := req.Instance == 0
	if all {
		ids = nil
		if o.Local != nil && o.Local.Manager() != nil {
			for _, li := range o.Local.LocalInstances() {
				if !li.Role.Writable() && !li.Unfinished && li.Port != 0 && int32(li.Role.Group) == req.Params.ReaderGroup {
					ids = append(ids, li.ID)
				}
			}
		}
	}
	var res clonesnap.StepResult
	for _, id := range ids {
		n, err := o.endReadersOn(ctx, id, req.Params.ReaderOid)
		if err != nil {
			return res, err
		}
		res.SessionsEnded += n
	}
	return res, nil
}

func (o *Ops) endReadersOn(ctx context.Context, id int, oid uint32) (int, error) {
	c, err := o.readerConn(ctx, id)
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var recovery bool
	if err := c.QueryRow(ctx, `SELECT pg_catalog.pg_is_in_recovery()`).Scan(&recovery); err != nil {
		return 0, err
	}
	if !recovery {
		return 0, ErrNotStandby
	}
	var n int
	err = c.QueryRow(ctx, `SELECT pg_catalog.count(pg_catalog.pg_terminate_backend(a.pid))::pg_catalog.int4 FROM pg_catalog.pg_stat_activity a
		WHERE a.datid = $1::pg_catalog.oid AND a.pid <> pg_catalog.pg_backend_pid() AND a.backend_type = 'client backend'`, oid).Scan(&n)
	return n, err
}
