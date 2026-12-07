// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The read of one server for the adoption of a database (issue 59, ADR 0070; the internal call POST /database/inspect, design section 10). It changes nothing.
//
// The order is the rule of the design: what needs no connection is read first from pg_database; a connection to the database is opened only when it accepts
// connections, is no template and is no private database of a task; and nothing of the schema kingres is read or called before the check of the trust of the
// extensions (extguard) has passed and no foreign shard catalog or foreign schema is there.

// DatabaseInspectRequest asks one server about one database.
type DatabaseInspectRequest struct {
	Database string `json:"database"`
	// Roles are the roles whose existence (and whether they are superusers) is read: the owner that the request names.
	Roles []string `json:"roles,omitempty"`
	// WithOwner adds the owner of the database to the roles that are read (the owner must exist on every server).
	WithOwner bool `json:"withOwner,omitempty"`
	// Shallow reads the row of pg_database and the fingerprint of the instance only, and opens no connection to the database.
	Shallow bool `json:"shallow,omitempty"`
}

// RoleFacts is what is read of a role.
type RoleFacts struct {
	Exists bool `json:"exists"`
	Super  bool `json:"super"`
}

// InspectedExtension is an extension installed in the database.
type InspectedExtension struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// DatabaseInspection is what one server answers. Exists is false when the database is not on its instance; every other member is then zero.
type DatabaseInspection struct {
	Exists bool `json:"exists"`
	// Fingerprint names the instance that this server answers with: the system identifier, the timeline and whether it is in recovery. It changes when a failover or
	// another move of a primary changes what the service connection of this server reaches.
	Fingerprint string `json:"fingerprint"`
	Template    bool   `json:"template"`
	AllowConn   bool   `json:"allowConn"`
	Private     bool   `json:"private"`
	Owner       string `json:"owner"`
	OwnerSuper  bool   `json:"ownerSuper"`
	Encoding    string `json:"encoding"`
	LcCollate   string `json:"lcCollate"`
	LcCtype     string `json:"lcCtype"`
	// Provider is libc, icu or builtin.
	Provider    string `json:"provider"`
	SizeBytes   int64  `json:"sizeBytes"`
	Connections int    `json:"connections"`
	// SyncCommit is the value of synchronous_commit set for the database, "" when none is.
	SyncCommit string               `json:"syncCommit"`
	Roles      map[string]RoleFacts `json:"roles,omitempty"`
	// Connected tells whether the database was opened: false when it accepts no connection, is a template or a private database.
	Connected  bool                 `json:"connected"`
	Extensions []InspectedExtension `json:"extensions,omitempty"`
	// ShardPresent: the extension kingres_shard is installed (a sharding catalog is there).
	ShardPresent bool `json:"shardPresent"`
	// SchemaForeign: a schema kingres that no extension of KingresDB owns, or an extension whose schema cannot be trusted (extguard); SchemaDetail says which.
	SchemaForeign bool   `json:"schemaForeign"`
	SchemaDetail  string `json:"schemaDetail,omitempty"`
	// UserObjects counts the relations and functions of the user's schemas that no extension owns.
	UserObjects int `json:"userObjects"`
	// SearchPathObjects are functions, operators and types of the schema public that no extension owns (at most 20).
	SearchPathObjects []string `json:"searchPathObjects,omitempty"`
	// EventTriggers are the event triggers (login ones included) that no extension owns (at most 20).
	EventTriggers []InspectedEventTrigger `json:"eventTriggers,omitempty"`
	// EventTriggersMore: there are more than 20; the preflight refuses (a list that is cut is not a list that was looked at).
	EventTriggersMore bool   `json:"eventTriggersMore,omitempty"`
	LedgerPresent     bool   `json:"ledgerPresent"`
	LedgerVersion     string `json:"ledgerVersion,omitempty"`
	// LedgerLibrary is the newest version of the extension that this server has installed.
	LedgerLibrary string `json:"ledgerLibrary,omitempty"`
	// LedgerChainID is the identity of the chain, in hex.
	LedgerChainID string `json:"ledgerChainId,omitempty"`
	// LedgerVerifyProblems is the number of rows of kingres.ledger_verify() (0: consistent; -1: not read because the ledger is stale; -2: the extension is there and
	// has no kingres.ledger_verify, which is not "consistent").
	LedgerVerifyProblems int `json:"ledgerVerifyProblems"`
	// ChainSharedWith are the other databases of this instance whose chain has the same identity.
	ChainSharedWith []string `json:"chainSharedWith,omitempty"`
}

// InspectedEventTrigger is an event trigger of the database that no extension owns. Safe says whether it can be left in a database that the control plane will
// manage: its function is owned by a superuser, has no search_path setting of its own, and lives in pg_catalog or in the schema of an extension, which a superuser owns
// and in which no role that is not a superuser may create objects. Anything else (a function in public, in a schema that somebody else owns or can write to, or one that
// another role could replace) would run as the superuser that causes the event, with code that a tenant controls.
type InspectedEventTrigger struct {
	Name  string `json:"name"`
	Event string `json:"event"`
	Safe  bool   `json:"safe"`
}

// DatabaseInspector reads another server for an adoption (the internal call POST /database/inspect of the leader). A server that cannot be reached gives an error
// wrapping peerclient.ErrUnreachable.
type DatabaseInspector interface {
	InspectDatabase(ctx context.Context, server string, req DatabaseInspectRequest) (DatabaseInspection, error)
}

const inspectDatabaseSQL = `
SELECT d.oid, pg_catalog.pg_get_userbyid(d.datdba)::pg_catalog.text, r.rolsuper, pg_catalog.pg_encoding_to_char(d.encoding)::pg_catalog.text,
       coalesce(d.datcollate, '')::pg_catalog.text, coalesce(d.datctype, '')::pg_catalog.text, d.datlocprovider::pg_catalog.text, d.datistemplate, d.datallowconn,
       coalesce(pg_catalog.shobj_description(d.oid, 'pg_database'), '')::pg_catalog.text, pg_catalog.pg_get_userbyid(d.datdba) = current_user,
       CASE WHEN pg_catalog.has_database_privilege(d.oid, 'CONNECT') THEN pg_catalog.pg_database_size(d.oid) ELSE 0 END,
       (SELECT count(*) FROM pg_catalog.pg_stat_activity a WHERE a.datname = d.datname)
  FROM pg_catalog.pg_database d JOIN pg_catalog.pg_roles r ON r.oid = d.datdba
 WHERE d.datname = $1`

const syncCommitSQL = `SELECT split_part(c, '=', 2) FROM pg_catalog.pg_db_role_setting s, pg_catalog.unnest(s.setconfig) c
 WHERE s.setdatabase = $1 AND s.setrole = 0 AND c LIKE 'synchronous\_commit=%'`

// userObjectsSQL counts what is the user's: relations (tables, views, sequences, foreign tables) and functions outside the system schemas and the schemas of
// KingresDB, that no extension owns.
const userObjectsSQL = `
SELECT (SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
         WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f') AND n.nspname !~ '^pg_' AND n.nspname NOT IN ('information_schema', 'kingres', 'kingres_cp')
           AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass AND d.objid = c.oid AND d.deptype = 'e'))
     + (SELECT count(*) FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
         WHERE n.nspname !~ '^pg_' AND n.nspname NOT IN ('information_schema', 'kingres', 'kingres_cp')
           AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass AND d.objid = p.oid AND d.deptype = 'e'))`

// searchPathObjectsSQL lists functions, operators and types of the schema public that no extension owns: what an extension script that runs as a superuser
// could find on a search path that includes public (a shadowing function or operator).
const searchPathObjectsSQL = `
(SELECT 'function ' || p.oid::pg_catalog.regprocedure::pg_catalog.text FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
  WHERE n.nspname = 'public' AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass AND d.objid = p.oid AND d.deptype = 'e')
  ORDER BY 1 LIMIT 20)
UNION ALL
(SELECT 'operator ' || o.oid::pg_catalog.regoperator::pg_catalog.text FROM pg_catalog.pg_operator o JOIN pg_catalog.pg_namespace n ON n.oid = o.oprnamespace
  WHERE n.nspname = 'public' AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_operator'::pg_catalog.regclass AND d.objid = o.oid AND d.deptype = 'e')
  ORDER BY 1 LIMIT 20)
UNION ALL
(SELECT 'type ' || t.oid::pg_catalog.regtype::pg_catalog.text FROM pg_catalog.pg_type t JOIN pg_catalog.pg_namespace n ON n.oid = t.typnamespace
  WHERE n.nspname = 'public' AND t.typtype IN ('b', 'd', 'e', 'r', 'm') AND t.typcategory <> 'A'
    AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_type'::pg_catalog.regclass AND d.objid = t.oid AND d.deptype = 'e')
  ORDER BY 1 LIMIT 20)`

// eventTriggersSQL lists the event triggers that no extension owns, with whether each is safe (InspectedEventTrigger). It reads one more row than the limit, so that
// more than eventTriggerLimit triggers can be told from exactly that many.
const eventTriggerLimit = 20

const eventTriggersSQL = `
SELECT e.evtname::pg_catalog.text, e.evtevent::pg_catalog.text,
       (coalesce(r.rolsuper, false)
        AND (n.nspname = 'pg_catalog' OR EXISTS (SELECT 1 FROM pg_catalog.pg_extension x WHERE x.extnamespace = n.oid)
             OR EXISTS (SELECT 1 FROM pg_catalog.pg_depend dn WHERE dn.classid = 'pg_catalog.pg_namespace'::pg_catalog.regclass AND dn.objid = n.oid AND dn.deptype = 'e'))
        AND NOT EXISTS (SELECT 1 FROM pg_catalog.unnest(coalesce(p.proconfig, '{}'::pg_catalog.text[])) c WHERE c LIKE 'search\_path=%')
        AND coalesce(sr.rolsuper, false)
        AND NOT EXISTS (SELECT 1 FROM pg_catalog.aclexplode(coalesce(n.nspacl, pg_catalog.acldefault('n', n.nspowner))) a
                         WHERE a.privilege_type = 'CREATE'
                           AND (a.grantee = 0 OR NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles g WHERE g.oid = a.grantee AND g.rolsuper))))
  FROM pg_catalog.pg_event_trigger e
  LEFT JOIN pg_catalog.pg_proc p ON p.oid = e.evtfoid
  LEFT JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
  LEFT JOIN pg_catalog.pg_roles r ON r.oid = p.proowner
  LEFT JOIN pg_catalog.pg_roles sr ON sr.oid = n.nspowner
 WHERE NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_event_trigger'::pg_catalog.regclass AND d.objid = e.oid AND d.deptype = 'e')
 ORDER BY 1 LIMIT 21`

// readEventTriggers reads the event triggers that no extension owns; more is true when there are more than eventTriggerLimit (only the first eventTriggerLimit are returned).
func readEventTriggers(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}) (list []InspectedEventTrigger, more bool, err error) {
	rows, err := q.Query(ctx, eventTriggersSQL)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var e InspectedEventTrigger
		if err := rows.Scan(&e.Name, &e.Event, &e.Safe); err != nil {
			return nil, false, err
		}
		if len(list) == eventTriggerLimit {
			more = true
			continue
		}
		list = append(list, e)
	}
	return list, more, rows.Err()
}

// ForeignConnector opens a service connection to a database that the service role does not trust, with event triggers switched off in the startup
// parameters (cluster.Service.ForeignConn). Every connection that an adoption opens to the database that is looked at, and to every other database for the
// comparison of the chains, is one of these: an event trigger of such a database runs its function as the superuser that causes the event.
type ForeignConnector interface {
	ForeignConn(ctx context.Context, db string) (*pgx.Conn, error)
}

// asForeignRO is asServiceRO on a connection of the service role with event triggers off. A service that cannot open one is a refusal: the connection is
// never opened the ordinary way for a database that is not yet trusted.
func (o *Ops) asForeignRO(ctx context.Context, db string, f func(tx pgx.Tx) error) error {
	fc, ok := o.Service.(ForeignConnector)
	if !ok {
		return problem.New(problem.UnsupportedOp, "This server cannot open a connection with event triggers switched off; it cannot look at a database that is not managed.")
	}
	c, err := fc.ForeignConn(ctx, db)
	if err != nil {
		return connectProblem(err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	tx, err := c.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return connectProblem(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return f(tx)
}

// fingerprintSQL names the instance that the connection reached.
const fingerprintSQL = `SELECT (SELECT system_identifier::pg_catalog.text FROM pg_catalog.pg_control_system()) || ':' || (SELECT timeline_id::pg_catalog.text FROM pg_catalog.pg_control_checkpoint()) || ':' || pg_catalog.pg_is_in_recovery()::pg_catalog.text`

// providerName maps pg_database.datlocprovider to its name.
func providerName(c string) string {
	switch c {
	case "i":
		return "icu"
	case "b":
		return "builtin"
	}
	return "libc"
}

// InspectDatabaseLocal reads this server's instance (the internal call POST /database/inspect, and the leader's own reading).
func (o *Ops) InspectDatabaseLocal(ctx context.Context, req DatabaseInspectRequest) (DatabaseInspection, error) {
	var out DatabaseInspection
	// A name that no operation of the control plane can handle is still read (without a connection), so that the preflight can say so (name_unsupported).
	unsupported := !dbNameRE.MatchString(req.Database) || protectedDB[req.Database]
	if len(req.Database) > 63 {
		return out, errors.New("the database name is too long")
	}
	if len(req.Roles) > 8 {
		return out, errors.New("too many roles")
	}
	var oid uint32
	var comment string
	var byService bool
	var prov string
	err := o.asService(ctx, "postgres", func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, fingerprintSQL).Scan(&out.Fingerprint); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, inspectDatabaseSQL, req.Database).Scan(&oid, &out.Owner, &out.OwnerSuper, &out.Encoding, &out.LcCollate, &out.LcCtype, &prov,
			&out.Template, &out.AllowConn, &comment, &byService, &out.SizeBytes, &out.Connections)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return err
		default:
			out.Exists = true
			if err := tx.QueryRow(ctx, syncCommitSQL, oid).Scan(&out.SyncCommit); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		// the roles are read whether the database is here or not: the owner must exist on every server
		names := append([]string{}, req.Roles...)
		if req.WithOwner && out.Owner != "" {
			names = append(names, out.Owner)
		}
		out.Roles = map[string]RoleFacts{}
		for _, r := range names {
			out.Roles[r] = RoleFacts{}
		}
		if len(names) == 0 {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT rolname::pg_catalog.text, rolsuper FROM pg_catalog.pg_roles WHERE rolname = ANY ($1::pg_catalog.text[])`, names)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			var f RoleFacts
			if err := rows.Scan(&n, &f.Super); err != nil {
				return err
			}
			f.Exists = true
			out.Roles[n] = f
		}
		return rows.Err()
	})
	if err != nil {
		return DatabaseInspection{}, wrap(err)
	}
	if !out.Exists {
		return out, nil
	}
	out.Provider = providerName(prov)
	out.Private = importdb.IsPrivate(req.Database, comment, byService)
	// No connection to a database that accepts none, to a template, or to the private database of a task (design section 4, the order of the checks).
	if !out.AllowConn || out.Template || out.Private || unsupported || req.Shallow {
		return out, nil
	}
	if err := o.inspectInside(ctx, req.Database, &out); err != nil {
		return DatabaseInspection{}, err
	}
	return out, nil
}

// inspectInside reads the database itself. It is a read of the catalog first; the schema kingres is read, and a function of it called, only when the shard
// extension is absent and the trust check of every extension of KingresDB has passed.
func (o *Ops) inspectInside(ctx context.Context, db string, out *DatabaseInspection) error {
	return o.asForeignRO(ctx, db, func(tx pgx.Tx) error {
		out.Connected = true
		rows, err := tx.Query(ctx, `SELECT extname::pg_catalog.text, extversion::pg_catalog.text FROM pg_catalog.pg_extension ORDER BY 1`)
		if err != nil {
			return err
		}
		have := map[string]string{}
		for rows.Next() {
			var e InspectedExtension
			if err := rows.Scan(&e.Name, &e.Version); err != nil {
				rows.Close()
				return err
			}
			out.Extensions = append(out.Extensions, e)
			have[e.Name] = e.Version
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		_, out.ShardPresent = have[extguard.Shard]
		// The trust of every extension of KingresDB that is installed, before anything of the schema kingres is read.
		var untrusted []string
		if len(have) > 0 {
			rs, err := extguard.VerifyAll(ctx, tx, extguard.All...)
			if err != nil {
				return err
			}
			for _, r := range rs {
				if r.Err != nil {
					untrusted = append(untrusted, r.Err.Error())
				}
			}
		}
		kingresExt := false
		for _, n := range extguard.All {
			if _, ok := have[n]; ok {
				kingresExt = true
			}
		}
		var schemaThere bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = 'kingres')`).Scan(&schemaThere); err != nil {
			return err
		}
		switch {
		case len(untrusted) > 0:
			out.SchemaForeign, out.SchemaDetail = true, strings.Join(untrusted, "; ")
		case schemaThere && !kingresExt:
			out.SchemaForeign, out.SchemaDetail = true, "the schema kingres exists and no extension of KingresDB owns it"
		}
		if err := tx.QueryRow(ctx, userObjectsSQL).Scan(&out.UserObjects); err != nil {
			return err
		}
		spRows, err := tx.Query(ctx, searchPathObjectsSQL)
		if err != nil {
			return err
		}
		for spRows.Next() {
			var s string
			if err := spRows.Scan(&s); err != nil {
				spRows.Close()
				return err
			}
			out.SearchPathObjects = append(out.SearchPathObjects, s)
		}
		spRows.Close()
		if err := spRows.Err(); err != nil {
			return err
		}
		out.EventTriggers, out.EventTriggersMore, err = readEventTriggers(ctx, tx)
		if err != nil {
			return err
		}
		out.LedgerVersion, out.LedgerPresent = have[extguard.Ledger]
		if !out.LedgerPresent || out.ShardPresent || out.SchemaForeign {
			return nil
		}
		return o.inspectLedger(ctx, tx, db, out)
	})
}

// inspectLedger reads the ledger that the database already has: the version against the library, the identity of the chain, whether its own verification is
// clean, and which other databases of the instance have the same identity. The trust check has passed (the caller).
func (o *Ops) inspectLedger(ctx context.Context, tx pgx.Tx, db string, out *DatabaseInspection) error {
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT default_version FROM pg_catalog.pg_available_extensions WHERE name = 'kingres_ledger'), '')`).Scan(&out.LedgerLibrary); err != nil {
		return err
	}
	var hasChain bool
	if err := tx.QueryRow(ctx, `SELECT pg_catalog.to_regclass('kingres.ledger_chain') IS NOT NULL`).Scan(&hasChain); err != nil {
		return err
	}
	if hasChain {
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.encode(chain_id, 'hex') FROM kingres.ledger_chain`).Scan(&out.LedgerChainID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if out.LedgerLibrary != "" && out.LedgerVersion != out.LedgerLibrary {
		out.LedgerVerifyProblems = -1 // stale: the check is refused before its own verification matters
		return nil
	}
	var inst bool
	if err := tx.QueryRow(ctx, `SELECT pg_catalog.to_regprocedure('kingres.ledger_verify(bigint,bigint)') IS NOT NULL`).Scan(&inst); err != nil {
		return err
	}
	if !inst {
		out.LedgerVerifyProblems = -2 // the extension is there and cannot verify itself: that is not a clean ledger
		return nil
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM kingres.ledger_verify()`).Scan(&out.LedgerVerifyProblems); err != nil {
		return err
	}
	if out.LedgerChainID == "" {
		return nil
	}
	shared, err := o.chainsEqualTo(ctx, db, out.LedgerChainID)
	if err != nil {
		return err
	}
	out.ChainSharedWith = shared
	return nil
}

// chainsEqualTo returns the other databases of this instance whose ledger has the chain identity id (a copy kept beside its source: the attestations of one are
// valid in the other).
func (o *Ops) chainsEqualTo(ctx context.Context, db, id string) ([]string, error) {
	var names []string
	err := o.asService(ctx, "postgres", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT datname::pg_catalog.text FROM pg_catalog.pg_database WHERE NOT datistemplate AND datallowconn AND datname NOT IN ($1, 'kingres_system') ORDER BY 1`, db)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			names = append(names, n)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	var same []string
	for _, n := range names {
		if strings.HasPrefix(n, importdb.Prefix) {
			continue
		}
		var got string
		err := o.asForeignRO(ctx, n, func(tx pgx.Tx) error {
			info, err := extguard.Verify(ctx, tx, extguard.Ledger)
			if err != nil || !info.Present {
				return nil // untrusted or absent: it has no readable chain
			}
			var has bool
			if err := tx.QueryRow(ctx, `SELECT pg_catalog.to_regclass('kingres.ledger_chain') IS NOT NULL`).Scan(&has); err != nil || !has {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT pg_catalog.encode(chain_id, 'hex') FROM kingres.ledger_chain`).Scan(&got); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			return nil
		})
		if err != nil {
			var pe interface{ SQLState() string }
			if errors.As(err, &pe) && pe.SQLState() == "3D000" { // dropped meanwhile
				continue
			}
			return nil, fmt.Errorf("reading the chain of %s: %w", n, err)
		}
		if got == id {
			same = append(same, n)
		}
	}
	return same, nil
}
