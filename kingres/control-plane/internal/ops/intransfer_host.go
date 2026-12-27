// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlshape"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transfer"
)

// The private database of an incoming live transfer (design section 11). It is made with the machinery of the database import (the same private database:
// owned by the service role, PUBLIC without CONNECT, a marker as its comment, the requesting role let in only as the steps need). The design first said that
// the existing task database.create is submitted; that task is for the databases of clients (it refuses the private names, registers the database in the settings
// and makes the requesting role its owner), so the incoming transfer uses the private-database calls of the import instead (recorded in design section 26).

// IncomingPrivate says how the private database of an incoming transfer is made.
type IncomingPrivate struct {
	Name string // kingres_transfer_<id>_<hex>
	// Role is the requesting role: it gets access in the steps that run as it.
	Role                         string
	Encoding, LcCollate, LcCtype string
	// Extensions are the extensions of the source that the closed list allows, with the schema they are in.
	Extensions []ImportExtension
}

// ImportExtension is an extension to install in the private database.
type ImportExtension struct{ Name, Schema string }

func (p IncomingPrivate) op() importCreateOp {
	op := importCreateOp{Name: p.Name, Marker: importMarker(p.Name), Encoding: p.Encoding, LcCollate: p.LcCollate, LcCtype: p.LcCtype, Role: p.Role}
	if op.Encoding == "" {
		op.Encoding = "UTF8"
	}
	seen := map[string]bool{}
	for _, e := range p.Extensions {
		op.Extensions = append(op.Extensions, importExtSpec{Name: e.Name, Schema: e.Schema})
		if e.Schema != "public" && e.Schema != "pg_catalog" && !strings.HasPrefix(e.Name, "kingres_") && !seen[e.Schema] {
			seen[e.Schema] = true
			op.Schemas = append(op.Schemas, e.Schema)
		}
	}
	return op
}

// IncomingMakePrivate makes the private database on this server and on every other, installs the sharding extension and the extensions, registers the nodes and
// seeds the catalog, as the import's first steps do. A database that exists with the marker of the transfer on this server is taken as made (the step is run
// again after a change of leader); on another server the strict creation applies.
func (o *Ops) IncomingMakePrivate(ctx context.Context, p IncomingPrivate) error {
	if o.Service == nil {
		return errors.New("the service role is not available")
	}
	op := p.op()
	servers := ids(o.others(ctx))
	exists, err := o.privateMade(ctx, p.Name)
	if err != nil {
		return err
	}
	if !exists {
		if err := o.createPrivateLocal(ctx, op); err != nil {
			return fmt.Errorf("the private database cannot be made here (%w)", err)
		}
	}
	for _, s := range servers {
		if o.Fanout == nil {
			break
		}
		if err := o.Fanout.Apply(ctx, s, ApplyImportCreate, op); err != nil && !exists {
			return fmt.Errorf("the private database cannot be made on a server: %w", err)
		}
	}
	if err := o.installShardLocal(ctx, p.Name); err != nil {
		return errors.New("the sharding extension could not be installed in the private database")
	}
	if err := o.setupPrivateLocal(ctx, op); err != nil {
		return err
	}
	sysNodes, err := o.readSystemNodes(ctx)
	if err != nil {
		return err
	}
	for _, n := range primariesToRegister(sysNodes, servers, o.ServerHost) {
		if o.Fanout == nil {
			break
		}
		if err := o.Fanout.Register(ctx, p.Name, OtherServer{ID: n.Host, PGPort: int(n.Port)}); err != nil {
			return fmt.Errorf("a server could not be registered in the private database: %w", err)
		}
	}
	if err := o.seedImportCatalog(ctx, p.Name); err != nil {
		return err
	}
	return o.checkImportCatalogEarly(ctx, p.Name, servers)
}

// privateMade says whether the database exists here and carries the marker of this name.
func (o *Ops) privateMade(ctx context.Context, name string) (bool, error) {
	c, err := o.Service.ServiceConn(ctx, "postgres")
	if err != nil {
		return false, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var mine bool
	err = c.QueryRow(ctx, `SELECT coalesce(pg_catalog.shobj_description(d.oid, 'pg_database'), '') = $2::pg_catalog.text FROM pg_catalog.pg_database d WHERE d.datname = $1::pg_catalog.text::pg_catalog.name`,
		name, importMarker(name)).Scan(&mine)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !mine {
		return false, errors.New("a database of this name exists and was not made by this transfer")
	}
	return true, nil
}

// IncomingAccess lets the requesting role into the private database on every server (allow) or takes it away (and ends its sessions there).
func (o *Ops) IncomingAccess(ctx context.Context, name, role string, allow bool) error {
	op := importAccessOp{Name: name, Role: role, Allow: allow, Full: true}
	if err := o.importAccessLocal(ctx, op); err != nil {
		return err
	}
	op.Full = false
	for _, s := range ids(o.others(ctx)) {
		if o.Fanout == nil {
			break
		}
		if err := o.Fanout.Apply(ctx, s, ApplyImportAccess, op); err != nil {
			return fmt.Errorf("the access of the role could not be changed on a server: %w", err)
		}
	}
	return nil
}

// IncomingLoginConn opens a login of the requesting role in the private database through the router, which works until the database is shut: the structure is made in
// it, so that the statements of the source run with no more than the role's rights. The role must have signed in on this server. The caller closes it.
func (o *Ops) IncomingLoginConn(ctx context.Context, name, role string) (*pgx.Conn, error) {
	if err := o.refuseDangerousImporter(ctx, role); err != nil {
		return nil, err
	}
	return o.importRoleConn(ctx, name, role)
}

// IncomingRoleConn opens a service session in the private database that acts as the requesting role (SET ROLE), for the steps after the structure: it needs no
// sign-in of the role. It is used only on a database that IncomingCheckDoor has accepted, where nothing but the control plane can have made an object since. The
// caller closes it.
func (o *Ops) IncomingRoleConn(ctx context.Context, name, role string) (*pgx.Conn, error) {
	if err := o.refuseDangerousImporter(ctx, role); err != nil {
		return nil, err
	}
	r, err := sqlx.NewIdent(role)
	if err != nil {
		return nil, err
	}
	c, err := o.serviceConnFor(ctx, name)
	if err != nil {
		return nil, err
	}
	for _, s := range append([]string{"SET ROLE " + r.String()}, importSession...) {
		if _, err := c.Exec(ctx, s); err != nil {
			_ = c.Close(context.WithoutCancel(ctx))
			return nil, transfer.SafeError(err)
		}
	}
	return c, nil
}

// IncomingServiceConn opens a service session in the private database (search_path pinned). The caller closes it.
func (o *Ops) IncomingServiceConn(ctx context.Context, name string) (*pgx.Conn, error) {
	return o.serviceConnFor(ctx, name)
}

// IncomingRunStatements runs the statements of normalised pre-data as the role: every statement that the shape grammar accepts completely, one per round trip.
// A refusal of the grammar or of the server ends it; the error names the kind, the position and the code, never the text. It returns the number run. With idempotent an
// object that exists already (42P07, 42710) is taken as made by an earlier run.
func (o *Ops) IncomingRunStatements(ctx context.Context, conn *pgx.Conn, priv, name, sql string, skip map[string]bool, idempotent bool) (int, error) {
	if strings.Trim(sql, "; \t\r\n") == "" {
		return 0, nil // nothing to run (an empty list of statements joined)
	}
	if err := incomingPhase(name, sql); err != nil {
		return 0, err
	}
	if err := o.IncomingCheckFunctions(ctx, priv, sql); err != nil {
		return 0, err
	}
	// the statements were read with standard strings; the server must read them the same way, whatever a setting of the role or of the database says
	if _, err := conn.Exec(ctx, "SET standard_conforming_strings = on"); err != nil {
		return 0, transfer.SafeError(err)
	}
	n := 0
	err := sqlshape.Each(strings.NewReader(sql), name, sqlshape.Hints{}, func(st sqlshape.Statement, text string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if (st.Kind == "CREATE SCHEMA" || (st.Kind == "COMMENT" && st.Comment == "SCHEMA")) && skip[st.Name] {
			return nil
		}
		if err := execOne(ctx, conn, text); err != nil {
			var pe *pgconn.PgError
			if idempotent && errors.As(err, &pe) && (pe.Code == "42P07" || pe.Code == "42710") {
				return nil // made by an earlier run of the step
			}
			return statementError(st, err)
		}
		n++
		return nil
	})
	if err != nil {
		var re *sqlshape.RefusedError
		var te *transfer.Error
		switch {
		case errors.As(err, &te):
			return n, err
		case errors.As(err, &re):
			return n, refusedError([]sqlshape.Refusal{re.Refusal})
		case ctx.Err() != nil:
			return n, ctx.Err()
		}
		return n, errors.New("the structure could not be read as statements")
	}
	return n, nil
}

// IncomingTable is a table to distribute while it is empty.
type IncomingTable struct {
	Schema, Name string
	Kind         string // local, reference, distributed
	Column       string
	// ColocateWith is a table (schema.name) of this list that has been distributed before it; empty: a colocation group of its own.
	ColocateWith string
	BucketCount  int
}

// IncomingDistribute distributes the tables, in order, in the private database as the service role (the database is shut to every login by then: nobody changes an
// object between the check and the call). Every table is locked and checked as the import does.
func (o *Ops) IncomingDistribute(ctx context.Context, name, role string, tables []IncomingTable) error {
	c, err := o.serviceConnFor(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if err := requireExtensions(ctx, c, true); err != nil {
		return err
	}
	for _, t := range tables {
		rel := qualifiedText(t.Schema, t.Name)
		if rel == "" {
			return errors.New("a table has a name that is not valid")
		}
		var done bool
		if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM kingres.dist_table WHERE relid = $1::pg_catalog.text::pg_catalog.regclass)`, rel).Scan(&done); err != nil {
			return transfer.SafeError(err)
		}
		if done || t.Kind == "local" || t.Kind == "" {
			continue
		}
		call := func(f func(tx pgx.Tx) error) error {
			err := withTrustedTable(ctx, c, t.Schema, t.Name, role, map[string]string{}, f)
			var u *untrustedErr
			if errors.As(err, &u) {
				return untrustedError(u.err)
			}
			if err != nil {
				return o.distError(err, t.Schema, t.Name)
			}
			return nil
		}
		switch t.Kind {
		case "reference":
			err = call(func(tx pgx.Tx) error {
				_, e := tx.Exec(ctx, `SELECT kingres.create_reference_table($1::pg_catalog.text::pg_catalog.regclass)`, rel)
				return e
			})
		case "distributed":
			col, cerr := sqlx.NewIdent(t.Column)
			if cerr != nil {
				return errors.New("a distributed table has no usable distribution column")
			}
			var coloc *string
			var buckets *int
			if t.ColocateWith != "" {
				s, n, ok := splitQualified(t.ColocateWith)
				if !ok {
					return errors.New("a colocation table has a name that is not valid")
				}
				q := qualifiedText(s, n)
				coloc = &q
			} else if t.BucketCount > 0 {
				b := t.BucketCount
				buckets = &b
			}
			err = call(func(tx pgx.Tx) error {
				_, e := tx.Exec(ctx, `SELECT kingres.create_distributed_table($1::pg_catalog.text::pg_catalog.regclass, $2::pg_catalog.name, $3::pg_catalog.text::pg_catalog.regclass, $4::pg_catalog.int4)`, rel, col.Name(), coloc, buckets)
				return e
			})
		default:
			return errors.New("the kind of a table is not one of local, reference or distributed")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// IncomingDropPrivate drops the private database on this server and on every other, each only when it carries the marker of the transfer and is owned by the
// service role. A database that does not exist is done.
func (o *Ops) IncomingDropPrivate(ctx context.Context, name string) error {
	if !importdb.HasPrefix(name) {
		return errors.New("this database cannot be dropped")
	}
	var first error
	if err := o.importDropLocal(ctx, name); err != nil {
		first = err
	}
	for _, s := range ids(o.others(ctx)) {
		if o.Fanout == nil {
			break
		}
		if err := o.Fanout.Apply(ctx, s, ApplyImportDrop, importDropOp{Name: name}); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// IncomingCheckStart refuses what cannot start an incoming transfer before anything is recorded: a final name that is not a database name of a client or that is
// taken, and a requesting role that the import would refuse (SUPERUSER, REPLICATION, BYPASSRLS, access to files or programs).
func (o *Ops) IncomingCheckStart(ctx context.Context, name, role string) error {
	if !dbNameRE.MatchString(name) || protectedDB[name] || importdb.HasPrefix(name) {
		return problem.Validation("The database name is not valid.", problem.FieldError{Field: "/databaseName", Message: "must match ^[a-z_][a-z0-9_]{0,62}$, not be a system database and not start with a private prefix", Code: "pattern"})
	}
	if o.Service == nil {
		return errors.New("the service role is not available")
	}
	c, err := o.Service.ServiceConn(ctx, "postgres")
	if err != nil {
		return err
	}
	ok, err := dbExists(ctx, c, name)
	_ = c.Close(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	if ok {
		return problem.Validation("The database name is taken.", problem.FieldError{Field: "/databaseName", Message: "a database of this name exists on this server", Code: "exists"})
	}
	if strings.HasPrefix(role, "kingres_") {
		return problem.Validation("The requesting role is not valid.", problem.FieldError{Field: "/actor", Message: "a role whose name starts with kingres_ belongs to the cluster; a transfer is started by a person's role", Code: "invalid_value"})
	}
	return o.refuseDangerousImporter(ctx, role)
}

// DeniedExpressionFunction says whether a function that an expression of the source may call is on the import's list of functions that no expression may call (set_config,
// pg_read_file, lo_export, pg_sleep, ...). The name may be qualified. It is the check that needs no database, for the preflight; IncomingCheckFunctions is the whole check.
func DeniedExpressionFunction(full string) bool {
	parts := strings.Split(full, ".")
	return deniedFunction(parts[len(parts)-1])
}

// FunctionsOf returns every function that the expressions of the statements call, sorted, without duplicates.
func FunctionsOf(sql string) ([]string, error) {
	seen := map[string]bool{}
	err := sqlshape.Each(strings.NewReader(sql), "functions", sqlshape.Hints{}, func(st sqlshape.Statement, _ string) error {
		for _, f := range st.Functions {
			seen[f] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(seen))
	for f := range seen {
		out = append(out, f)
	}
	sort.Strings(out)
	return out, nil
}

// IncomingCheckFunctions applies the import's allow-list to every function that the statements of the source call, against pg_proc of the private database (the builtins and
// the extensions installed there): the statements run as the requesting role, and a CHECK, a default, a domain or a view that calls set_config('role', ...) or reads a file would
// otherwise act with the rights of the service role when the copy and the stream evaluate it. Nothing is run when a function is refused.
func (o *Ops) IncomingCheckFunctions(ctx context.Context, priv, sql string) error {
	names, err := FunctionsOf(sql)
	if err != nil {
		return errors.New("the structure could not be read as statements")
	}
	if len(names) == 0 {
		return nil
	}
	var refused []string
	if err := o.asService(ctx, priv, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL search_path = pg_catalog"); err != nil {
			return err
		}
		ext := map[string]string{}
		rows, err := tx.Query(ctx, `SELECT e.extname::text, n.nspname::text FROM pg_catalog.pg_extension e JOIN pg_catalog.pg_namespace n ON n.oid = e.extnamespace`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var e, s string
			if err := rows.Scan(&e, &s); err != nil {
				rows.Close()
				return err
			}
			ext[e] = s
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		refused, err = checkFunctions(ctx, tx, names, ext)
		return err
	}); err != nil {
		return transfer.SafeError(err)
	}
	if len(refused) > 0 {
		if len(refused) > 5 {
			refused = append(refused[:5], fmt.Sprintf("and %d more", len(refused)-5))
		}
		return transfer.Errorf(transfer.CodeStatementRefused, false, "the source calls functions that are not allowed in an expression: %s; nothing was run", strings.Join(refused, "; "))
	}
	return nil
}

// importOrTransferName says whether a name is the private database of an import or of an incoming transfer, the only two that the peer-callable calls of the import (access,
// sequences, creation, setup) work in. A clone or a snapshot database has its own prefix and its own calls (review M8).
func importOrTransferName(name string) bool {
	return strings.HasPrefix(name, importdb.Prefix) || strings.HasPrefix(name, importdb.TransferPrefix)
}

// incomingPhases are the steps that run statements of the source in a service session, and the one kind of statement that each of them accepts.
var incomingPhases = map[string]struct{ kind, constraint string }{
	"indexes":      {kind: "CREATE INDEX"},
	"foreign keys": {kind: "ALTER TABLE ADD CONSTRAINT", constraint: "FOREIGN KEY"},
}

// incomingPhase refuses, before anything runs, the statements of such a step when one of them is not of its kind.
func incomingPhase(name, sql string) error {
	want, ok := incomingPhases[name]
	if !ok {
		return nil
	}
	plan, err := sqlshape.ParseFile(strings.NewReader(sql), name, sqlshape.Hints{})
	if err != nil {
		return errors.New("the structure could not be read as statements")
	}
	if len(plan.Refused) > 0 {
		return refusedError(plan.Refused)
	}
	for i, st := range plan.Statements {
		if st.Kind != want.kind || st.Constraint != want.constraint {
			return fmt.Errorf("statement %d of the %s is not of the kind that this step runs", i+1, name)
		}
	}
	return nil
}
