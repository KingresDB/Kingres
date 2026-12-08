// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The kinds of POST /clone/step that act on a private copy (design sections 10.2 and 18): copy, cancelcopy, drop-private, rename, catalog and props. Every one of them
// names the instance, validates every name as an identifier, refuses the protected databases, and acts only on a database that carries the marker of its own name and that
// the service role owns (the rule of the import); none takes a path, a program name or SQL text.

// copyApplicationPrefix names the session of a copy, so that cancelcopy finds the backend of the statement by the name of the private database and not by a pid that would
// have to cross the wire.
const copyApplicationPrefix = "kingres-copy:"

// cloneSettingNameRE is a setting name that ALTER DATABASE ... SET takes (a plain name or one of an extension, with one dot).
var cloneSettingNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}(\.[a-z_][a-z0-9_]{0,62})?$`)

// allowedDatabasePrivileges are the privileges of a database that a copy carries.
var allowedDatabasePrivileges = map[string]bool{"CONNECT": true, "CREATE": true, "TEMPORARY": true}

// privateCopyName checks the name of a private database that a clone, a snapshot or a transfer makes (an import has its own task).
func privateCopyName(name string) error {
	if !dbNameRE.MatchString(name) || protectedDB[name] || !importdb.HasPrefix(name) || strings.HasPrefix(name, importdb.Prefix) {
		return fmt.Errorf("%w: this is not the name of a private copy", ErrCloneStep)
	}
	return nil
}

// finalCopyName checks the name a private copy is given (a name of a client).
func finalCopyName(name string) error {
	if !dbNameRE.MatchString(name) || protectedDB[name] || importdb.HasPrefix(name) {
		return fmt.Errorf("%w: this is not a name a database can be given", ErrCloneStep)
	}
	return nil
}

// stepCloneKinds runs the kinds of this file on the instance of c (a connection to the database postgres).
func (o *Ops) stepCloneKinds(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	switch req.Kind {
	case clonesnap.StepCopy:
		return o.stepCopy(ctx, c, req)
	case clonesnap.StepCancelCopy:
		return stepCancelCopy(ctx, c, req)
	case clonesnap.StepDropPrivate:
		return o.stepDropPrivate(ctx, c, req)
	case clonesnap.StepRename:
		return o.stepRename(ctx, c, req)
	case clonesnap.StepCatalog:
		return o.stepCatalog(ctx, req)
	case clonesnap.StepProps:
		return o.stepProps(ctx, c, req)
	case clonesnap.StepSwap:
		return o.stepSwap(ctx, c, req)
	case clonesnap.StepEmpty:
		return o.stepEmpty(ctx, c, req)
	}
	return clonesnap.StepResult{}, fmt.Errorf("%w: unknown kind", ErrCloneStep)
}

// stepCopy is phase C on one group: CREATE DATABASE <private> TEMPLATE <database> with the strategy and the file copy method, then the marker and the door (no connection)
// on the copy. A private database that is there already and carries the marker is an earlier, finished run of this call (PostgreSQL removes a copy that failed), so the
// call is idempotent. A source that PostgreSQL finds in use (55006: a session or a worker came in) has its sessions ended and the statement repeated for WaitSeconds.
func (o *Ops) stepCopy(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	p := req.Params
	if err := privateCopyName(p.Private); err != nil {
		return clonesnap.StepResult{}, err
	}
	var strategy string
	switch p.Strategy {
	case clonesnap.StrategyFileCopy:
		strategy = "file_copy"
	case clonesnap.StrategyWalLog:
		strategy = "wal_log"
	default:
		return clonesnap.StepResult{}, fmt.Errorf("%w: the strategy is not valid", ErrCloneStep)
	}
	switch p.Method {
	case "", clonesnap.MethodCopy, clonesnap.MethodClone:
	default:
		return clonesnap.StepResult{}, fmt.Errorf("%w: the file copy method is not valid", ErrCloneStep)
	}
	if p.WaitSeconds < 0 || p.WaitSeconds > 3600 {
		return clonesnap.StepResult{}, fmt.Errorf("%w: the wait is not valid", ErrCloneStep)
	}
	// A copy that takes a snapshot as its template (a going back by copy, 13.3) refuses any other source, so that a fenced call cannot copy a live database that is open; the
	// copy is created closed.
	if p.Connectable && (!p.FromSnapshot || !strings.HasPrefix(p.Private, importdb.ClonePrefix)) {
		return clonesnap.StepResult{}, fmt.Errorf("%w: only the copy of a clone from a snapshot is connectable", ErrCloneStep)
	}
	if p.FromSnapshot {
		if err := snapshotTemplateName(req.Database); err != nil {
			return clonesnap.StepResult{}, err
		}
		st, err := databaseStateOf(ctx, c, req.Database)
		if err != nil {
			return clonesnap.StepResult{}, err
		}
		if !st.Exists || st.Comment != importdb.Marker(req.Database) || !st.ServiceOwned {
			return clonesnap.StepResult{}, errors.New("the template is not a snapshot of this cluster")
		}
	}
	marker := importdb.Marker(p.Private)
	if st, err := databaseStateOf(ctx, c, p.Private); err != nil {
		return clonesnap.StepResult{}, err
	} else if st.Exists {
		if st.Comment != marker || !st.ServiceOwned {
			return clonesnap.StepResult{}, errDatabaseExists
		}
		return inspectDatabase(ctx, c, p.Private)
	}
	src, err := sqlx.NewIdent(req.Database)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	dst, err := sqlx.NewIdent(p.Private)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	var pid int
	if err := c.QueryRow(ctx, `SELECT pg_catalog.pg_backend_pid()::pg_catalog.int4`).Scan(&pid); err != nil {
		return clonesnap.StepResult{}, err
	}
	if _, err := c.Exec(ctx, `SELECT pg_catalog.set_config('application_name', $1::pg_catalog.text, false)`, copyApplicationPrefix+p.Private); err != nil {
		return clonesnap.StepResult{}, err
	}
	if p.Method != "" {
		// The setting is made for this session only; a build that does not offer the method answers with an error and the copy does not start.
		if _, err := c.Exec(ctx, `SELECT pg_catalog.set_config('file_copy_method', $1::pg_catalog.text, false)`, p.Method); err != nil {
			return clonesnap.StepResult{}, err
		}
	}
	deadline := time.Now().Add(time.Duration(p.WaitSeconds) * time.Second)
	for {
		create := stmt().Text("CREATE DATABASE").ID(dst).Text("TEMPLATE").ID(src).Text("STRATEGY").Text(sqlx.Fixed(strategy))
		if (p.FromSnapshot && !p.Connectable) || strings.HasPrefix(p.Private, importdb.SnapshotPrefix) {
			// A snapshot is hidden from the first instant: nobody may connect to it, the service role included (12.1, rule 8).
			create = create.Text("ALLOW_CONNECTIONS false")
		}
		err := run(ctx, c, create.Text("CONNECTION LIMIT 0"))
		var pe *pgconn.PgError
		if err == nil {
			break
		}
		if !errors.As(err, &pe) || pe.Code != "55006" || time.Now().After(deadline) {
			return clonesnap.StepResult{}, err
		}
		// A session or a worker that came in after the last look: end it and try again (the retry of phase C).
		if _, err := c.Exec(ctx, `SELECT pg_catalog.pg_terminate_backend(a.pid) FROM pg_catalog.pg_stat_activity a WHERE a.datname = $1::pg_catalog.text AND a.pid <> pg_catalog.pg_backend_pid()`, req.Database); err != nil {
			return clonesnap.StepResult{}, err
		}
		select {
		case <-ctx.Done():
			return clonesnap.StepResult{}, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	// The marker goes on at once: a copy that cannot be marked is dropped again here, so that no database of the private name is left that no task can recognise.
	if err := run(ctx, c, stmt().Text("COMMENT ON DATABASE").ID(dst).Text("IS").Lit(marker)); err != nil {
		_ = run(context.WithoutCancel(ctx), c, stmt().Text("DROP DATABASE").ID(dst).Text("WITH (FORCE)"))
		return clonesnap.StepResult{}, err
	}
	r, err := inspectDatabase(ctx, c, p.Private)
	r.Pid = pid
	return r, err
}

// stepCancelCopy cancels the statement of the copy of a private name (8.4): the backends whose application name is the one the copy set. The rollback of PostgreSQL removes
// what the statement had copied.
func stepCancelCopy(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	if err := privateCopyName(req.Params.Private); err != nil {
		return clonesnap.StepResult{}, err
	}
	var n int
	if err := c.QueryRow(ctx, `SELECT pg_catalog.count(pg_catalog.pg_cancel_backend(a.pid))::pg_catalog.int4 FROM pg_catalog.pg_stat_activity a
		WHERE a.application_name = $1::pg_catalog.text AND a.pid <> pg_catalog.pg_backend_pid() AND a.state = 'active'`, copyApplicationPrefix+req.Params.Private).Scan(&n); err != nil {
		return clonesnap.StepResult{}, err
	}
	return clonesnap.StepResult{Primary: true, Cancelled: n}, nil
}

// stepDropPrivate drops the private database that Database names, only when its name has a private prefix, it carries its own marker and the service role owns it.
// A database that is not there is done.
func (o *Ops) stepDropPrivate(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	if err := privateCopyName(req.Database); err != nil {
		return clonesnap.StepResult{}, err
	}
	st, err := databaseStateOf(ctx, c, req.Database)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	if !st.Exists {
		return clonesnap.StepResult{Primary: true}, nil
	}
	if st.Comment != importdb.Marker(req.Database) || !st.ServiceOwned {
		return clonesnap.StepResult{}, errors.New("the database was not made by a task of this cluster")
	}
	if err := rollbackPreparedVia(ctx, c, req.Database, func(ctx context.Context, db string) (*pgx.Conn, error) { return o.cloneConn(ctx, req.Instance, db) }); err != nil {
		return clonesnap.StepResult{}, err
	}
	id, err := sqlx.NewIdent(req.Database)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	if err := run(ctx, c, stmt().Text("DROP DATABASE").ID(id).Text("WITH (FORCE)")); err != nil {
		return clonesnap.StepResult{}, err
	}
	return clonesnap.StepResult{Primary: true, Renamed: true}, nil
}

// stepRename takes the final name or puts the private name back (the rename of the import, on the instance named). The private name is the one that carries the marker.
func (o *Ops) stepRename(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	p := req.Params
	prep := func(db string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			return rollbackPreparedVia(ctx, c, db, func(ctx context.Context, d string) (*pgx.Conn, error) { return o.cloneConn(ctx, req.Instance, d) })
		}
	}
	switch p.Direction {
	case clonesnap.RenameTake:
		if err := privateCopyName(req.Database); err != nil {
			return clonesnap.StepResult{}, err
		}
		if err := finalCopyName(p.To); err != nil {
			return clonesnap.StepResult{}, err
		}
		done, err := o.renameTakeOn(ctx, c, req.Database, p.To, importdb.Marker(req.Database), prep(req.Database))
		return clonesnap.StepResult{Primary: true, Renamed: done}, err
	case clonesnap.RenameBack:
		// Database is the final name, To the private one.
		if err := finalCopyName(req.Database); err != nil {
			return clonesnap.StepResult{}, err
		}
		if err := privateCopyName(p.To); err != nil {
			return clonesnap.StepResult{}, err
		}
		done, err := o.renameBackOn(ctx, c, req.Database, p.To, importdb.Marker(p.To), prep(req.Database))
		return clonesnap.StepResult{Primary: true, Renamed: done}, err
	}
	return clonesnap.StepResult{}, fmt.Errorf("%w: the direction of the rename is not valid", ErrCloneStep)
}

// stepCatalog reads kingres.node of a database of the instance (a read; the leader compares it with the system database).
func (o *Ops) stepCatalog(ctx context.Context, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	r := clonesnap.StepResult{Primary: true}
	d, err := o.cloneConn(ctx, req.Instance, req.Database)
	if err != nil {
		return r, err
	}
	defer func() { _ = d.Close(context.WithoutCancel(ctx)) }()
	nodes, has, err := readCatalogNodes(ctx, d)
	if err != nil {
		return r, err
	}
	r.HasCatalog = has
	for _, n := range nodes {
		r.Nodes = append(r.Nodes, clonesnap.CatalogNode{ID: n.ID, Host: n.Host, Port: n.Port, Role: n.Role, Active: n.Active, Should: n.Should, Weight: n.Weight})
	}
	return r, nil
}

// stepProps puts the properties of 7.2 on a private copy, and opens it (the owner and CONNECT) or removes the marker, as the parameters say. Everything is idempotent.
func (o *Ops) stepProps(ctx context.Context, c *pgx.Conn, req clonesnap.StepRequest) (clonesnap.StepResult, error) {
	pr := req.Params.Props
	if pr == nil {
		return clonesnap.StepResult{}, fmt.Errorf("%w: the properties are missing", ErrCloneStep)
	}
	if pr.Carry {
		return o.stepCarry(ctx, c, req)
	}
	// The database is a private copy (the properties before the rename) or the database at its final name (the opening after it); either way it must carry the marker of
	// the private name the task gives (Params.Private) and be owned by the service role, until it is opened.
	if err := privateCopyName(req.Params.Private); err != nil {
		return clonesnap.StepResult{}, err
	}
	if !dbNameRE.MatchString(req.Database) || protectedDB[req.Database] {
		return clonesnap.StepResult{}, fmt.Errorf("%w: this database name cannot be changed", ErrCloneStep)
	}
	marker := importdb.Marker(req.Params.Private)
	if pr.Finish {
		if err := finishOn(ctx, c, req.Database, marker); err != nil {
			return clonesnap.StepResult{}, err
		}
		if pr.Comment != nil && *pr.Comment != "" {
			id, err := sqlx.NewIdent(req.Database)
			if err != nil {
				return clonesnap.StepResult{}, err
			}
			if st, err := databaseStateOf(ctx, c, req.Database); err == nil && st.Exists && st.Comment == "" {
				if err := run(ctx, c, stmt().Text("COMMENT ON DATABASE").ID(id).Text("IS").Lit(*pr.Comment)); err != nil {
					return clonesnap.StepResult{}, err
				}
			}
		}
		return clonesnap.StepResult{Primary: true}, nil
	}
	st, err := databaseStateOf(ctx, c, req.Database)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	opened := pr.Open && st.Exists && (st.Comment == "" || st.Comment == marker) && st.Owner == pr.Owner
	if !st.Exists || (!opened && (st.Comment != marker || !st.ServiceOwned)) {
		return clonesnap.StepResult{}, errors.New("the database does not carry the marker of this task")
	}
	if pr.Open {
		if pr.ConnLimit != nil && *pr.ConnLimit < -1 {
			return clonesnap.StepResult{}, fmt.Errorf("%w: the connection limit is not valid", ErrCloneStep)
		}
		if err := openOn(ctx, c, req.Database, pr.Owner, marker); err != nil {
			return clonesnap.StepResult{}, err
		}
		if pr.ConnLimit != nil {
			id, err := sqlx.NewIdent(req.Database)
			if err != nil {
				return clonesnap.StepResult{}, err
			}
			if err := run(ctx, c, stmt().Text("ALTER DATABASE").ID(id).Text("CONNECTION LIMIT").Text(sqlx.Fixed(fmt.Sprint(*pr.ConnLimit)))); err != nil {
				return clonesnap.StepResult{}, err
			}
		}
		return clonesnap.StepResult{Primary: true}, nil
	}
	db, err := sqlx.NewIdent(req.Database)
	if err != nil {
		return clonesnap.StepResult{}, err
	}
	for _, g := range pr.Grants {
		if err := o.grantOn(ctx, c, db, g); err != nil {
			return clonesnap.StepResult{}, err
		}
	}
	for _, s := range pr.Settings {
		if err := setOn(ctx, c, db, s); err != nil {
			return clonesnap.StepResult{}, err
		}
	}
	return clonesnap.StepResult{Primary: true}, nil
}

// grantOn grants the privileges of g on the database to its grantee when the role exists (7.2: for each grantee that exists); PUBLIC is the empty grantee.
func (o *Ops) grantOn(ctx context.Context, c *pgx.Conn, db sqlx.Ident, g clonesnap.Grant) error {
	var privs []string
	for _, p := range g.Privileges {
		p = strings.ToUpper(p)
		if !allowedDatabasePrivileges[p] {
			return fmt.Errorf("%w: the privilege is not valid", ErrCloneStep)
		}
		privs = append(privs, p)
	}
	if len(privs) == 0 {
		return nil
	}
	b := stmt().Text("GRANT").Text(sqlx.Fixed(strings.Join(privs, ", "))).Text("ON DATABASE").ID(db).Text("TO")
	if g.Grantee == "" {
		b.Text("PUBLIC")
	} else {
		var exists bool
		if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1::pg_catalog.text)`, g.Grantee).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		id, err := sqlx.NewIdent(g.Grantee)
		if err != nil {
			return err
		}
		b.ID(id)
	}
	return run(ctx, c, b)
}

// setOn applies one row of pg_db_role_setting: the name is checked against the shape of a setting name and against pg_settings (or the prefix of an extension), the value
// is quoted as a literal.
func setOn(ctx context.Context, c *pgx.Conn, db sqlx.Ident, s clonesnap.Setting) error {
	if !cloneSettingNameRE.MatchString(s.Name) {
		return fmt.Errorf("%w: the name of a setting is not valid", ErrCloneStep)
	}
	b := stmt()
	if s.Role == "" {
		b.Text("ALTER DATABASE").ID(db)
	} else {
		role, err := sqlx.NewIdent(s.Role)
		if err != nil {
			return err
		}
		var exists bool
		if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1::pg_catalog.text)`, s.Role).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		b.Text("ALTER ROLE").ID(role).Text("IN DATABASE").ID(db)
	}
	return run(ctx, c, b.Text("SET").Text(sqlx.Fixed(s.Name)).Text("TO").Lit(s.Value))
}

// readProps reads the owner, the grants and the settings of 7.2 of a database (a part of the answer of inspect when Params.WithProps asks for it).
func readProps(ctx context.Context, c *pgx.Conn, db string, r *clonesnap.StepResult) error {
	if err := c.QueryRow(ctx, `SELECT pg_catalog.pg_get_userbyid(d.datdba)::pg_catalog.text, coalesce(pg_catalog.shobj_description(d.oid, 'pg_database'), '') = $2::pg_catalog.text, d.datacl IS NOT NULL
		FROM pg_catalog.pg_database d WHERE d.datname = $1::pg_catalog.text::pg_catalog.name`, db, importdb.Marker(db)).Scan(&r.Owner, &r.Marked, &r.AclSet); err != nil {
		return err
	}
	rows, err := c.Query(ctx, `SELECT CASE WHEN a.grantee = 0 THEN '' ELSE pg_catalog.pg_get_userbyid(a.grantee)::pg_catalog.text END, pg_catalog.array_agg(DISTINCT a.privilege_type::pg_catalog.text ORDER BY a.privilege_type::pg_catalog.text)
		FROM pg_catalog.pg_database d, LATERAL pg_catalog.aclexplode(d.datacl) a WHERE d.datname = $1::pg_catalog.text::pg_catalog.name AND a.grantee <> d.datdba
		GROUP BY 1 ORDER BY 1`, db)
	if err != nil {
		return err
	}
	for rows.Next() {
		var g clonesnap.Grant
		if err := rows.Scan(&g.Grantee, &g.Privileges); err != nil {
			rows.Close()
			return err
		}
		r.Grants = append(r.Grants, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	sr, err := c.Query(ctx, `SELECT CASE WHEN s.setrole = 0 THEN '' ELSE pg_catalog.pg_get_userbyid(s.setrole)::pg_catalog.text END, pg_catalog.split_part(c.cfg, '=', 1), pg_catalog.substr(c.cfg, pg_catalog.strpos(c.cfg, '=') + 1)
		FROM pg_catalog.pg_db_role_setting s JOIN pg_catalog.pg_database d ON d.oid = s.setdatabase, LATERAL pg_catalog.unnest(s.setconfig) c(cfg)
		WHERE d.datname = $1::pg_catalog.text::pg_catalog.name ORDER BY 1, 2`, db)
	if err != nil {
		return err
	}
	defer sr.Close()
	for sr.Next() {
		var s clonesnap.Setting
		if err := sr.Scan(&s.Role, &s.Name, &s.Value); err != nil {
			return err
		}
		r.Settings = append(r.Settings, s)
	}
	return sr.Err()
}
