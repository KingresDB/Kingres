// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The rules of an ldap rule (design 4.3a A.2, A.6, A.9): the reference and its tuple, the acknowledgement of the exposure, the TLS of the directory and the names of
// the roles that the rule can match.

// ldapRoleNameRE is the allow list of a role name that an ldap rule may match: letters, digits and . _ - @ (no , + = " < > ; \ * ( ) / # | & ! ~, no control
// character, no non-ASCII: a stated usability limit). It is applied to login roles only.
var ldapRoleNameRE = regexp.MustCompile(`^[A-Za-z0-9._@-]+$`)

// ruleTuple is the tuple that an ldap rule with a reference sends its password to.
func ruleTuple(id string, o *api.NetworkRuleOptions) secretstore.Tuple {
	return secretstore.Tuple{SecretID: id, Servers: o.Servers, Scheme: o.Scheme, Port: o.Port, StartTLS: o.StartTLS, BindDN: o.BindDN, BaseDN: o.BaseDN}
}

// referenceUsedBefore tells whether any stored revision of the rules named the reference (the revision rows of network_rule), so that a later rule set that
// resends the rules does not need the acknowledgement again.
func (o *Ops) referenceUsedBefore(ctx context.Context, ref string) (bool, error) {
	if o.refUsedOverride != nil {
		return o.refUsedOverride(ref), nil
	}
	var n int
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.network_rule WHERE rule->'options'->>'bindPasswordRef' = $1`, ref).Scan(&n)
	})
	return n > 0, err
}

// loginRoles lists the roles that can log in.
func (o *Ops) loginRoles(ctx context.Context) ([]string, error) {
	if o.loginRolesOverride != nil {
		return o.loginRolesOverride(ctx)
	}
	var out []string
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT rolname FROM pg_catalog.pg_roles WHERE rolcanlogin ORDER BY rolname")
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return out, err
}

// matchedLoginRoles are the login roles that a rule can match: every login role for users "all", the listed names otherwise.
func matchedLoginRoles(r api.NetworkAccessRule, login []string) []string {
	for _, u := range r.Users {
		if u == "all" {
			return login
		}
	}
	var out []string
	for _, u := range r.Users {
		for _, l := range login {
			if l == u {
				out = append(out, l)
			}
		}
	}
	return out
}

// checkLdapRules is the part of the validation of a rule set that belongs to the ldap rules: a reference must exist and carry the tuple of the rule, the exposure is
// acknowledged by the rule that first names a reference, every server that can be read verifies the TLS of the directory, and no login role that a rule can match
// has a name that could change the DN or the filter. cur is the rule set in force.
func (o *Ops) checkLdapRules(ctx context.Context, next, cur []api.NetworkAccessRule) error {
	var ldap []api.NetworkAccessRule
	for _, r := range next {
		if r.Method == "ldap" {
			ldap = append(ldap, r)
		}
	}
	if len(ldap) == 0 {
		return nil
	}
	var fields []problem.FieldError
	for i, r := range next {
		if r.Method != "ldap" || r.Options == nil || r.Options.BindPasswordRef == "" {
			continue
		}
		if !secretstore.StoredPasswordAvailable() {
			fields = append(fields, field(fmt.Sprintf("/rules/%d/options/bindPasswordRef", i), secretstore.HeldOutMessage, "unsupported"))
			continue
		}
		path := fmt.Sprintf("/rules/%d/options", i)
		ref := r.Options.BindPasswordRef
		rec, have, err := o.secretRecs().get(ctx, ref)
		if err != nil {
			return wrap(err)
		}
		if !have || rec.Deleted {
			fields = append(fields, field(path+"/bindPasswordRef", "no stored bind password has this reference: store it first with setLdapBindSecret", "not_found"))
			continue
		}
		want, err := ruleTuple(ref, r.Options).Canonical()
		if err != nil || secretstore.TupleDigest(want) != rec.TupleDigest {
			fields = append(fields, field(path, "the servers, scheme, port, startTls, bindDn or baseDn of the rule differ from those of the stored password: use a new reference name and store its password again", "tuple_differs"))
			continue
		}
		if !r.Options.AcknowledgeClearPassword && referencesOf(cur, ref) == 0 {
			used, err := o.referenceUsedBefore(ctx, ref)
			if err != nil {
				return wrap(err)
			}
			if !used {
				fields = append(fields, field(path+"/acknowledgeClearPassword", "must be true: the administrator has read that the bind password is sealed in the store of every server (the access file carries only a reference) and that code that runs as the server user can read it", "required"))
			}
		}
	}
	if len(fields) > 0 {
		return unprocessable("The rule set is invalid.", fields...)
	}
	// the TLS of the directory, on every server that can be read
	var bad []string
	for _, m := range o.secretMembers(ctx) {
		st, err := o.serverHostFacts(ctx, m)
		if err != nil {
			// A server whose TLS state cannot be established (down, or an older peer without the facts call) is refused like one that does not verify: it
			// would write the rule as reject, and a rule that no server can use is not stored (design A.9, fail closed).
			bad = append(bad, m+" (its TLS setting could not be read)")
			continue
		}
		if st.BuildOptions.LDAP && !st.LdapTLS.Verified {
			bad = append(bad, m)
		}
	}
	if len(bad) > 0 {
		return unprocessable("The rule set is invalid.", field("/rules", "the LDAP client library of "+strings.Join(bad, ", ")+" does not verify the certificate of the directory (TLS_REQCERT never, allow or try, or a setting that cannot be read): an ldap rule would send passwords over a channel without authentication", "ldap_tls_unverified"))
	}
	// the names of the roles that a rule can match
	login, err := o.loginRoles(ctx)
	if err != nil {
		return wrap(err)
	}
	seen := map[string]bool{}
	for _, r := range ldap {
		for _, name := range matchedLoginRoles(r, login) {
			if !ldapRoleNameRE.MatchString(name) && !seen[name] {
				seen[name] = true
				fields = append(fields, field("/rules", "the role "+quoteName(name)+" can log in, matches an ldap rule and has a name with a character outside letters, digits and . _ - @: it could change the DN or the filter of the directory request; rename the role or list the users of the rule", "unsafe_role_name"))
			}
		}
	}
	if len(fields) > 0 {
		return unprocessable("The rule set is invalid.", fields...)
	}
	return nil
}

// quoteName makes a role name printable in a message: control characters are shown as ?.
func quoteName(s string) string {
	b := []rune(s)
	if len(b) > 63 {
		b = b[:63]
	}
	for i, r := range b {
		if r < 0x20 || r == 0x7f {
			b[i] = '?'
		}
	}
	return "\"" + string(b) + "\""
}

// CheckLdapRoleNames is the monitor of design A.6: a login role created or renamed by SQL (a superuser, or a role with CREATEROLE) after the rule was made can have
// a name that changes the DN or the filter. While an ldap rule can match such a role the alert ldapRoleNameUnsafe is raised, critical for a simple bind (PostgreSQL
// checks nothing there), warning for search and bind (which refuses * ( ) \ / itself). A NOLOGIN role cannot be matched by a login and never raises it.
func (o *Ops) CheckLdapRoleNames(ctx context.Context, sink partsched.Alerts) error {
	rules, err := o.storedRules(ctx)
	if err != nil {
		return err
	}
	login, err := o.loginRoles(ctx)
	if err != nil {
		return err
	}
	want := map[string]string{} // subject -> severity
	for _, r := range rules {
		if r.Method != "ldap" {
			continue
		}
		sev := "warning"
		if r.Options != nil && (r.Options.Prefix != "" || r.Options.Suffix != "") {
			sev = "critical"
		}
		for _, name := range matchedLoginRoles(r, login) {
			if ldapRoleNameRE.MatchString(name) {
				continue
			}
			sub := "role:" + api.SubjectEscape(name)
			if want[sub] != "critical" {
				want[sub] = sev
			}
		}
	}
	open, err := sink.Open(ctx, []string{AlertLdapRoleNameUnsafe})
	if err != nil {
		return err
	}
	subs := make([]string, 0, len(want))
	for s := range want {
		subs = append(subs, s)
	}
	sort.Strings(subs)
	var first error
	for _, s := range subs {
		msg := "A role that can log in has a name with a character outside letters, digits and . _ - @, and an ldap rule can match it: the name could change the DN or the filter of the directory request. Rename the role or list the users of the rule."
		if err := sink.Raise(ctx, AlertLdapRoleNameUnsafe, want[s], s, msg); err != nil && first == nil {
			first = err
		}
	}
	for _, a := range open {
		if _, ok := want[a.Subject]; !ok {
			if err := sink.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}
