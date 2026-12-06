import fs from 'node:fs'
function ed(f,pairs){let s=fs.readFileSync(f,'utf8');const crlf=s.includes('\r\n');if(crlf)s=s.replace(/\r\n/g,'\n');for(const [a,b] of pairs){const n=s.split(a).length-1;if(n!==1){console.error('count',n,f,a.slice(0,70));process.exit(1)}s=s.replace(a,()=>b)}if(crlf)s=s.replace(/\n/g,'\r\n');fs.writeFileSync(f,s)}
const f='internal/ops/ownertrust.go'
ed(f,[
[`type roleFact struct {
	Exists, Super, CanLogin bool
}`,`type roleFact struct {
	Exists, Super, CanLogin bool
	// Attrs are the attributes and memberships that were read on a server, as name=value tokens (see attrQuery); two groups that disagree on any are not the same role.
	Attrs []string
}

// attrTokens is the SQL that makes the Attrs of a role of pg_roles aliased r: the flags, the roles it is a member of and the roles that are its members, each with the grantor.
const attrTokens = \`concat_ws(';', 'login=' || r.rolcanlogin, 'superuser=' || r.rolsuper, 'createrole=' || r.rolcreaterole, 'createdb=' || r.rolcreatedb, 'replication=' || r.rolreplication, 'bypassrls=' || r.rolbypassrls,
		'memberof=' || coalesce((SELECT string_agg(g.rolname || '/' || coalesce(gr.rolname, ''), ',' ORDER BY g.rolname, gr.rolname) FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles g ON g.oid = m.roleid LEFT JOIN pg_catalog.pg_roles gr ON gr.oid = m.grantor WHERE m.member = r.oid), ''),
		'members=' || coalesce((SELECT string_agg(g.rolname || '/' || coalesce(gr.rolname, ''), ',' ORDER BY g.rolname, gr.rolname) FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles g ON g.oid = m.member LEFT JOIN pg_catalog.pg_roles gr ON gr.oid = m.grantor WHERE m.roleid = r.oid), ''))\`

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
}`],
[`SELECT rolname::text, oid::int8, rolsuper, rolcanlogin FROM pg_catalog.pg_roles WHERE \`+strings.Join(conds, " OR "))`,`SELECT r.rolname::text, r.oid::int8, r.rolsuper, r.rolcanlogin, \`+attrTokens+\` FROM pg_catalog.pg_roles r WHERE \`+strings.Join(conds, " OR "))`],
[`				v.attrs[n] = roleFact{Exists: true, Super: su, CanLogin: lg}`,`				at, _ := row[4].(string)
				v.attrs[n] = roleFact{Exists: true, Super: su, CanLogin: lg, Attrs: strings.Split(at, ";")}`],
[`	allowGroup  bool
	addIndex `,`	allowGroup  bool
	confirm     map[string]bool // roles whose differences between groups the administrator confirmed
	read        map[string]bool // the groups that were read by the add
	warnings    []string
	addIndex `],
[`p := &trustedPrep{entries: map[string]trustedEntry{}, allowGroup: u.AllowGroupRole, addIndex: map[string]int{}}`,`p := &trustedPrep{entries: map[string]trustedEntry{}, allowGroup: u.AllowGroupRole, addIndex: map[string]int{}, confirm: map[string]bool{}, read: map[string]bool{}}
	for _, n := range u.ConfirmDifferences {
		p.confirm[n] = true
	}`],
[`	var errs []problem.FieldError
	views, _ := o.views(ctx, p.add, nil)
	for _, n := range p.add {`,`	var errs []problem.FieldError
	views, unread := o.views(ctx, p.add, nil)
	for _, v := range views {
		p.read[v.key] = true
	}
	for _, s := range unread {
		p.warnings = append(p.warnings, "server "+s+" could not be read: no identity is bound there, the role is trusted nowhere on its group until it is added again")
	}
	for _, n := range p.add {`],
[`		bad := false
		for _, v := range views {
			oid := v.byName[n]
			if oid == 0 {
				continue
			}
			a := v.attrs[n]`,`		bad := false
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
			}`],
[`		if !bad {
			p.entries[n] = e
		}`,`		if !bad && len(e.OIDs) == 0 {
			errs = append(errs, field(f, "no server could be read or has this role, so no identity can be bound", "not_bound"))
			bad = true
		}
		if !bad {
			p.entries[n] = e
		}`],
[`		ne := p.entries[n]
		if old, ok := cur[n]; ok {`,`		ne := p.entries[n]
		if old, ok := cur[n]; ok {
			// a group that was not read by this add keeps the identity that was bound for it; a group that was read and has no such role loses it
			for g, id := range old.OIDs {
				if !p.read[g] {
					if _, set := ne.OIDs[g]; !set {
						ne.OIDs[g] = id
					}
				}
			}`],
// info: bound groups
[`			in := api.TrustedOwnerInfo{Name: e.Name, Members: []string{}}`,`			in := api.TrustedOwnerInfo{Name: e.Name, Members: []string{}, BoundGroups: map[string]uint32{}}
			for g, id := range e.OIDs {
				in.BoundGroups[g] = id
			}`],
// audit: bound
[`func noteTrustChange(ctx context.Context, switchAsked bool, swBefore, swAfter bool, listAsked bool, before, after []trustedEntry, added, removed, rebound []string, switchOn bool) {`,`func noteTrustChange(ctx context.Context, p *trustedPrep, switchAsked bool, swBefore, swAfter bool, listAsked bool, before, after []trustedEntry, added, removed, rebound []string, switchOn bool) {`],
[`		if len(rebound) > 0 {
			l["rebound"] = rebound
		}`,`		if len(rebound) > 0 {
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
		}`],
])
ed('internal/ops/settings.go',[
[`noteTrustChange(ctx, switchAsked, swBefore, swAfter, true, before, after, added, removed, rebound, swAfter)`,`noteTrustChange(ctx, prep, switchAsked, swBefore, swAfter, true, before, after, added, removed, rebound, swAfter)
			if len(prep.warnings) > 0 {
				auditNote(ctx, "trustedOwnersWarnings", prep.warnings)
			}`],
[`noteTrustChange(ctx, true, swBefore,`,`noteTrustChange(ctx, nil, true, swBefore,`]])
ed('internal/ops/ownertrust.go',[[`	for _, e := range before`,`	for _, e := range before`]].slice(0,0))
ed('internal/api/misc.go',[
[`	AllowGroupRole bool     \`json:"allowGroupRole,omitempty"\`
}`,`	AllowGroupRole bool     \`json:"allowGroupRole,omitempty"\`
	// ConfirmDifferences names added roles whose attributes or memberships differ between the server groups; the administrator checked them and wants them bound.
	ConfirmDifferences []string \`json:"confirmDifferences,omitempty"\`
}`],
[`	MembersMore bool     \`json:"membersMore,omitempty"\`
}`,`	MembersMore bool     \`json:"membersMore,omitempty"\`
	// BoundGroups is the identity that is bound for each server group (group key to role OID).
	BoundGroups map[string]uint32 \`json:"boundGroups,omitempty"\`
}`],
[`	TrustedOwnersInfo []TrustedOwnerInfo \`json:"trustedOwnersInfo,omitempty"\``,`	TrustedOwnersInfo []TrustedOwnerInfo \`json:"trustedOwnersInfo,omitempty"\`
	// TrustedOwnersWarnings (the answer of a change only) lists the servers that could not be read or have no such role, where the added role is not bound.
	TrustedOwnersWarnings []string \`json:"trustedOwnersWarnings,omitempty"\``]])
ed('internal/httpapi/handlers_ops.go',[[`	s.showMaxAtomic(&out)
	s.showTrustedOwners(r.Context(), &out)
	s.writeJSON(w, r, http.StatusOK, out)`,`	s.showMaxAtomic(&out)
	s.showTrustedOwners(r.Context(), &out)
	if w, ok := notes.Details()["trustedOwnersWarnings"].([]string); ok && out.Analytics != nil {
		out.Analytics.TrustedOwnersWarnings = w
	}
	s.writeJSON(w, r, http.StatusOK, out)`]]);
ed('internal/ops/storage_task.go',[[`	c, err := o.trustedConn(ctx, p.Database)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var am string`,`	// The trust is read again before the DDL of the conversion: a removal from the list or an ALTER OWNER after the check is honoured.
	if bl, _, err := o.storageRefusals(ctx, p); err != nil {
		return storageTaskError(err)
	} else {
		for _, b := range bl {
			if b.Code == "owner_not_trusted" || b.Code == "trusted_owner_changed" {
				return storageTaskError(conversionRefused([]api.TableBlocker{b}))
			}
		}
	}
	c, err := o.trustedConn(ctx, p.Database)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var am string`]]);
