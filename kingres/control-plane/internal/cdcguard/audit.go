// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcguard

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The tgtype bits of the two guard triggers (src/include/catalog/pg_trigger.h): row 1, before 2, insert 4, delete 8, update 16, truncate 32.
const (
	rowTriggerType      = 1 | 2 | 4 | 8 | 16
	truncateTriggerType = 2 | 32
)

// Finding codes. Every finding names the table (or "" for a finding about a role or the function) and what differs, never a data value.
const (
	FOIDChanged         = "table_oid_changed"
	FTableMissing       = "table_missing"
	FOwnerChanged       = "owner_changed"
	FPublicPrivilege    = "public_privilege"
	FOwnerCanWrite      = "owner_can_write"
	FOtherCanWrite      = "other_role_can_write"
	FApplierPrivilege   = "applier_privilege_missing"
	FTriggerMissing     = "trigger_missing"
	FTriggerNotOrigin   = "trigger_not_enabled_origin"
	FTriggerWrongShape  = "trigger_wrong_shape"
	FTriggerWrongFunc   = "trigger_wrong_function"
	FTriggerWrongArg    = "trigger_wrong_argument"
	FFunctionMissing    = "function_missing"
	FFunctionChanged    = "function_changed"
	FFunctionOwner      = "function_owner_changed"
	FFunctionSettings   = "function_settings_changed"
	FOwnerRoleMember    = "owner_role_has_member"
	FApplyRoleMember    = "applier_role_has_member"
	FWriteAllDataMember = "pg_write_all_data_member"
	FSetReplicationRole = "session_replication_role_grant"
	FApplierPassword    = "applier_has_password"
	FApplierNoLogin     = "applier_cannot_login"
	FApplierSuperuser   = "applier_is_superuser"
	FRoleMissing        = "role_missing"
)

// ACLEntry is one privilege of one grantee ("" is PUBLIC).
type ACLEntry struct {
	Grantee string
	Priv    string
}

// TriggerObs is a trigger as the catalog shows it.
type TriggerObs struct {
	Name    string
	Enabled string // pg_trigger.tgenabled: O origin, D disabled, R replica, A always
	Type    int
	Func    string
	Arg     string
}

// TableObs is a mirrored table as one node shows it.
type TableObs struct {
	Table    Table
	Exists   bool
	OID      int64
	Owner    string
	ACL      []ACLEntry
	Triggers []TriggerObs
}

// Obs is what one node shows of a mirror's guard.
type Obs struct {
	Node   string
	Tables []TableObs

	FuncExists     bool
	FuncOwner      string
	FuncBodyDigest string
	FuncSecDef     bool
	FuncConfig     string

	OwnerRoleExists    bool
	ApplyRoleExists    bool
	ApplyCanLogin      bool
	ApplyHasPassword   bool
	ApplyIsSuperuser   bool
	OwnerRoleMembers   []string
	ApplyRoleMembers   []string
	WriteAllDataMember []string // non-superusers that are members of pg_write_all_data
	SetReplRoleGrantee []string // grantees of SET on session_replication_role ("" is PUBLIC)
}

// Expected is what the mirror's record says the guard must be.
type Expected struct {
	MirrorID    int64
	ServiceRole string
	// TableOIDs is the OID recorded at creation, per "schema.name".
	TableOIDs map[string]int64
}

// Finding is one difference that the audit raises as mirrorGuardBroken.
type Finding struct {
	Node   string
	Table  string
	Code   string
	Detail string
}

func (f Finding) String() string {
	return fmt.Sprintf("%s: %s %s %s", f.Node, f.Table, f.Code, f.Detail)
}

var writePrivs = map[string]bool{"INSERT": true, "UPDATE": true, "DELETE": true, "TRUNCATE": true}

// Audit compares what a node shows with what the guard must be (rule C6). It is pure: the keeper reads Obs on every node that holds the table or a partition and calls
// Audit on each. The result is sorted so that the same difference is the same alert.
func Audit(exp Expected, obs Obs) []Finding {
	var out []Finding
	add := func(table, code, detail string) { out = append(out, Finding{obs.Node, table, code, detail}) }
	own, apply := OwnerRole(exp.MirrorID), ApplyRole(exp.MirrorID)

	if !obs.OwnerRoleExists {
		add("", FRoleMissing, own)
	}
	if !obs.ApplyRoleExists {
		add("", FRoleMissing, apply)
	} else {
		if !obs.ApplyCanLogin {
			add("", FApplierNoLogin, apply)
		}
		if obs.ApplyHasPassword {
			add("", FApplierPassword, apply)
		}
		if obs.ApplyIsSuperuser {
			add("", FApplierSuperuser, apply)
		}
	}
	for _, m := range obs.OwnerRoleMembers {
		add("", FOwnerRoleMember, m)
	}
	for _, m := range obs.ApplyRoleMembers {
		if m != exp.ServiceRole {
			add("", FApplyRoleMember, m)
		}
	}
	for _, m := range obs.WriteAllDataMember {
		if m != exp.ServiceRole {
			add("", FWriteAllDataMember, m)
		}
	}
	for _, g := range obs.SetReplRoleGrantee {
		if g == "" {
			g = "PUBLIC"
		}
		if g != exp.ServiceRole {
			add("", FSetReplicationRole, g)
		}
	}
	if !obs.FuncExists {
		add("", FFunctionMissing, Schema+".guard")
	} else {
		if obs.FuncOwner != exp.ServiceRole {
			add("", FFunctionOwner, obs.FuncOwner)
		}
		if obs.FuncBodyDigest != GuardFunctionDigest() {
			add("", FFunctionChanged, "body digest differs")
		}
		if obs.FuncSecDef || !strings.Contains(obs.FuncConfig, "search_path") {
			add("", FFunctionSettings, "security definer or search_path")
		}
	}
	for _, t := range obs.Tables {
		name := t.Table.Schema + "." + t.Table.Name
		if !t.Exists {
			add(name, FTableMissing, "")
			continue
		}
		if want, ok := exp.TableOIDs[name]; ok && want != t.OID {
			add(name, FOIDChanged, fmt.Sprintf("recorded %d, found %d", want, t.OID))
		}
		if t.Owner != own {
			add(name, FOwnerChanged, t.Owner)
		}
		applierHas := map[string]bool{}
		for _, a := range t.ACL {
			switch {
			case a.Grantee == apply:
				applierHas[a.Priv] = true
			case a.Grantee == "" && writePrivs[a.Priv]:
				add(name, FPublicPrivilege, a.Priv)
			case a.Grantee == own && writePrivs[a.Priv]:
				add(name, FOwnerCanWrite, a.Priv)
			case writePrivs[a.Priv] && a.Grantee != exp.ServiceRole:
				add(name, FOtherCanWrite, a.Grantee+":"+a.Priv)
			}
		}
		for p := range writePrivs {
			if !applierHas[p] {
				add(name, FApplierPrivilege, p)
			}
		}
		rowOK, truncOK := false, false
		for _, tr := range t.Triggers {
			switch tr.Name {
			case TriggerName, TriggerName + "_truncate":
			default:
				continue
			}
			if tr.Enabled != "O" {
				add(name, FTriggerNotOrigin, tr.Name+" is "+tr.Enabled)
			}
			if tr.Func != Schema+".guard" {
				add(name, FTriggerWrongFunc, tr.Name+" calls "+tr.Func)
			}
			if tr.Arg != apply {
				add(name, FTriggerWrongArg, tr.Name)
			}
			switch {
			case tr.Name == TriggerName && tr.Type == rowTriggerType:
				rowOK = true
			case tr.Name == TriggerName+"_truncate" && tr.Type == truncateTriggerType:
				truncOK = true
			default:
				add(name, FTriggerWrongShape, fmt.Sprintf("%s has type %d", tr.Name, tr.Type))
			}
		}
		if t.Table.Reference {
			continue // no trigger can exist on a reference table (P25-16): the grants above are what the audit has
		}
		if !rowOK {
			add(name, FTriggerMissing, TriggerName)
		}
		if !truncOK {
			add(name, FTriggerMissing, TriggerName+"_truncate")
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Detail < b.Detail
	})
	return out
}

// Querier is what Observe needs of a connection (a *pgx.Conn or a pgx.Tx).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func strs(ctx context.Context, q Querier, sql string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Observe reads the guard of a mirror on the node q is connected to. The reads are plain catalog queries; `tables` are the mirror's tables.
func Observe(ctx context.Context, q Querier, node string, id int64, tables []Table) (Obs, error) {
	o := Obs{Node: node}
	own, apply := OwnerRole(id), ApplyRole(id)
	var err error
	for _, r := range []struct {
		name   string
		exists *bool
	}{{own, &o.OwnerRoleExists}, {apply, &o.ApplyRoleExists}} {
		if err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = $1)`, r.name).Scan(r.exists); err != nil {
			return o, err
		}
	}
	if o.ApplyRoleExists {
		if err = q.QueryRow(ctx, `SELECT rolcanlogin, rolpassword IS NOT NULL, rolsuper FROM pg_catalog.pg_authid WHERE rolname = $1`, apply).
			Scan(&o.ApplyCanLogin, &o.ApplyHasPassword, &o.ApplyIsSuperuser); err != nil {
			return o, err
		}
	}
	members := `SELECT pg_catalog.pg_get_userbyid(member) FROM pg_catalog.pg_auth_members WHERE roleid = $1::regrole ORDER BY 1`
	if o.OwnerRoleExists {
		if o.OwnerRoleMembers, err = strs(ctx, q, members, own); err != nil {
			return o, err
		}
	}
	if o.ApplyRoleExists {
		if o.ApplyRoleMembers, err = strs(ctx, q, members, apply); err != nil {
			return o, err
		}
	}
	if o.WriteAllDataMember, err = strs(ctx, q, `SELECT m.rolname FROM pg_catalog.pg_auth_members am JOIN pg_catalog.pg_roles m ON m.oid = am.member WHERE am.roleid = 'pg_write_all_data'::regrole AND NOT m.rolsuper ORDER BY 1`); err != nil {
		return o, err
	}
	if o.SetReplRoleGrantee, err = strs(ctx, q, `SELECT CASE WHEN a.grantee = 0 THEN '' ELSE pg_catalog.pg_get_userbyid(a.grantee) END FROM pg_catalog.pg_parameter_acl p, LATERAL pg_catalog.aclexplode(p.paracl) a WHERE p.parname = 'session_replication_role' AND a.privilege_type = 'SET' ORDER BY 1`); err != nil {
		return o, err
	}
	err = q.QueryRow(ctx, `SELECT true, pg_catalog.pg_get_userbyid(p.proowner), pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p.prosrc, 'UTF8')), 'hex'), p.prosecdef, COALESCE(p.proconfig::text, '')
		FROM pg_catalog.pg_proc p WHERE p.proname = 'guard' AND p.pronamespace = to_regnamespace($1)`, Schema).
		Scan(&o.FuncExists, &o.FuncOwner, &o.FuncBodyDigest, &o.FuncSecDef, &o.FuncConfig)
	if err != nil && err != pgx.ErrNoRows {
		return o, err
	}
	for _, t := range tables {
		to := TableObs{Table: t}
		var acl string
		err = q.QueryRow(ctx, `SELECT c.oid::int8, pg_catalog.pg_get_userbyid(c.relowner),
			COALESCE((SELECT string_agg(CASE WHEN a.grantee = 0 THEN '' ELSE pg_catalog.pg_get_userbyid(a.grantee) END || ':' || a.privilege_type, ',')
			          FROM pg_catalog.aclexplode(COALESCE(c.relacl, pg_catalog.acldefault('r', c.relowner))) a), '')
			FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind IN ('r', 'p')`, t.Schema, t.Name).Scan(&to.OID, &to.Owner, &acl)
		switch {
		case err == pgx.ErrNoRows:
			o.Tables = append(o.Tables, to)
			continue
		case err != nil:
			return o, err
		}
		to.Exists = true
		for _, e := range strings.Split(acl, ",") {
			if i := strings.LastIndexByte(e, ':'); i >= 0 {
				to.ACL = append(to.ACL, ACLEntry{Grantee: e[:i], Priv: e[i+1:]})
			}
		}
		rows, err := q.Query(ctx, `SELECT t.tgname, t.tgenabled::text, t.tgtype::int, p.pronamespace::regnamespace::text || '.' || p.proname, replace(encode(t.tgargs, 'escape'), '\000', '')
			FROM pg_catalog.pg_trigger t JOIN pg_catalog.pg_proc p ON p.oid = t.tgfoid
			WHERE t.tgrelid = $1::oid AND NOT t.tgisinternal ORDER BY t.tgname`, to.OID)
		if err != nil {
			return o, err
		}
		for rows.Next() {
			var tr TriggerObs
			if err := rows.Scan(&tr.Name, &tr.Enabled, &tr.Type, &tr.Func, &tr.Arg); err != nil {
				rows.Close()
				return o, err
			}
			to.Triggers = append(to.Triggers, tr)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return o, err
		}
		o.Tables = append(o.Tables, to)
	}
	return o, nil
}
