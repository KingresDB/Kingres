// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The list of trusted table owners (issue 57, ADR 0068, design trusted-table-owners-issue57.md).
//
// The cluster setting analytics.trustedOwners is a JSON array of entries {name, oids}: the role name and, for each server group, the OID that the role had on that group
// when it was listed (role OIDs differ between groups and are the same on the instances of one group). The check compares the OID of the owner of a table, so a role that
// was dropped and made again under the same name is not trusted, and a role that was renamed is. A group without a recorded OID trusts nothing until it is recorded.

// settingTrustedOwners is the key of the list in kingres_cp.cluster_setting.
const settingTrustedOwners = "analytics.trustedOwners"

// maxTrustedOwners is the largest list: a list that long is a decision to rethink the roles.
const maxTrustedOwners = 64

// AlertTrustedOwnerMissing is the alert of a listed role whose identity is missing or changed on some group.
const AlertTrustedOwnerMissing = "trustedOwnerMissing"

// trustedEntry is one entry of the list.
type trustedEntry struct {
	Name string            `json:"name"`
	OIDs map[string]uint32 `json:"oids"`
}

func decodeEntries(raw []byte) []trustedEntry {
	var es []trustedEntry
	if len(raw) == 0 || json.Unmarshal(raw, &es) != nil {
		return nil // a value that cannot be read trusts nobody
	}
	out := es[:0]
	for _, e := range es {
		if e.Name != "" {
			if e.OIDs == nil {
				e.OIDs = map[string]uint32{}
			}
			out = append(out, e)
		}
	}
	return out
}

func encodeEntries(es []trustedEntry) []byte {
	sort.Slice(es, func(i, j int) bool { return es[i].Name < es[j].Name })
	if es == nil {
		es = []trustedEntry{}
	}
	b, _ := json.Marshal(es)
	return b
}

func entryNames(es []trustedEntry) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.Name)
	}
	sort.Strings(out)
	return out
}

// readTrustSettings reads the switch and the list in the system database. A system database without the table or the keys means off and empty.
func readTrustSettings(ctx context.Context, x execer) (all bool, entries []trustedEntry, err error) {
	var have bool
	if err := x.QueryRow(ctx, `SELECT pg_catalog.to_regclass('kingres_cp.cluster_setting') IS NOT NULL`).Scan(&have); err != nil || !have {
		return false, nil, err
	}
	rows, err := x.Query(ctx, `SELECT key, value::text FROM kingres_cp.cluster_setting WHERE key = ANY($1)`, []string{settingNonSuperuserOwners, settingTrustedOwners})
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return false, nil, err
		}
		switch k {
		case settingNonSuperuserOwners:
			all = v == "true"
		case settingTrustedOwners:
			entries = decodeEntries([]byte(v))
		}
	}
	return all, entries, rows.Err()
}

// sqlRunner runs a read-only statement on one server's instance and returns the rows as values.
type sqlRunner func(ctx context.Context, sql string) ([][]any, error)

func (o *Ops) localRunner() sqlRunner {
	return func(ctx context.Context, sql string) ([][]any, error) {
		var out [][]any
		err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, sql)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				v, err := rows.Values()
				if err != nil {
					return err
				}
				out = append(out, v)
			}
			return rows.Err()
		})
		return out, err
	}
}

func (o *Ops) remoteRunner(server string) sqlRunner {
	return func(ctx context.Context, sql string) ([][]any, error) {
		if o.Remote == nil {
			return nil, errors.New("this server cannot read other servers")
		}
		rows, err := o.Remote.Query(ctx, server, sysdb.Database, sql)
		return wholeNumbers(rows), err
	}
}

// wholeNumbers gives the rows of another server the types that a local read has. The rows of the internal exec call travel as JSON, and JSON has one kind of number, so
// a bigint (the OID of a role, the id of a group) arrives as a float64; the readers of this file ask for an int64, and a role that the server does have was then read as a
// role with OID 0 (it was warned about as missing there and its identity never matched, so the alert trustedOwnerMissing never closed). A number that is whole and below
// 2^53 becomes an int64; any other value is left as it is.
func wholeNumbers(rows [][]any) [][]any {
	for _, r := range rows {
		for i, v := range r {
			if f, ok := v.(float64); ok && f == math.Trunc(f) && math.Abs(f) < 1<<53 {
				r[i] = int64(f)
			}
		}
	}
	return rows
}

// groupKeyVia is the key of the group of the instance that run reads: the shard group when the system database has the sharding catalogue, else the server
// (a server of a cluster without sharding is its own group; a primary that moved to another server shows as a group without a recorded OID until it is recorded).
func groupKeyVia(ctx context.Context, run sqlRunner, server string) (string, error) {
	rows, err := run(ctx, `SELECT pg_catalog.to_regclass('kingres.local_node') IS NOT NULL AND pg_catalog.to_regclass('kingres.node') IS NOT NULL`)
	if err != nil {
		return "", err
	}
	if len(rows) == 1 && len(rows[0]) == 1 {
		if b, _ := rows[0][0].(bool); b {
			g, err := run(ctx, `SELECT n.group_id FROM kingres.local_node l JOIN kingres.node n ON n.node_id = l.node_id LIMIT 1`)
			if err != nil {
				return "", err
			}
			if len(g) == 1 && len(g[0]) == 1 {
				return "g" + fmt.Sprint(g[0][0]), nil
			}
		}
	}
	return "s:" + server, nil
}

// ownerTrust reads the trust rule of the moment: the switch, the list and the group of this instance, in one picture. Without a connection to the system database the
// rule is "nobody but superusers".
func (o *Ops) ownerTrust(ctx context.Context) (ownerTrust, error) {
	t := ownerTrust{byOID: map[uint32]string{}, names: map[string]bool{}}
	if o.Service == nil {
		return t, nil
	}
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		all, entries, err := readTrustSettings(ctx, tx)
		if err != nil {
			return err
		}
		t.All = all
		if len(entries) == 0 {
			return nil
		}
		key, err := groupKeyVia(ctx, o.localRunner(), o.ServerHost)
		if err != nil {
			return err
		}
		t.Group = key
		for _, e := range entries {
			t.names[e.Name] = true
			if oid := e.OIDs[key]; oid != 0 {
				t.byOID[oid] = e.Name
			}
		}
		return nil
	})
	return t, wrap(err)
}

// --------------------------------------------------------------------- audit notes

// AuditNotes collects details that an operation adds to its audit event (role names and booleans only). The handler puts one in the context and copies it into the event
// when the call ends, whether it succeeded or not.
type AuditNotes struct {
	mu sync.Mutex
	m  map[string]any
}

// Details returns a copy of what was noted.
func (a *AuditNotes) Details() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]any, len(a.m))
	for k, v := range a.m {
		out[k] = v
	}
	return out
}

type auditNotesKey struct{}

// WithAuditNotes returns a context that carries notes.
func WithAuditNotes(ctx context.Context) (context.Context, *AuditNotes) {
	a := &AuditNotes{m: map[string]any{}}
	return context.WithValue(ctx, auditNotesKey{}, a), a
}

func auditNote(ctx context.Context, k string, v any) {
	if a, ok := ctx.Value(auditNotesKey{}).(*AuditNotes); ok {
		a.mu.Lock()
		a.m[k] = v
		a.mu.Unlock()
	}
}

// --------------------------------------------------------------------- the views of the servers

// serverView is what one server's instance says about roles.
type serverView struct {
	server string
	key    string
	byName map[string]uint32
	byOID  map[uint32]string
	// attrs are the facts of the roles found by name (superuser, can log in), read on that server.
	attrs map[string]roleFact
}

// views reads, on this server and on every other, the roles with these names and these OIDs. A server that cannot be read is listed in unread and trusts nothing.
func (o *Ops) views(ctx context.Context, names []string, oids []uint32) (views []serverView, unread []string) {
	runners := []serverRunner{{o.ServerHost, o.localRunner()}}
	for _, s := range o.others(ctx) {
		runners = append(runners, serverRunner{s.ID, o.remoteRunner(s.ID)})
	}
	return viewsVia(ctx, runners, names, oids)
}

// serverRunner is the reader of one server.
type serverRunner struct {
	server string
	run    sqlRunner
}

// viewsVia reads the roles with these names and OIDs through the given readers.
func viewsVia(ctx context.Context, runners []serverRunner, names []string, oids []uint32) (views []serverView, unread []string) {
	var conds []string
	for _, n := range names {
		lit, err := sqlx.QuoteLiteral(n)
		if err != nil {
			continue
		}
		conds = append(conds, "rolname = "+lit)
	}
	for _, id := range oids {
		conds = append(conds, "oid = "+strconv.FormatUint(uint64(id), 10))
	}
	for _, r := range runners {
		v := serverView{server: r.server, byName: map[string]uint32{}, byOID: map[uint32]string{}, attrs: map[string]roleFact{}}
		key, err := groupKeyVia(ctx, r.run, r.server)
		if err != nil {
			unread = append(unread, r.server)
			continue
		}
		v.key = key
		if len(conds) > 0 {
			rows, err := r.run(ctx, `SELECT r.rolname::text, r.oid::int8, r.rolsuper, r.rolcanlogin, `+attrTokens+` FROM pg_catalog.pg_roles r WHERE `+strings.Join(conds, " OR "))
			if err != nil {
				unread = append(unread, r.server)
				continue
			}
			for _, row := range rows {
				n, _ := row[0].(string)
				id, _ := row[1].(int64)
				v.byName[n], v.byOID[uint32(id)] = uint32(id), n
				su, _ := row[2].(bool)
				lg, _ := row[3].(bool)
				at, _ := row[4].(string)
				v.attrs[n] = roleFact{Exists: true, Super: su, CanLogin: lg, Attrs: strings.Split(at, ";")}
			}
		}
		views = append(views, v)
	}
	return views, unread
}

// --------------------------------------------------------------------- the change

type roleFact struct {
	Exists, Super, CanLogin bool
	// Attrs are the attributes and memberships that were read on a server, as name=value tokens (see attrQuery); two groups that disagree on any are not the same role.
	Attrs []string
}

// adminOnlyOfOthers is the condition on a row m of pg_auth_members (read with the alias m) that keeps it in the facts of a role, where granted names the alias of the pg_roles
// row of the role that the membership grants: a membership that can act as the role (INHERIT or SET) always, and a membership with neither (ADMIN OPTION only) unless it
// is one that the control plane makes itself when it makes a role (review of pull request #93). createRole makes two: the grant of the new role to kingres_admin and PostgreSQL's
// own grant of it to the creating administrator, a member of kingres_admin. They are made on the server that took the request only (the grant is not replicated), so every role that the
// API made would differ between its servers by them. They are matched by the member (kingres_admin, or a member of it) and by the granted role, which is an ordinary role that
// the API can make: not predefined (an OID from 16384), not a superuser and not a cluster role. An ADMIN-only membership of any other granted role (pg_execute_server_program, a
// superuser, kingres_ops) is not made by the control plane: it can grant the role to anyone, itself included, so a difference in it is a latent escalation path and is reported,
// also when its member is an administrator. What cannot be told apart is an ADMIN-only grant of an ordinary role to an administrator that nobody made through the API.
func adminOnlyOfOthers(granted string) string {
	clusterRoles := make([]string, len(cluster.ClusterRoles))
	for i, r := range cluster.ClusterRoles {
		clusterRoles[i] = "'" + r + "'"
	}
	return `(m.inherit_option OR m.set_option OR NOT (` + granted + `.oid::pg_catalog.int8 >= 16384 AND NOT ` + granted + `.rolsuper AND ` + granted + `.rolname NOT IN (` + strings.Join(clusterRoles, ", ") + `)
		AND EXISTS (SELECT 1 FROM pg_catalog.pg_roles ka WHERE ka.rolname = 'kingres_admin' AND (m.member = ka.oid OR pg_catalog.pg_has_role(m.member, ka.oid, 'MEMBER')))))`
}

// attrTokens is the SQL that makes the Attrs of a role of pg_roles aliased r: the flags, the roles it is a member of and the roles that are its members, each with the grantor.
// A membership with neither INHERIT nor SET is read unless it is one of the grants that createRole makes itself (see adminOnlyOfOthers).
var attrTokens = `concat_ws(';', 'login=' || r.rolcanlogin, 'superuser=' || r.rolsuper, 'createrole=' || r.rolcreaterole, 'createdb=' || r.rolcreatedb, 'replication=' || r.rolreplication, 'bypassrls=' || r.rolbypassrls,
		'memberof=' || coalesce((SELECT string_agg(g.rolname || '/' || coalesce(gr.rolname, ''), ',' ORDER BY g.rolname, gr.rolname) FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles g ON g.oid = m.roleid LEFT JOIN pg_catalog.pg_roles gr ON gr.oid = m.grantor WHERE m.member = r.oid AND ` + adminOnlyOfOthers("g") + `), ''),
		'members=' || coalesce((SELECT string_agg(g.rolname || '/' || coalesce(gr.rolname, ''), ',' ORDER BY g.rolname, gr.rolname) FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles g ON g.oid = m.member LEFT JOIN pg_catalog.pg_roles gr ON gr.oid = m.grantor WHERE m.roleid = r.oid AND ` + adminOnlyOfOthers("r") + `), ''))`

// differingAttrs names the attributes on which two readings of a role disagree.
func differingAttrs(a, b []string) []string {
	m := map[string]string{}
	for _, t := range a {
		k, v, _ := strings.Cut(t, "=")
		m[k] = v
	}
	var out []string
	for _, t := range b {
		k, v, _ := strings.Cut(t, "=")
		if m[k] != v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// roleFacts reads the facts of roles on this instance.
func (o *Ops) roleFacts(ctx context.Context, names []string) (map[string]roleFact, error) {
	out := map[string]roleFact{}
	if len(names) == 0 {
		return out, nil
	}
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT rolname::text, rolsuper, rolcanlogin FROM pg_catalog.pg_roles WHERE rolname = ANY($1)`, names)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n string
			var f roleFact
			if err := rows.Scan(&n, &f.Super, &f.CanLogin); err != nil {
				return err
			}
			f.Exists = true
			out[n] = f
		}
		return rows.Err()
	})
	return out, wrap(err)
}

// trustedPrep is a validated change of the list.
type trustedPrep struct {
	allowGroup  bool
	confirm     map[string]bool // roles whose differences between groups the administrator confirmed
	read        map[string]bool // the groups that were read by the add
	warnings    []string
	addIndex    map[string]int // the first index of a name in the request, for the field of an error
	add, remove []string
	entries     map[string]trustedEntry // the entries to put for the added names, with the OIDs read now
}

// validateTrustedOwners checks the request against the rules of section 4 of the design and reads the identity of every added role on every server.
func (o *Ops) validateTrustedOwners(ctx context.Context, u *api.TrustedOwnersUpdate) (*trustedPrep, []problem.FieldError, error) {
	var errs []problem.FieldError
	const base = "/analytics/trustedOwners"
	if len(u.Add) == 0 && len(u.Remove) == 0 {
		return nil, []problem.FieldError{field(base, "add or remove is required", "required")}, nil
	}
	p := &trustedPrep{entries: map[string]trustedEntry{}, allowGroup: u.AllowGroupRole, addIndex: map[string]int{}, confirm: map[string]bool{}, read: map[string]bool{}}
	for _, n := range u.ConfirmDifferences {
		p.confirm[n] = true
	}
	seen := map[string]bool{}
	for i, n := range u.Add {
		f := fmt.Sprintf("%s/add/%d", base, i)
		if _, err := sqlx.NewIdent(n); err != nil {
			errs = append(errs, field(f, "is not a valid role name", "pattern"))
			continue
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		p.addIndex[n] = i
		p.add = append(p.add, n)
	}
	removing := map[string]bool{}
	for i, n := range u.Remove {
		f := fmt.Sprintf("%s/remove/%d", base, i)
		if _, err := sqlx.NewIdent(n); err != nil {
			errs = append(errs, field(f, "is not a valid role name", "pattern"))
			continue
		}
		if !removing[n] {
			removing[n] = true
			p.remove = append(p.remove, n)
		}
	}
	for i, n := range u.Add {
		if removing[n] {
			errs = append(errs, field(fmt.Sprintf("%s/add/%d", base, i), "the same role is in add and in remove", "conflict"))
		}
	}
	facts, err := o.roleFacts(ctx, p.add)
	if err != nil {
		return nil, nil, err
	}
	for i, n := range u.Add {
		f := fmt.Sprintf("%s/add/%d", base, i)
		r, ok := facts[n]
		switch {
		case !ok:
			if _, e := sqlx.NewIdent(n); e == nil {
				errs = append(errs, field(f, "no such role", "not_found"))
			}
		case r.Super:
			errs = append(errs, field(f, "a superuser is trusted already", "already_trusted"))
		case isClusterRole(n):
			errs = append(errs, field(f, "a cluster role is a group of people: trusting it trusts every member", "group_role"))
		case !r.CanLogin && !u.AllowGroupRole:
			errs = append(errs, field(f, "the role cannot log in, so it is a group: trusting it trusts every member; send allowGroupRole true if that is meant", "group_role"))
		}
	}
	sort.Strings(p.add)
	sort.Strings(p.remove)
	if len(errs) > 0 {
		return nil, errs, nil
	}
	return p, nil, nil
}

// bindEntries reads the roles to add on every server, under the lock of the list, and applies to each one the rules of the add: the role of every group that is read must
// be one that the administrator may list (not a superuser, not a cluster role, able to log in unless the request confirms a group). A group that cannot be read, or that has
// no such role, gets no identity and trusts nothing; a role is never bound by its name to a group that was not checked.
func (o *Ops) bindEntries(ctx context.Context, p *trustedPrep) []problem.FieldError {
	if len(p.add) == 0 {
		return nil
	}
	var errs []problem.FieldError
	views, unread := o.views(ctx, p.add, nil)
	for _, v := range views {
		p.read[v.key] = true
	}
	for _, s := range unread {
		p.warnings = append(p.warnings, "server "+s+" could not be read: no identity is bound there, the role is trusted nowhere on its group until it is added again")
	}
	for _, n := range p.add {
		f := fmt.Sprintf("/analytics/trustedOwners/add/%d", p.addIndex[n])
		e := trustedEntry{Name: n, OIDs: map[string]uint32{}}
		bad := false
		var first *serverView
		for vi := range views {
			v := views[vi]
			oid := v.byName[n]
			if oid == 0 {
				p.warnings = append(p.warnings, fmt.Sprintf("server %s has no role %q: it is trusted nowhere on that group", v.server, n))
				continue
			}
			a := v.attrs[n]
			// the same name on another group must be the same role: every attribute and membership is compared with the first group that was read
			if first == nil {
				first = &views[vi]
			} else if d := differingAttrs(first.attrs[n].Attrs, a.Attrs); len(d) > 0 && !p.confirm[n] {
				errs = append(errs, field(f, fmt.Sprintf("the role of that name differs between servers %s and %s (%s): it may be another role; check it on each server, then send confirmDifferences with the name to bind it", first.server, v.server, strings.Join(d, ", ")), "groups_differ"))
				bad = true
			}
			switch {
			case a.Super:
				errs = append(errs, field(f, "the role of that name on server "+v.server+" is a superuser: a superuser is trusted already, and a role that differs between servers is not listed", "already_trusted"))
				bad = true
			case isClusterRole(n):
				errs = append(errs, field(f, "a cluster role is a group of people: trusting it trusts every member", "group_role"))
				bad = true
			case !a.CanLogin && !p.allowGroup:
				errs = append(errs, field(f, "the role of that name on server "+v.server+" cannot log in, so it is a group: send allowGroupRole true if that is meant", "group_role"))
				bad = true
			}
			if _, dup := e.OIDs[v.key]; !dup {
				e.OIDs[v.key] = oid
			}
		}
		if !bad && len(e.OIDs) == 0 {
			errs = append(errs, field(f, "no server could be read or has this role, so no identity can be bound", "not_bound"))
			bad = true
		}
		if !bad {
			p.entries[n] = e
		}
	}
	return errs
}

// applyTrustedOwners runs inside the transaction of UpdateClusterSettings, after the advisory lock was taken: it reads the list, applies the change and writes it.
func applyTrustedOwners(ctx context.Context, tx pgx.Tx, p *trustedPrep) (before, after []trustedEntry, added, removed, rebound []string, err error) {
	_, before, err = readTrustSettings(ctx, tx)
	if err != nil {
		return
	}
	cur := map[string]trustedEntry{}
	for _, e := range before {
		cur[e.Name] = e
	}
	for _, n := range p.remove {
		if _, ok := cur[n]; ok {
			delete(cur, n)
			removed = append(removed, n)
		}
	}
	for _, n := range p.add {
		ne := p.entries[n]
		if old, ok := cur[n]; ok {
			// a group that was not read by this add keeps the identity that was bound for it; a group that was read and has no such role loses it
			for g, id := range old.OIDs {
				if !p.read[g] {
					if _, set := ne.OIDs[g]; !set {
						ne.OIDs[g] = id
					}
				}
			}
			if !sameOIDs(old.OIDs, ne.OIDs) {
				rebound = append(rebound, n)
			}
		} else {
			added = append(added, n)
		}
		cur[n] = ne
	}
	if len(cur) > maxTrustedOwners {
		err = problem.Validation("The settings are invalid.", field("/analytics/trustedOwners/add", fmt.Sprintf("the list may have at most %d entries; use the cluster rules of the roles instead of a long list", maxTrustedOwners), "too_many"))
		return
	}
	after = make([]trustedEntry, 0, len(cur))
	for _, e := range cur {
		after = append(after, e)
	}
	raw := encodeEntries(after)
	_, err = tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2::jsonb) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, settingTrustedOwners, string(raw))
	return
}

func sameOIDs(a, b map[string]uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func lockTrustedOwners(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext($1), pg_catalog.hashtext($2))`, "kingres_cp.cluster_setting", settingTrustedOwners)
	return err
}

// noteTrustChange puts the details of a change of the analytics settings into the audit event.
func noteTrustChange(ctx context.Context, p *trustedPrep, switchAsked bool, swBefore, swAfter bool, listAsked bool, before, after []trustedEntry, added, removed, rebound []string, switchOn bool) {
	d := map[string]any{}
	if listAsked {
		l := map[string]any{"added": emptyNames(added), "removed": emptyNames(removed), "before": entryNames(before), "after": entryNames(after), "switchOn": switchOn}
		if len(rebound) > 0 {
			l["rebound"] = rebound
		}
		if p != nil {
			// the identity that was bound for each added role, by group: the OIDs that the add read
			bound := map[string]map[string]uint32{}
			for _, e := range after {
				for _, n := range p.add {
					if e.Name == n {
						bound[n] = e.OIDs
					}
				}
			}
			l["bound"] = bound
			if len(p.warnings) > 0 {
				l["warnings"] = p.warnings
			}
		}
		d["trustedOwners"] = l
	}
	if switchAsked {
		d["allowNonSuperuserOwners"] = map[string]any{"before": swBefore, "after": swAfter}
	}
	auditNote(ctx, "analytics", d)
}

func emptyNames(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// dropTrustedEntryFirst removes the entries of a role that is about to be dropped (by name, or by its OID on this group), as its own step: a failure of the drop then leaves a
// role that is not trusted, never a trusted name without a role.
func (o *Ops) dropTrustedEntryFirst(ctx context.Context, role string) error {
	if o.Service == nil {
		return nil
	}
	var removed []string
	var before, after []trustedEntry
	var sw bool
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		if err := lockTrustedOwners(ctx, tx); err != nil {
			return err
		}
		all, entries, err := readTrustSettings(ctx, tx)
		if err != nil {
			return err
		}
		sw = all
		if len(entries) == 0 {
			return nil
		}
		key, err := groupKeyVia(ctx, o.localRunner(), o.ServerHost)
		if err != nil {
			return err
		}
		var oid uint32
		var id int64
		if tx.QueryRow(ctx, `SELECT oid::int8 FROM pg_catalog.pg_roles WHERE rolname = $1`, role).Scan(&id) == nil {
			oid = uint32(id)
		}
		before = entries
		for _, e := range entries {
			if e.Name == role || (oid != 0 && e.OIDs[key] == oid) {
				removed = append(removed, e.Name)
				continue
			}
			after = append(after, e)
		}
		if len(removed) == 0 {
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2::jsonb) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
			settingTrustedOwners, string(encodeEntries(after)))
		return err
	})
	if err != nil {
		return wrap(err)
	}
	if len(removed) > 0 {
		sort.Strings(removed)
		auditNote(ctx, "trustedOwnerRemoved", removed)
		auditNote(ctx, "analytics", map[string]any{"trustedOwners": map[string]any{"added": []string{}, "removed": removed, "before": entryNames(before), "after": entryNames(after), "switchOn": sw}})
	}
	return nil
}

// --------------------------------------------------------------------- the read

// TrustedOwnersView returns the listed names and what is true of each listed role now, for GET /settings/cluster. The identity is the one on this server's group.
func (o *Ops) TrustedOwnersView(ctx context.Context) ([]string, []api.TrustedOwnerInfo, error) {
	names := []string{}
	infos := []api.TrustedOwnerInfo{}
	if o == nil || o.Service == nil {
		return names, infos, nil
	}
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		_, entries, err := readTrustSettings(ctx, tx)
		if err != nil || len(entries) == 0 {
			return err
		}
		key, err := groupKeyVia(ctx, o.localRunner(), o.ServerHost)
		if err != nil {
			return err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
		for _, e := range entries {
			names = append(names, e.Name)
			in := api.TrustedOwnerInfo{Name: e.Name, Members: []string{}, BoundGroups: map[string]uint32{}}
			for g, id := range e.OIDs {
				in.BoundGroups[g] = id
			}
			var oid int64
			var login bool
			byName := tx.QueryRow(ctx, `SELECT oid::int8, rolcanlogin FROM pg_catalog.pg_roles WHERE rolname = $1`, e.Name).Scan(&oid, &login) == nil
			rec := e.OIDs[key]
			var holder string
			if rec != 0 {
				_ = tx.QueryRow(ctx, `SELECT rolname::text FROM pg_catalog.pg_roles WHERE oid = $1::int8::oid`, int64(rec)).Scan(&holder)
			}
			switch {
			case rec == 0:
				in.Identity = "pending"
			case holder == e.Name:
				in.Identity = "ok"
			case holder != "":
				in.Identity = "renamed"
			case byName:
				in.Identity = "changed"
			default:
				in.Identity = "missing"
			}
			who := e.Name
			if holder != "" {
				who = holder
				in.Exists = true
				_ = tx.QueryRow(ctx, `SELECT rolcanlogin FROM pg_catalog.pg_roles WHERE rolname = $1`, holder).Scan(&in.CanLogin)
			} else if byName {
				in.Exists, in.CanLogin = true, login
			}
			if in.Exists {
				rows, err := tx.Query(ctx, `WITH RECURSIVE m(member) AS (
					SELECT a.member FROM pg_catalog.pg_auth_members a JOIN pg_catalog.pg_roles r ON r.oid = a.roleid WHERE r.rolname = $1
					UNION SELECT a.member FROM pg_catalog.pg_auth_members a JOIN m ON a.roleid = m.member)
					SELECT r.rolname::text FROM m JOIN pg_catalog.pg_roles r ON r.oid = m.member ORDER BY 1 LIMIT 51`, who)
				if err != nil {
					return err
				}
				for rows.Next() {
					var n string
					if err := rows.Scan(&n); err != nil {
						rows.Close()
						return err
					}
					in.Members = append(in.Members, n)
				}
				rows.Close()
				if len(in.Members) > 50 {
					in.Members, in.MembersMore = in.Members[:50], true
				}
			}
			infos = append(infos, in)
		}
		return nil
	})
	return names, infos, wrap(err)
}

// --------------------------------------------------------------------- the alert

// CheckTrustedOwnerAlerts raises the critical alert trustedOwnerMissing for every listed role whose identity is missing or changed on a server that can be read, clears it
// when the identity is right again or the entry is gone, and records the OID of a group that has none (a group that joined after the role was listed). It never
// overwrites an OID that is recorded.
func (o *Ops) CheckTrustedOwnerAlerts(ctx context.Context, sink partsched.Alerts) error {
	if o.Service == nil {
		return nil
	}
	var entries []trustedEntry
	if err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		var err error
		_, entries, err = readTrustSettings(ctx, tx)
		return err
	}); err != nil {
		return wrap(err)
	}
	names := entryNames(entries)
	var oids []uint32
	for _, e := range entries {
		for _, id := range e.OIDs {
			oids = append(oids, id)
		}
	}
	want := map[string]string{}
	wantSev := map[string]string{}
	allRead := true
	if len(entries) > 0 {
		views, unread := o.views(ctx, names, oids)
		allRead = len(unread) == 0
		for _, e := range entries {
			var bad, pending []string
			for _, v := range views {
				rec := e.OIDs[v.key]
				if rec == 0 {
					// A group with no recorded identity trusts nothing, and nothing here fills it: whichever role has the name there may be another role. Only an
					// explicit add by an administrator, which checks the role on every server, records it.
					pending = append(pending, v.server)
					continue
				}
				if v.byOID[rec] == "" {
					bad = append(bad, v.server)
				}
			}
			if len(bad) > 0 {
				sort.Strings(bad)
				wantSev["role:"+api.SubjectEscape(e.Name)] = "critical"
				want["role:"+api.SubjectEscape(e.Name)] = fmt.Sprintf("The role %q is on the list of trusted table owners, but the role that was listed no longer exists on server %s (it was dropped, or dropped and made again): "+
					"it is trusted nowhere there. Remove it from the list, and add it again if the new role is to be trusted.", e.Name, strings.Join(bad, ", "))
			}
			if len(pending) > 0 {
				if _, ok := want["role:"+api.SubjectEscape(e.Name)]; !ok {
					sort.Strings(pending)
					wantSev["role:"+api.SubjectEscape(e.Name)] = "warning"
					want["role:"+api.SubjectEscape(e.Name)] = fmt.Sprintf("The role %q is on the list of trusted table owners, but no identity is recorded for it on server %s (a group that joined after it was listed, or a server that could not be read when it was added): "+
						"it is trusted nowhere there, and nothing records it by itself, because a role of the same name there may be another role. Check the role on that server, then add it again: the add reads and checks it on every server.", e.Name, strings.Join(pending, ", "))
				}
			}
		}
	}
	var first error
	open, err := sink.Open(ctx, []string{AlertTrustedOwnerMissing})
	if err != nil {
		return err
	}
	subs := make([]string, 0, len(want))
	for s := range want {
		subs = append(subs, s)
	}
	sort.Strings(subs)
	for _, s := range subs {
		if err := sink.Raise(ctx, AlertTrustedOwnerMissing, wantSev[s], s, want[s]); err != nil && first == nil {
			first = err
		}
	}
	for _, a := range open {
		if _, ok := want[a.Subject]; ok {
			continue
		}
		// the entry is gone, or the identity is right on every server that could be read; an unread server keeps what was open
		stillListed := false
		for _, n := range names {
			if "role:"+api.SubjectEscape(n) == a.Subject {
				stillListed = true
			}
		}
		if stillListed && !allRead {
			continue
		}
		if err := sink.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}
