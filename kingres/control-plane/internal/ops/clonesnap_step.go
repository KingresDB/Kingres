// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The server side of the internal call POST /clone/step (design section 18), for the kinds of the closure engine: one operation of the quiet state of a database on
// one named instance of this server. A request names the instance (R7: a server can run two primaries after a failover), the database and a closed set of parameters; no
// kind takes SQL text or a path. The destructive kinds are fenced by the internal API (a read-only kind is not).

// ErrNotPrimary is the answer for an instance that this server does not run as a primary (409 not_primary): the task then stops with layout_changed (8.3).
var ErrNotPrimary = errors.New("this server does not run that instance as a primary")

// ErrCloneStep is a request that no kind accepts (400).
var ErrCloneStep = errors.New("the request of the step is not valid")

// closureRounds bounds the rounds of ending sessions (the loop of withdrawLocal, R8), and closurePause is the time between the end and the look.
const (
	closureRounds = 60
)

var closurePause = 100 * time.Millisecond

// closureRoundHook is called by a test at the start of each round of ending sessions (the round number): it stands in for a session that was in its start-up when the
// door closed and that shows up after a round that found none.
var closureRoundHook func(ctx context.Context, round int)

// ownGIDRE is the form of the global identifier of a distributed transaction of the sharding extension; any other prepared transaction is a user's. The extension makes three
// forms (recovery.c): kingres_h<origin group>_<timeline>_... (the one of 0.5 and later, with a tag), kingres_g<origin group>_... and kingres_<origin node>_... (0.4 and older).
// The tag is not checked here: a name of this form that a user made is waited for until the time given and then reported as not resolved, which is retryable.
var ownGIDRE = regexp.MustCompile(`^kingres_[hg]?[0-9]+_`)

// cloneConn opens the service connection of a step to database db on the named instance: the instance must be one this server runs as a primary.
func (o *Ops) cloneConn(ctx context.Context, instanceID int, db string) (*pgx.Conn, error) {
	if o.cloneConnOverride != nil {
		return o.cloneConnOverride(ctx, instanceID, db)
	}
	if o.Local == nil || o.Local.Manager() == nil {
		return nil, ErrNotPrimary
	}
	for _, li := range o.Local.LocalInstances() {
		if li.ID == instanceID {
			if !li.Role.Writable() || li.Unfinished || li.Port == 0 {
				return nil, ErrNotPrimary
			}
			return o.Local.InstanceConn(ctx, instanceID, db)
		}
	}
	return nil, ErrNotPrimary
}

// CloneStepLocal runs one kind of POST /clone/step on this server.
func (o *Ops) CloneStepLocal(ctx context.Context, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	if !clonesnap.KnownStep(req.Kind) {
		return clonesnap.StepResult{}, fmt.Errorf("%w: unknown kind", ErrCloneStep)
	}
	if req.Kind != clonesnap.StepStamps && req.Kind != clonesnap.StepListPrivate && (!dbNameRE.MatchString(req.Database) || protectedDB[req.Database]) {
		return clonesnap.StepResult{}, fmt.Errorf("%w: this database name cannot be closed", ErrCloneStep)
	}
	if req.Kind == clonesnap.StepEndReaders {
		return o.stepEndReaders(ctx, req)
	}
	c, err := o.cloneConn(ctx, req.Instance, "postgres")
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var recovery bool
	if err := c.QueryRow(ctx, `SELECT pg_catalog.pg_is_in_recovery()`).Scan(&recovery); err != nil {
		return clonesnap.StepResult{}, err
	}
	if recovery {
		return clonesnap.StepResult{}, ErrNotPrimary
	}
	switch req.Kind {
	case clonesnap.StepInspect:
		r, err := inspectDatabase(ctx, c, req.Database)
		if err == nil && r.Exists && req.Params.WithProps {
			err = readProps(ctx, c, req.Database, &r)
		}
		return r, err
	case clonesnap.StepStamps:
		return listStamps(ctx, c)
	case clonesnap.StepListPrivate:
		return listPrivateClones(ctx, c)
	case clonesnap.StepDoor:
		return o.stepDoor(ctx, c, req)
	case clonesnap.StepQuiet:
		return o.stepQuiet(ctx, c, req)
	case clonesnap.StepEnd:
		return o.stepEnd(ctx, c, req)
	case clonesnap.StepOpen:
		return o.stepOpen(ctx, c, req)
	default:
		return o.stepCloneKinds(ctx, c, req)
	}
}

// inspectDatabase reads the state of db on the instance of c (a connection to the database postgres): the original connection limit and comment, the sessions, the
// workers, the prepared transactions, the superusers that can log in and the size.
func inspectDatabase(ctx context.Context, c *pgx.Conn, db string) (clonesnap.StepResult, error) {
	r := clonesnap.StepResult{Primary: true, Prepared: []clonesnap.Prepared{}, Superusers: []string{}}
	err := c.QueryRow(ctx, `SELECT d.datconnlimit::pg_catalog.int4, d.datallowconn, pg_catalog.shobj_description(d.oid, 'pg_database')::pg_catalog.text, pg_catalog.pg_database_size(d.oid)::pg_catalog.int8, d.oid
		FROM pg_catalog.pg_database d WHERE d.datname = $1::pg_catalog.text::pg_catalog.name`, db).Scan(&r.ConnLimit, &r.AllowConn, &r.Comment, &r.Size, &r.Oid)
	if errors.Is(err, pgx.ErrNoRows) {
		return clonesnap.StepResult{Primary: true, Prepared: []clonesnap.Prepared{}, Superusers: []string{}}, nil
	}
	if err != nil {
		return r, err
	}
	r.Exists = true
	if r.Comment != nil {
		if s, ok := clonesnap.ParseStamp(*r.Comment); ok {
			r.Stamp = &s
		}
	}
	if err := c.QueryRow(ctx, `SELECT coalesce(pg_catalog.array_agg(n ORDER BY n), '{}'::pg_catalog.text[]) FROM (
		SELECT s.slot_name::pg_catalog.text AS n FROM pg_catalog.pg_replication_slots s WHERE s.slot_type = 'logical' AND s.database = $1::pg_catalog.text::pg_catalog.name
		UNION ALL
		SELECT 'subscription ' || u.subname::pg_catalog.text FROM pg_catalog.pg_subscription u WHERE u.subdbid = $2::pg_catalog.oid) q`, db, r.Oid).Scan(&r.LogicalSlots); err != nil {
		return r, err
	}
	if err := c.QueryRow(ctx, `SELECT
		pg_catalog.count(*) FILTER (WHERE a.backend_type = 'client backend' AND a.usename IS DISTINCT FROM current_user)::pg_catalog.int4,
		pg_catalog.count(*) FILTER (WHERE a.backend_type = 'client backend' AND a.usename IS NOT DISTINCT FROM current_user)::pg_catalog.int4,
		pg_catalog.count(*) FILTER (WHERE a.backend_type <> 'client backend')::pg_catalog.int4
		FROM pg_catalog.pg_stat_activity a WHERE a.datname = $1::pg_catalog.text AND a.pid <> pg_catalog.pg_backend_pid()`, db).Scan(&r.Sessions, &r.ServiceSessions, &r.Workers); err != nil {
		return r, err
	}
	rows, err := c.Query(ctx, `SELECT gid::pg_catalog.text, owner::pg_catalog.text, pg_catalog.floor(pg_catalog.date_part('epoch', pg_catalog.clock_timestamp() - prepared))::pg_catalog.int8
		FROM pg_catalog.pg_prepared_xacts WHERE database = $1::pg_catalog.text ORDER BY gid`, db)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var p clonesnap.Prepared
		if err := rows.Scan(&p.GID, &p.Owner, &p.AgeSeconds); err != nil {
			rows.Close()
			return r, err
		}
		p.Ours = ownGIDRE.MatchString(p.GID)
		r.Prepared = append(r.Prepared, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return r, err
	}
	su, err := c.Query(ctx, `SELECT rolname::pg_catalog.text FROM pg_catalog.pg_roles WHERE rolsuper AND rolcanlogin AND rolname <> current_user ORDER BY rolname`)
	if err != nil {
		return r, err
	}
	for su.Next() {
		var n string
		if err := su.Scan(&n); err != nil {
			su.Close()
			return r, err
		}
		r.Superusers = append(r.Superusers, n)
	}
	su.Close()
	return r, su.Err()
}

// listStamps lists the databases of the instance that carry a closure stamp (the startup scan, 9.1).
func listStamps(ctx context.Context, c *pgx.Conn) (clonesnap.StepResult, error) {
	r := clonesnap.StepResult{Primary: true, Prepared: []clonesnap.Prepared{}, Superusers: []string{}}
	rows, err := c.Query(ctx, `SELECT d.datname::pg_catalog.text, pg_catalog.shobj_description(d.oid, 'pg_database')::pg_catalog.text, d.datconnlimit::pg_catalog.int4
		FROM pg_catalog.pg_database d WHERE pg_catalog.shobj_description(d.oid, 'pg_database') LIKE 'kingres-closure:%' ORDER BY d.datname`)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, comment string
		var lim int
		if err := rows.Scan(&name, &comment, &lim); err != nil {
			return r, err
		}
		if s, ok := clonesnap.ParseStamp(comment); ok {
			r.Stamped = append(r.Stamped, clonesnap.StampedDatabase{Name: name, Stamp: s, ConnLimit: lim})
		}
	}
	return r, rows.Err()
}

// stepDoor is phase A on one group: the stamp and the connection limit 0 in one transaction (P9: every ordinary role is refused at once), then the sessions of every role
// but the service role are ended in rounds until two rounds in a row find none. A second call of the same closure finds its own stamp and goes on to the sessions.
func (o *Ops) stepDoor(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	p := req.Params
	if p.Task < 1 || !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(p.Nonce) || p.OrigLimit == nil || *p.OrigLimit < -1 {
		return clonesnap.StepResult{}, fmt.Errorf("%w: the door needs the task, the nonce and the original connection limit", ErrCloneStep)
	}
	cur, err := inspectDatabase(ctx, c, req.Database)
	if err != nil {
		return cur, err
	}
	if !cur.Exists {
		return cur, fmt.Errorf("the database does not exist on this instance")
	}
	want := clonesnap.Stamp{Task: p.Task, Nonce: p.Nonce, OrigLimit: *p.OrigLimit}
	switch {
	case cur.Stamp != nil && *cur.Stamp != want:
		return cur, fmt.Errorf("the database is closed by another closure (task %d)", cur.Stamp.Task)
	case cur.Stamp == nil && cur.ConnLimit != *p.OrigLimit:
		return cur, fmt.Errorf("the connection limit of the database changed since it was read (%d, read as %d)", cur.ConnLimit, *p.OrigLimit)
	case cur.Stamp == nil:
		db, err := sqlx.NewIdent(req.Database)
		if err != nil {
			return cur, err
		}
		tx, err := c.Begin(ctx)
		if err != nil {
			return cur, err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := run(ctx, tx, stmt().Text("ALTER DATABASE").ID(db).Text("CONNECTION LIMIT 0")); err != nil {
			return cur, err
		}
		if err := run(ctx, tx, stmt().Text("COMMENT ON DATABASE").ID(db).Text("IS").Lit(clonesnap.FormatStamp(want))); err != nil {
			return cur, err
		}
		if err := tx.Commit(ctx); err != nil {
			return cur, err
		}
	}
	ended, rounds, err := endSessions(ctx, c, req.Database, false)
	if err != nil {
		return cur, err
	}
	r, err := inspectDatabase(ctx, c, req.Database)
	r.SessionsEnded, r.Rounds = ended, rounds
	return r, err
}

// endSessions ends the sessions of db in rounds until two rounds in a row find none left. includeService also ends the sessions of the service role (phase C: PostgreSQL
// refuses to copy a database with any session in it); the door leaves them (the failover and the registration of standbys open the source throughout, R26).
func endSessions(ctx context.Context, c *pgx.Conn, db string, includeService bool) (ended, rounds int, err error) {
	quiet := 0
	for i := 0; i < closureRounds; i++ {
		if h := closureRoundHook; h != nil {
			h(ctx, i)
		}
		rounds++
		var n int
		if err := c.QueryRow(ctx, `SELECT pg_catalog.count(pg_catalog.pg_terminate_backend(a.pid))::pg_catalog.int4 FROM pg_catalog.pg_stat_activity a
			WHERE a.datname = $1::pg_catalog.text AND a.pid <> pg_catalog.pg_backend_pid() AND a.backend_type = 'client backend' AND ($2 OR a.usename IS DISTINCT FROM current_user)`, db, includeService).Scan(&n); err != nil {
			return ended, rounds, err
		}
		ended += n
		select {
		case <-ctx.Done():
			return ended, rounds, ctx.Err()
		case <-time.After(closurePause):
		}
		var left int
		if err := c.QueryRow(ctx, `SELECT pg_catalog.count(*)::pg_catalog.int4 FROM pg_catalog.pg_stat_activity a
			WHERE a.datname = $1::pg_catalog.text AND a.pid <> pg_catalog.pg_backend_pid() AND a.backend_type = 'client backend' AND ($2 OR a.usename IS DISTINCT FROM current_user)`, db, includeService).Scan(&left); err != nil {
			return ended, rounds, err
		}
		if left == 0 {
			quiet++
			if quiet >= 2 {
				return ended, rounds, nil
			}
			continue
		}
		quiet = 0
	}
	return ended, rounds, errors.New("sessions of the database remain after the rounds that end them")
}

// stepEnd is the repeat of phase C: it ends every session of the database (the service role's too) and the background workers, and reads the state again. A single round;
// the leader repeats it until the group is quiet or clone.quietSeconds is over.
func (o *Ops) stepEnd(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	if _, err := c.Exec(ctx, `SELECT pg_catalog.pg_terminate_backend(a.pid) FROM pg_catalog.pg_stat_activity a WHERE a.datname = $1::pg_catalog.text AND a.pid <> pg_catalog.pg_backend_pid()`, req.Database); err != nil {
		return clonesnap.StepResult{}, err
	}
	select {
	case <-ctx.Done():
		return clonesnap.StepResult{}, ctx.Err()
	case <-time.After(closurePause):
	}
	return inspectDatabase(ctx, c, req.Database)
}

// stepQuiet is phase B on one group: it resolves the prepared transactions of the extension through this instance and waits at most WaitSeconds for them to go. A prepared
// transaction that is not the extension's is reported and never touched (rule 3).
func (o *Ops) stepQuiet(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	wait := time.Duration(req.Params.WaitSeconds) * time.Second
	if req.Params.WaitSeconds < 0 || wait > time.Hour {
		return clonesnap.StepResult{}, fmt.Errorf("%w: the wait is not valid", ErrCloneStep)
	}
	deadline := time.Now().Add(wait)
	resolved := 0
	for {
		r, err := inspectDatabase(ctx, c, req.Database)
		if err != nil {
			return r, err
		}
		ours := 0
		for _, p := range r.Prepared {
			if p.Ours {
				ours++
			}
		}
		if ours == 0 || !r.Exists {
			r.Resolved = resolved
			return r, nil
		}
		n, err := o.recoverPrepared(ctx, req.Instance, req.Database)
		if err != nil {
			return r, err
		}
		resolved += n
		if time.Now().After(deadline) {
			r, err = inspectDatabase(ctx, c, req.Database)
			r.Resolved = resolved
			return r, err
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// recoverPrepared calls kingres.recover_prepared_transactions() in the database through this instance, after the schema trust check; a database without the extension has
// nothing to resolve.
func (o *Ops) recoverPrepared(ctx context.Context, instanceID int, db string) (int, error) {
	d, err := o.cloneConn(ctx, instanceID, db)
	if err != nil {
		return 0, err
	}
	defer func() { _ = d.Close(context.WithoutCancel(ctx)) }()
	var n int
	err = inTx(ctx, d, func(tx pgx.Tx) error {
		info, err := extPresent(ctx, tx, extguard.Shard)
		if err != nil || !info.Present {
			return err
		}
		return tx.QueryRow(ctx, `SELECT kingres.recover_prepared_transactions()::pg_catalog.int4`).Scan(&n)
	})
	return n, err
}

// stepOpen is phase D on one group: the original connection limit and comment go back, and the state is read back. It acts only on a database that carries the stamp of
// this closure (task and nonce), or, when the stamp names no closure that this call knows (the reopen of a stamp whose row is lost, 9.1), the stamp the caller read; a
// database with another closure's stamp is refused, and a database with no stamp is left as it is (an administrator's own limit is never touched, 9.2).
func (o *Ops) stepOpen(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	p := req.Params
	if p.Task < 1 || p.Nonce == "" || p.OrigLimit == nil || *p.OrigLimit < -1 {
		return clonesnap.StepResult{}, fmt.Errorf("%w: the opening needs the task, the nonce and the original connection limit", ErrCloneStep)
	}
	cur, err := inspectDatabase(ctx, c, req.Database)
	if err != nil || !cur.Exists {
		return cur, err
	}
	want := clonesnap.Stamp{Task: p.Task, Nonce: p.Nonce, OrigLimit: *p.OrigLimit}
	if cur.Stamp == nil {
		return cur, nil // already open (or never closed by a closure): nothing to put back
	}
	if *cur.Stamp != want {
		return cur, fmt.Errorf("the database is closed by another closure (task %d)", cur.Stamp.Task)
	}
	db, err := sqlx.NewIdent(req.Database)
	if err != nil {
		return cur, err
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		return cur, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := run(ctx, tx, stmt().Text("ALTER DATABASE").ID(db).Text("CONNECTION LIMIT").Text(sqlx.Fixed(strconv.Itoa(*p.OrigLimit)))); err != nil {
		return cur, err
	}
	b := stmt().Text("COMMENT ON DATABASE").ID(db).Text("IS")
	if p.Comment != nil {
		b.Lit(*p.Comment)
	} else {
		b.Text("NULL")
	}
	if err := run(ctx, tx, b); err != nil {
		return cur, err
	}
	if err := tx.Commit(ctx); err != nil {
		return cur, err
	}
	return inspectDatabase(ctx, c, req.Database)
}
