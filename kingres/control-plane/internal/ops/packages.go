// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// Phase 16, section 4.5: the package state of every server, the alert packageSetDiffers, and the alerts of the authentication methods (authMethodUnavailable,
// kerberosKeytabMissing, ldapTlsUnverified). Nothing here is stored: the state is read from the servers (the internal call POST /host/facts) when it is
// asked for and by the job of the manager leader, which raises and clears the alerts.

// The alert kinds of phase 16 (contract 0.40.0).
const (
	AlertPackageSetDiffers     = "packageSetDiffers"
	AlertAuthMethodUnavailable = "authMethodUnavailable"
	AlertKerberosKeytabMissing = "kerberosKeytabMissing"
	AlertLdapTLSUnverified     = "ldapTlsUnverified"
	AlertServerFactsUnreadable = "serverFactsUnreadable"
)

// PackageAlertKinds are the kinds the check of the packages owns (ldapBindSecretStale is raised by the credential store, which is not part of this revision).
var PackageAlertKinds = []string{AlertPackageSetDiffers, AlertAuthMethodUnavailable, AlertKerberosKeytabMissing, AlertLdapTLSUnverified, AlertServerFactsUnreadable}

// FactsUnreadableAfter is how long the facts of a server may stay unreadable before the alert serverFactsUnreadable is raised. A gap between two checks that is
// longer than FactsUnreadableGap (the job did not run: another leader, a pause) starts the count again, so that a stale first sighting never raises the alert.
const (
	FactsUnreadableAfter = 10 * time.Minute
	FactsUnreadableGap   = 30 * time.Minute
)

// HostFactsReader reads the package state of another server (membership.Manager implements it with the internal call POST /host/facts).
type HostFactsReader interface {
	HostFacts(ctx context.Context, server string) (api.ServerPackageState, error)
}

// HostFactsLocal is the answer of the internal call POST /host/facts: the state of this server.
func (o *Ops) HostFactsLocal(_ context.Context) api.ServerPackageState {
	var st api.ServerPackageState
	if o.HostFacts != nil {
		st = o.HostFacts()
	}
	if st.Packages == nil {
		st.Packages = []api.InstalledPackage{}
	}
	st.ServerID = o.ServerHost
	return st
}

// serverHostFacts reads one server: this one directly, the others through the internal call.
func (o *Ops) serverHostFacts(ctx context.Context, server string) (api.ServerPackageState, error) {
	if o.hostFactsOverride != nil {
		return o.hostFactsOverride(ctx, server)
	}
	if server == o.ServerHost || server == "" {
		return o.HostFactsLocal(ctx), nil
	}
	if r, ok := o.Fanout.(HostFactsReader); ok && r != nil {
		st, err := r.HostFacts(ctx, server)
		st.ServerID = server
		return st, err
	}
	return api.ServerPackageState{}, errUnreachableHost
}

var errUnreachableHost = fmt.Errorf("this server cannot ask the other servers for their package state")

// packageStates reads every server (this one first, the others in order of their ids); the servers that could not be read are listed as missing.
func (o *Ops) packageStates(ctx context.Context) ([]api.ServerPackageState, []api.MissingServer) {
	servers := []string{o.ServerHost}
	var rest []string
	for _, s := range o.others(ctx) {
		rest = append(rest, s.ID)
	}
	sort.Strings(rest)
	servers = append(servers, rest...)
	out := make([]api.ServerPackageState, len(servers))
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i], errs[i] = o.serverHostFacts(ctx, s)
		}()
	}
	wg.Wait()
	var states []api.ServerPackageState
	var missing []api.MissingServer
	for i, s := range servers {
		if errs[i] != nil {
			missing = append(missing, api.MissingServer{ServerID: s, Reason: missingReason(errs[i])})
			continue
		}
		out[i].ServerID = s
		states = append(states, out[i])
	}
	return states, missing
}

// requiredPackages are the optional packages that an installed extension of a database of any reachable server needs; unread is true when a database could
// not be read on every server (the result may then be short).
func (o *Ops) requiredPackages(ctx context.Context) (pkgs []string, unread bool) {
	dbs, err := o.databaseNames(ctx)
	if err != nil {
		return nil, true
	}
	reg := o.registry()
	need := map[string]bool{}
	for _, db := range dbs {
		g := o.gather(ctx, db, nil)
		if len(g.reachable()) == 0 || len(g.missing) > 0 {
			unread = true
		}
		for _, s := range g.reachable() {
			for name := range s.Installed {
				if e, ok := reg.Lookup(name); ok && e.Package != "" {
					need[e.Package] = true
				}
			}
		}
	}
	for p := range need {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	return pkgs, unread
}

// packageSig is the optional packages of a server as one text, for the comparison; withJIT says whether the JIT package and the change data capture package, which change no result of a query, are part of it.
func packageSig(st api.ServerPackageState, withJIT bool) string {
	var parts []string
	for _, p := range st.Packages {
		if (p.Name == api.PackageJIT || p.Name == api.PackageCDC) && !withJIT {
			continue
		}
		parts = append(parts, p.Name+"="+p.Version)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// packagesDiffer says whether two servers of the list do not have the same optional packages or versions.
func packagesDiffer(states []api.ServerPackageState) bool {
	for _, s := range states[min(1, len(states)):] {
		if packageSig(s, true) != packageSig(states[0], true) {
			return true
		}
	}
	return false
}

func hasPackage(st api.ServerPackageState, name string) bool {
	for _, p := range st.Packages {
		if p.Name == name {
			return true
		}
	}
	return false
}

// GetServerPackages is getServerPackages.
func (o *Ops) GetServerPackages(ctx context.Context) api.ServerPackages {
	states, missing := o.packageStates(ctx)
	req, _ := o.requiredPackages(ctx)
	out := api.ServerPackages{Items: states, RequiredPackages: req, Differs: packagesDiffer(states)}
	if out.Items == nil {
		out.Items = []api.ServerPackageState{}
	}
	if out.RequiredPackages == nil {
		out.RequiredPackages = []string{}
	}
	if len(missing) > 0 {
		out.Partial, out.MissingServers = true, missing
	}
	return out
}

// packageFinding is one alert that the servers justify.
type packageFinding struct{ kind, severity, subject, message string }

func serverSubject(id string) string { return "server:" + api.SubjectEscape(id) }

// ruleMethods are the methods that the stored rules use.
func ruleMethods(rules []api.NetworkAccessRule) map[string]bool {
	m := map[string]bool{}
	for _, r := range rules {
		m[r.Method] = true
	}
	return m
}

// packageFindings compares the servers with each other, with the extensions that need a package and with the stored rules. The servers that could not be read
// are in unread: what is open for them stays as it is.
func packageFindings(states []api.ServerPackageState, required []string, rules []api.NetworkAccessRule) []packageFinding {
	var out []packageFinding
	methods := ruleMethods(rules)
	for i, s := range states {
		sub := serverSubject(s.ServerID)
		// the same optional packages on every server (JIT alone is only information)
		var lacks []string
		for _, p := range required {
			if !hasPackage(s, p) {
				lacks = append(lacks, p)
			}
		}
		switch {
		case len(lacks) > 0:
			out = append(out, packageFinding{AlertPackageSetDiffers, "critical", sub, fmt.Sprintf("Server %s does not have the package %s that an installed extension needs: a function in that language cannot be called there, and a promoted standby or a rebalance onto this server would break it.", s.ServerID, strings.Join(lacks, ", "))})
		case i > 0 && packageSig(s, false) != packageSig(states[0], false):
			out = append(out, packageFinding{AlertPackageSetDiffers, "warning", sub, fmt.Sprintf("Server %s has other optional packages or versions than server %s (%s against %s). Every server of a cluster must have the same set.", s.ServerID, states[0].ServerID, orNone(packageSig(s, false)), orNone(packageSig(states[0], false)))})
		case i > 0 && packageSig(s, true) != packageSig(states[0], true):
			out = append(out, packageFinding{AlertPackageSetDiffers, "info", sub, fmt.Sprintf("Server %s differs from server %s in the JIT package or the change data capture package only; the results of queries do not depend on them, and a server without the change data capture package only keeps a Debezium mirror from running there.", s.ServerID, states[0].ServerID)})
		}
		if lost := lostMethods(s, methods); len(lost) > 0 {
			out = append(out, packageFinding{AlertAuthMethodUnavailable, "critical", sub, fmt.Sprintf("Server %s was built without the authentication method %s that a rule of the network access uses: those rules are written there as reject, so the users of the rules are refused on this server. Install a package that has the method, or change the rules.", s.ServerID, strings.Join(lost, ", "))})
		}
		if methods["gss"] && s.BuildOptions.GSSAPI && s.Keytab.State != api.FileOK {
			out = append(out, packageFinding{AlertKerberosKeytabMissing, "critical", sub, fmt.Sprintf("A rule of the network access uses gss and server %s has no usable keytab (%s): place the keytab of the service principal in %s as root (owner root, mode 0640, readable by the service user).", s.ServerID, s.Keytab.State, s.Keytab.Path)})
		}
		if methods["ldap"] && s.BuildOptions.LDAP && !s.LdapTLS.Verified {
			out = append(out, packageFinding{AlertLdapTLSUnverified, "critical", sub, fmt.Sprintf("A rule of the network access uses ldap over TLS and the LDAP client library of server %s does not verify the certificate of the directory (TLS_REQCERT %s, from %s). The connection is not authenticated.", s.ServerID, s.LdapTLS.Request, s.LdapTLS.Source)})
		}
	}
	return out
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// lostMethods are the methods that rules use and the build of the server lacks.
func lostMethods(s api.ServerPackageState, used map[string]bool) []string {
	var out []string
	if used["gss"] && !s.BuildOptions.GSSAPI {
		out = append(out, "gss")
	}
	if used["ldap"] && !s.BuildOptions.LDAP {
		out = append(out, "ldap")
	}
	if used["pam"] && !s.BuildOptions.PAM {
		out = append(out, "pam")
	}
	return out
}

// PreflightServer compares a server that is about to join the cluster (a new member, or the host of a new standby) with what the cluster needs (phase 16,
// design 3.6 item 2): the optional packages that installed extensions need, and the authentication methods that the stored rules use. A server that lacks one
// is refused by name, with the same KE004 text as the extension path. A server that cannot be read is not refused (nothing is known about it; the alerts of the
// package check cover it once it is a member). A server that is already a member is refused only for a package or method it lacks, never for a difference that
// the cluster has already.
func (o *Ops) PreflightServer(ctx context.Context, server string) error {
	return o.preflight(ctx, ctx, server)
}

// preflight is PreflightServer; the servers are read under reads, what this server itself holds under ctx.
func (o *Ops) preflight(ctx, reads context.Context, server string) error {
	call, cancel := callContext(reads)
	st, err := o.serverHostFacts(call, server)
	cancel()
	if err != nil {
		unreadOf(reads).note(server, err)
		o.Log.Warn("the package state of a server that is to join could not be read; it is not refused", "server", server, "error", err)
		return nil
	}
	st.ServerID = server
	required, unread := o.requiredPackages(reads)
	if unread {
		o.Log.Warn("the extensions of some database could not be read; the package preflight uses what was read", "server", server,
			"servers_not_read", unreadOf(reads).names())
	}
	var lacks []string
	for _, p := range required {
		if !hasPackage(st, p) {
			lacks = append(lacks, p)
		}
	}
	if len(lacks) > 0 {
		return problem.New(problem.ServerRequirementMissing, fmt.Sprintf("the package of server %s does not contain %s, which an installed extension needs (SQLSTATE KE004)", server, strings.Join(lacks, ", ")))
	}
	rules, err := o.storedRules(ctx)
	if err != nil {
		return nil
	}
	if lost := lostMethods(st, ruleMethods(rules)); len(lost) > 0 {
		return problem.New(problem.Unprocessable, fmt.Sprintf("Server %s was built without the authentication method %s that a rule of the network access uses: the users of the rule would be refused on it. Install a package that has the method on that server first.", server, strings.Join(lost, ", ")))
	}
	return nil
}

// CheckPackageAlerts raises the alerts that the servers justify and clears the open ones that they no longer justify, except for a server that could not be
// read (what is open for it stays as it is). It also writes the audit event package.set.changed when the optional packages of a server changed since the
// last check.
func (o *Ops) CheckPackageAlerts(ctx context.Context, sink partsched.Alerts) error {
	states, missing := o.packageStates(ctx)
	required, requiredUnread := o.requiredPackages(ctx)
	rules, err := o.storedRules(ctx)
	if err != nil {
		return fmt.Errorf("reading the network rules: %w", err)
	}
	o.auditPackageChanges(ctx, states)
	unread := map[string]bool{}
	for _, m := range missing {
		unread[serverSubject(m.ServerID)] = true
	}
	want := map[partsched.OpenAlert]packageFinding{}
	for _, f := range packageFindings(states, required, rules) {
		want[partsched.OpenAlert{Kind: f.kind, Subject: f.subject}] = f
	}
	for _, f := range o.unreadableFacts(missing) {
		want[partsched.OpenAlert{Kind: f.kind, Subject: f.subject}] = f
	}
	open, err := sink.Open(ctx, PackageAlertKinds)
	if err != nil {
		return fmt.Errorf("reading the open alerts: %w", err)
	}
	keys := make([]partsched.OpenAlert, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Kind+keys[i].Subject < keys[j].Kind+keys[j].Subject })
	var first error
	for _, k := range keys {
		f := want[k]
		if err := sink.Raise(ctx, f.kind, f.severity, f.subject, f.message); err != nil && first == nil {
			first = err
		}
	}
	for _, a := range open {
		if _, ok := want[a]; ok || unread[a.Subject] {
			continue
		}
		// The extension that needs a package may be in a database that could not be read: the critical alert stays until it can be.
		if a.Kind == AlertPackageSetDiffers && requiredUnread {
			continue
		}
		if err := sink.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// unreadableFacts keeps the time since when the facts of each server could not be read (the servers in missing) and returns the alert for each server whose facts
// have been unreadable for longer than FactsUnreadableAfter. A server that was read, or that is no longer a member, loses its count. The alert is cleared by the
// loop of CheckPackageAlerts as soon as the server is not in missing: it is then in neither want nor unread.
func (o *Ops) unreadableFacts(missing []api.MissingServer) []packageFinding {
	now := time.Now()
	if o.pkgNow != nil {
		now = o.pkgNow()
	}
	o.pkgMu.Lock()
	defer o.pkgMu.Unlock()
	next := map[string]factsUnread{}
	var out []packageFinding
	for _, m := range missing {
		u, had := o.factsUnread[m.ServerID]
		if !had || now.Sub(u.last) > FactsUnreadableGap {
			u.first = now
		}
		u.last = now
		next[m.ServerID] = u
		if now.Sub(u.first) >= FactsUnreadableAfter {
			out = append(out, packageFinding{AlertServerFactsUnreadable, "warning", serverSubject(m.ServerID), fmt.Sprintf("The facts of server %s (its build options, packages, keytab file and LDAP TLS state) could not be read for %s (%s). The alerts that depend on them are neither raised nor cleared for this server, and a rule set with an ldap rule is refused while its TLS state is unknown. Check that the server is running and reachable from the manager leader, and that it runs a release that answers POST /host/facts (0.3.0 or later).", m.ServerID, now.Sub(u.first).Round(time.Minute), m.Reason)})
		}
	}
	o.factsUnread = next
	return out
}

// storedRules are the stored rules of the network access.
func (o *Ops) storedRules(ctx context.Context) ([]api.NetworkAccessRule, error) {
	if o.rulesOverride != nil {
		return o.rulesOverride(ctx)
	}
	cur, err := o.GetNetworkAccess(ctx)
	return cur.Rules, err
}

// auditPackageChanges writes package.set.changed for each server whose optional packages differ from what the previous check saw. The first check after a
// start only remembers.
func (o *Ops) auditPackageChanges(ctx context.Context, states []api.ServerPackageState) {
	o.pkgMu.Lock()
	defer o.pkgMu.Unlock()
	if o.pkgSeen == nil {
		o.pkgSeen = map[string]string{}
	}
	for _, s := range states {
		sig := packageSig(s, true)
		prev, had := o.pkgSeen[s.ServerID]
		o.pkgSeen[s.ServerID] = sig
		if had && prev != sig && o.SystemAudit != nil {
			o.SystemAudit(ctx, "package.set.changed", map[string]any{"server": s.ServerID, "before": prev, "after": sig})
		}
	}
}
