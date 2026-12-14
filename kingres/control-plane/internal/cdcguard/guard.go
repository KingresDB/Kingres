// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcguard makes and audits the read-only guard of a mirrored table (design phase 25, section 6, "The guard, in statements", and rule C6): the owner role and
// the applier role of a mirror, the revoked privileges, the BEFORE trigger that refuses every write but the applier's, and the audit that the keeper runs on every node.
//
// It uses only what both PostgreSQL majors have and what an extension of the cluster already allows: no core patch (D4). Every identifier goes through sqlx, so a name
// of the administrator can never become SQL text. The package builds statements and reads the catalog; it holds no connection and decides nothing about when to run.
package cdcguard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Schema is the schema of the guard function and the progress table, owned by the service role.
const Schema = "kingres_mirror"

// TriggerName is the name of both guard triggers of a table.
const TriggerName = "kingres_mirror_guard"

// OwnerRole is the NOLOGIN owner of the mirrored tables of mirror id; nobody is a member of it.
func OwnerRole(id int64) string { return fmt.Sprintf("kingres_mirror_%d", id) }

// ApplyRole is the role the applier writes as: LOGIN, no password and no verifier, admitted only on the cluster's own node connections (rule C6).
func ApplyRole(id int64) string { return fmt.Sprintf("kingres_mirror_apply_%d", id) }

// Table names a mirrored table on the target.
type Table struct {
	Schema string
	Name   string
	// Reference marks a reference table: the router cannot carry a trigger on it (trial X11), so only the privileges bind there (decision P25-16, option (b)): the steps have no
	// trigger and the audit expects none, and a write-capable grant or membership of pg_write_all_data is the finding that the keeper turns into an alert.
	Reference bool
}

// Spec is what the statements are made from.
type Spec struct {
	MirrorID int64
	// ServiceRole is the role the control plane connects as; it is granted the applier role so that SET ROLE works (trial V4).
	ServiceRole string
	// SelectTo are the roles that may read the mirrored tables (the requesting role by default).
	SelectTo []string
}

func (s Spec) validate() error {
	if s.MirrorID <= 0 {
		return errors.New("mirror id must be positive")
	}
	if _, err := sqlx.NewIdent(s.ServiceRole); err != nil {
		return fmt.Errorf("service role: %w", err)
	}
	for _, r := range s.SelectTo {
		if _, err := sqlx.NewIdent(r); err != nil {
			return fmt.Errorf("select role: %w", err)
		}
	}
	return nil
}

// Step is one idempotent statement of the preparation, recorded in cdc_mirror_object before it is made (design section 6).
// Scope says where a step is run.
type Scope string

const (
	// ScopeRouter: once, as the service role, through the router (the router propagates it to every node that holds the table).
	ScopeRouter Scope = "router"
	// ScopeEachNode: on every server's instance by itself, as the service role, in a transaction that first runs SET LOCAL kingres_shard.enable_routing = off. The router refuses
	// DROP TRIGGER on a distributed table and every trigger on a reference table, and names this superuser path in its hint; trial X11 found it.
	ScopeEachNode Scope = "each_node"
)

// TableKind is how the table is stored in the cluster.
type TableKind string

// The kinds of a mirrored table.
const (
	KindLocal       TableKind = "local"
	KindReference   TableKind = "reference"
	KindDistributed TableKind = "distributed"
)

type Step struct {
	// Kind is the kind of object, for the record: role, schema, function, table_privileges, trigger.
	Kind string
	// Name identifies the object for the record.
	Name string
	SQL  string
	// Scope is where the step runs; empty means ScopeRouter.
	Scope Scope
}

// guardFunctionBody is the body of kingres_mirror.guard(): it raises insufficient_privilege (42501) unless the current user is the role named by the trigger's argument. The
// function is SECURITY INVOKER so that current_user is the role that writes, and its search_path is fixed by SET.
const guardFunctionBody = `
BEGIN
  IF current_user::text = TG_ARGV[0] THEN
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    IF TG_OP = 'TRUNCATE' THEN RETURN NULL; END IF;
    RETURN NEW;
  END IF;
  RAISE EXCEPTION 'table %.% is a mirror of another database and is read-only', TG_TABLE_SCHEMA, TG_TABLE_NAME
    USING ERRCODE = '42501', HINT = 'only the applier of the mirror may change it';
END
`

// GuardFunctionDigest is the SHA-256 (hex) of the body that the audit compares with the body it reads from pg_proc.
func GuardFunctionDigest() string {
	sum := sha256.Sum256([]byte(guardFunctionBody))
	return hex.EncodeToString(sum[:])
}

func roleExistsDO(role, createSQL string) string {
	lit, _ := sqlx.QuoteLiteral(role)
	return "DO $kg$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = " + lit + ") THEN " + createSQL + "; END IF; END $kg$"
}

// SetupSteps are the steps that exist once per mirror and per database: the two roles, the schema and the function (design section 6, steps 1 and 2).
func SetupSteps(s Spec) ([]Step, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	own, apply := sqlx.MustIdent(OwnerRole(s.MirrorID)), sqlx.MustIdent(ApplyRole(s.MirrorID))
	svc, sch := sqlx.MustIdent(s.ServiceRole), sqlx.MustIdent(Schema)
	steps := []Step{
		mk("role", OwnerRole(s.MirrorID), roleExistsDO(OwnerRole(s.MirrorID), "CREATE ROLE "+own.String()+" NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS")),
		// LOGIN without a password: the router opens its node connections as the current user and a NOLOGIN role cannot connect (rule C6)
		mk("role", ApplyRole(s.MirrorID), roleExistsDO(ApplyRole(s.MirrorID), "CREATE ROLE "+apply.String()+" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS PASSWORD NULL CONNECTION LIMIT 16")),
		mk("membership", ApplyRole(s.MirrorID)+" to "+s.ServiceRole, "GRANT "+apply.String()+" TO "+svc.String()),
		mk("schema", Schema, "CREATE SCHEMA IF NOT EXISTS "+sch.String()+" AUTHORIZATION "+svc.String()),
		mk("function", Schema+".guard", "CREATE OR REPLACE FUNCTION "+sch.String()+".guard() RETURNS trigger LANGUAGE plpgsql SECURITY INVOKER SET search_path = pg_catalog, pg_temp AS $kgf$"+guardFunctionBody+"$kgf$"),
		mk("function_privileges", Schema+".guard", "REVOKE ALL ON FUNCTION "+sch.String()+".guard() FROM PUBLIC"),
	}
	return steps, nil
}

// TableSteps are the steps of one table, to be run after the table was made by the generator, owned by the owner role (design section 6, steps 4 and 5). They are
// idempotent: a trigger is made only when the table has none of that name (the router cannot DROP a trigger of a distributed table, so no step drops one). A trigger on a
// reference table is refused by the router, and so is CREATE TRIGGER on a distributed table (trial X11), so the steps of both run on every node by themselves (ScopeEachNode).
func TableSteps(s Spec, t Table, kind TableKind) ([]Step, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
	if err != nil {
		return nil, err
	}
	own, apply, sch := sqlx.MustIdent(OwnerRole(s.MirrorID)), sqlx.MustIdent(ApplyRole(s.MirrorID)), sqlx.MustIdent(Schema)
	trg := sqlx.MustIdent(TriggerName)
	applyLit, _ := sqlx.QuoteLiteral(ApplyRole(s.MirrorID))
	name := t.Schema + "." + t.Name
	ns, err := sqlx.NewIdent(t.Schema)
	if err != nil {
		return nil, err
	}
	steps := []Step{
		// found by the trial X18: a schema other than public gives no USAGE to a role that is not its owner, so the applier could not reach its tables
		// the router carries a table grant to the nodes but not a grant on the schema: this one runs on every node (found by the MySQL trial: the truncate before a snapshot was refused on a worker)
		mk("table_privileges", name, "GRANT USAGE ON SCHEMA "+ns.String()+" TO "+apply.String(), ScopeEachNode),
		mk("table_privileges", name, "REVOKE ALL ON "+q.String()+" FROM PUBLIC"),
		mk("table_privileges", name, "REVOKE ALL ON "+q.String()+" FROM "+own.String()),
		mk("table_privileges", name, "GRANT SELECT, INSERT, UPDATE, DELETE, TRUNCATE ON "+q.String()+" TO "+apply.String()),
	}
	for _, r := range s.SelectTo {
		// the readers need USAGE on a schema that is not public to reach the table at all (review of phase 25 L2)
		steps = append(steps, mk("table_privileges", name, "GRANT USAGE ON SCHEMA "+ns.String()+" TO "+sqlx.MustIdent(r).String(), ScopeEachNode))
		steps = append(steps, mk("table_privileges", name, "GRANT SELECT ON "+q.String()+" TO "+sqlx.MustIdent(r).String()))
	}
	scope := ScopeRouter
	if kind != KindLocal {
		scope = ScopeEachNode
	}
	qLit, _ := sqlx.QuoteLiteral(q.String())
	createIfMissing := func(trigName, create string) string {
		nameLit, _ := sqlx.QuoteLiteral(trigName)
		return "DO $kg$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_trigger WHERE tgrelid = " + qLit + "::regclass AND tgname = " + nameLit + " AND NOT tgisinternal) THEN " + create + "; END IF; END $kg$"
	}
	if kind == KindReference || t.Reference {
		return steps, nil
	}
	// a statement trigger is its own object: PostgreSQL allows one name per table, so the truncate trigger has a name of its own
	steps = append(steps,
		mk("trigger", name+" row", createIfMissing(TriggerName, "CREATE TRIGGER "+trg.String()+" BEFORE INSERT OR UPDATE OR DELETE ON "+q.String()+" FOR EACH ROW EXECUTE FUNCTION "+sch.String()+".guard("+applyLit+")"), scope),
		mk("trigger", name+" truncate", createIfMissing(TriggerName+"_truncate", "CREATE TRIGGER "+sqlx.MustIdent(TriggerName+"_truncate").String()+" BEFORE TRUNCATE ON "+q.String()+" FOR EACH STATEMENT EXECUTE FUNCTION "+sch.String()+".guard("+applyLit+")"), scope),
	)
	return steps, nil
}

// OwnerSQL is the statement that makes the table's owner the owner role (the generator makes the table as the service role and hands it over).
func OwnerSQL(s Spec, t Table) (string, error) {
	q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
	if err != nil {
		return "", err
	}
	return "ALTER TABLE " + q.String() + " OWNER TO " + sqlx.MustIdent(OwnerRole(s.MirrorID)).String(), nil
}

// ReleaseSteps are the steps that turn a table of a stopped or finished mirror into an ordinary table of newOwner (design section 6: stop with tables: keep, and the
// finish): both triggers dropped, the applier role's privileges revoked, the owner set. The roles are dropped by DropRoleSteps once every table is released.
func ReleaseSteps(s Spec, t Table, kind TableKind, newOwner string) ([]Step, error) {
	q, err := sqlx.QualifiedIdent(t.Schema, t.Name)
	if err != nil {
		return nil, err
	}
	no, err := sqlx.NewIdent(newOwner)
	if err != nil {
		return nil, fmt.Errorf("new owner: %w", err)
	}
	apply := sqlx.MustIdent(ApplyRole(s.MirrorID))
	trigScope := ScopeRouter
	if kind != KindLocal {
		trigScope = ScopeEachNode // the router refuses DROP TRIGGER on a distributed table and every trigger on a reference table
	}
	name := t.Schema + "." + t.Name
	if kind == KindReference || t.Reference {
		return []Step{
			mk("table_privileges", name, "REVOKE ALL ON "+q.String()+" FROM "+apply.String()),
			mk("owner", name, "ALTER TABLE "+q.String()+" OWNER TO "+no.String()),
			mk("owner_privileges", name, "GRANT ALL ON "+q.String()+" TO "+no.String()), // the guard left the owner role with SELECT only: the table is ordinary again
		}, nil
	}
	return []Step{
		mk("trigger", name+" row", "DROP TRIGGER IF EXISTS "+sqlx.MustIdent(TriggerName).String()+" ON "+q.String(), trigScope),
		mk("trigger", name+" truncate", "DROP TRIGGER IF EXISTS "+sqlx.MustIdent(TriggerName+"_truncate").String()+" ON "+q.String(), trigScope),
		mk("table_privileges", name, "REVOKE ALL ON "+q.String()+" FROM "+apply.String()),
		mk("owner", name, "ALTER TABLE "+q.String()+" OWNER TO "+no.String()),
		mk("owner_privileges", name, "GRANT ALL ON "+q.String()+" TO "+no.String()), // the guard left the owner role with SELECT only: the table is ordinary again
	}, nil
}

// DropRoleSteps drop the two roles of a mirror after every table was released (REASSIGN is not needed: the tables changed owner).
func DropRoleSteps(s Spec) ([]Step, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	svc := sqlx.MustIdent(s.ServiceRole)
	apply, own := sqlx.MustIdent(ApplyRole(s.MirrorID)), sqlx.MustIdent(OwnerRole(s.MirrorID))
	applyLit, _ := sqlx.QuoteLiteral(ApplyRole(s.MirrorID))
	return []Step{
		mk("membership", ApplyRole(s.MirrorID)+" from "+s.ServiceRole, "REVOKE "+apply.String()+" FROM "+svc.String()),
		// the applier role owns nothing, but it holds privileges (the guard schema and function, the tables of a mirror that was stopped with its tables kept): DROP OWNED BY removes
		// them, and only them, so the role can go. The owner role is not given this: it may still own tables.
		mk("role_privileges", ApplyRole(s.MirrorID), "DO $kg$ BEGIN IF EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = "+applyLit+") THEN DROP OWNED BY "+apply.String()+"; END IF; END $kg$"),
		mk("role", ApplyRole(s.MirrorID), "DROP ROLE IF EXISTS "+apply.String()),
		mk("role", OwnerRole(s.MirrorID), "DROP ROLE IF EXISTS "+own.String()),
	}, nil
}

// Statements joins the steps' text, for tests and for the preview of the start request.
func Statements(steps []Step) string {
	var b strings.Builder
	for _, st := range steps {
		b.WriteString(st.SQL)
		b.WriteString(";\n")
	}
	return b.String()
}

// mk makes a step; the scope is the router unless one is given.
func mk(kind, name, sql string, scope ...Scope) Step {
	s := ScopeRouter
	if len(scope) > 0 {
		s = scope[0]
	}
	return Step{Kind: kind, Name: name, SQL: sql, Scope: s}
}
