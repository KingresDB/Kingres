// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// sevAlerts is the alert table in memory with the severity of each alert.
type sevAlerts struct {
	open map[partsched.OpenAlert]string
	sev  map[partsched.OpenAlert]string
}

func newSevAlerts() *sevAlerts {
	return &sevAlerts{open: map[partsched.OpenAlert]string{}, sev: map[partsched.OpenAlert]string{}}
}

func (m *sevAlerts) Open(_ context.Context, kinds []string) ([]partsched.OpenAlert, error) {
	var out []partsched.OpenAlert
	for k := range m.open {
		for _, x := range kinds {
			if k.Kind == x {
				out = append(out, k)
			}
		}
	}
	return out, nil
}

func (m *sevAlerts) Raise(_ context.Context, kind, severity, subject, message string) error {
	k := partsched.OpenAlert{Kind: kind, Subject: subject}
	m.open[k], m.sev[k] = message, severity
	return nil
}

func (m *sevAlerts) Clear(_ context.Context, kind, subject string) error {
	k := partsched.OpenAlert{Kind: kind, Subject: subject}
	delete(m.open, k)
	delete(m.sev, k)
	return nil
}

func (m *sevAlerts) keys() string {
	var k []string
	for a, s := range m.sev {
		k = append(k, a.Kind+" "+a.Subject+" "+s)
	}
	sort.Strings(k)
	return strings.Join(k, "\n")
}

func goodState(id string, pkgs ...string) api.ServerPackageState {
	st := api.ServerPackageState{ServerID: id, Packages: []api.InstalledPackage{},
		BuildOptions: api.ServerBuildOptions{GSSAPI: true, LDAP: true, PAM: true, PLPython: true, PLPerl: true, JIT: true},
		Keytab:       api.ServerFileState{State: api.FileOK, Path: "/etc/kingres/krb5.keytab"}, PamService: api.ServerFileState{State: api.FileDefault},
		LdapTLS: api.LdapTLSState{Verified: true, Request: "demand", Source: "default"}}
	for _, p := range pkgs {
		st.Packages = append(st.Packages, api.InstalledPackage{Name: p, Version: "0.3.0+pg18-1"})
	}
	return st
}

func langRegistry(t *testing.T) *extregistry.Registry {
	t.Helper()
	r := fixtureRegistry(t)
	var err error
	for _, e := range []extregistry.Entry{
		{Name: "fx_lang_u", Summary: "an untrusted language", Status: extregistry.StatusSupported, Classes: []string{"pureTypes"}, Placement: extregistry.PlacementEverywhere,
			Versions: []extregistry.MajorVersions{{Major: 18, Versions: []string{"1.0"}, Default: "1.0"}}, Bundled: true, Contrib: true, TestedVersion: "1.0",
			Package: "plpython", UntrustedLanguage: true},
		{Name: "fx_lang_t", Summary: "a trusted language", Status: extregistry.StatusSupported, Classes: []string{"pureTypes"}, Placement: extregistry.PlacementEverywhere,
			Versions: []extregistry.MajorVersions{{Major: 18, Versions: []string{"1.0"}, Default: "1.0"}}, Bundled: true, Contrib: true, TestedVersion: "1.0",
			Package: "plperl", RevokePublicUsage: true},
	} {
		if r, err = r.With(e); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// packageRig is a cluster of the extension fakes whose servers report the given package states.
func packageRig(t *testing.T, states map[string]*api.ServerPackageState, ids ...string) *extCluster {
	t.Helper()
	c := newExtCluster(t, ids...)
	reg := langRegistry(t)
	for _, id := range ids {
		o := c.ops[id]
		o.ExtRegistry = reg
		o.hostFactsOverride = func(_ context.Context, server string) (api.ServerPackageState, error) {
			st, ok := states[server]
			if !ok {
				return api.ServerPackageState{}, peerclient.ErrUnreachable
			}
			return *st, nil
		}
		o.rulesOverride = func(context.Context) ([]api.NetworkAccessRule, error) { return nil, nil }
	}
	return c
}

func TestIdenticalPackageSetsRaiseNothing(t *testing.T) {
	a, b, cst := goodState("a", "plpython", "jit"), goodState("b", "plpython", "jit"), goodState("c", "plpython", "jit")
	c := packageRig(t, map[string]*api.ServerPackageState{"a": &a, "b": &b, "c": &cst}, "a", "b", "c")
	al := newSevAlerts()
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil || len(al.open) != 0 {
		t.Fatalf("%v %q", err, al.keys())
	}
	pk := c.leader().GetServerPackages(context.Background())
	if pk.Differs || len(pk.Items) != 3 || len(pk.RequiredPackages) != 0 || pk.Partial {
		t.Fatalf("%+v", pk)
	}
}

func TestPackageSetDiffersWarnsAndClears(t *testing.T) {
	a, b := goodState("a", "plpython"), goodState("b")
	c := packageRig(t, map[string]*api.ServerPackageState{"a": &a, "b": &b}, "a", "b")
	al := newSevAlerts()
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	if al.keys() != "packageSetDiffers server:b warning" {
		t.Fatalf("%q", al.keys())
	}
	if !c.leader().GetServerPackages(context.Background()).Differs {
		t.Fatal("differs must be true")
	}
	// a version that differs is a difference too
	b.Packages = []api.InstalledPackage{{Name: "plpython", Version: "0.3.1+pg18-1"}}
	_ = c.leader().CheckPackageAlerts(context.Background(), al)
	if al.keys() != "packageSetDiffers server:b warning" {
		t.Fatalf("%q", al.keys())
	}
	// the package is installed: the alert clears
	b.Packages = a.Packages
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil || len(al.open) != 0 {
		t.Fatalf("%v %q", err, al.keys())
	}
}

func TestAJitDifferenceIsInformation(t *testing.T) {
	a, b := goodState("a", "jit"), goodState("b")
	c := packageRig(t, map[string]*api.ServerPackageState{"a": &a, "b": &b}, "a", "b")
	al := newSevAlerts()
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	if al.keys() != "packageSetDiffers server:b info" {
		t.Fatalf("%q", al.keys())
	}
}

func TestAMissingPackageOfAnInstalledExtensionIsCritical(t *testing.T) {
	a, b := goodState("a", "plpython"), goodState("b")
	c := packageRig(t, map[string]*api.ServerPackageState{"a": &a, "b": &b}, "a", "b")
	c.install("fx_lang_u", "1.0") // a function language that needs plpython, installed in both databases on both servers
	al := newSevAlerts()
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	if al.keys() != "packageSetDiffers server:b critical" {
		t.Fatalf("%q", al.keys())
	}
	if m := al.open[partsched.OpenAlert{Kind: AlertPackageSetDiffers, Subject: "server:b"}]; !strings.Contains(m, "plpython") {
		t.Fatalf("the message must name the package: %s", m)
	}
	pk := c.leader().GetServerPackages(context.Background())
	if len(pk.RequiredPackages) != 1 || pk.RequiredPackages[0] != "plpython" {
		t.Fatalf("%v", pk.RequiredPackages)
	}
	// the extension that needs perl: the package that is missing everywhere is critical on every server
	c.install("fx_lang_t", "1.0")
	_ = c.leader().CheckPackageAlerts(context.Background(), al)
	if !strings.Contains(al.keys(), "packageSetDiffers server:a critical") {
		t.Fatalf("%q", al.keys())
	}
	// an extension of the main package needs no package: what is left is the plain difference of the sets
	for _, s := range c.cp.states {
		delete(s.Installed, "fx_lang_u")
		delete(s.Installed, "fx_lang_t")
	}
	c.install("fx_pure", "1.0")
	_ = c.leader().CheckPackageAlerts(context.Background(), al)
	if al.keys() != "packageSetDiffers server:b warning" {
		t.Fatalf("%q", al.keys())
	}
}

func TestAServerThatCannotBeReadKeepsItsAlerts(t *testing.T) {
	a, b := goodState("a", "plpython"), goodState("b")
	states := map[string]*api.ServerPackageState{"a": &a, "b": &b}
	c := packageRig(t, states, "a", "b")
	al := newSevAlerts()
	_ = c.leader().CheckPackageAlerts(context.Background(), al)
	if al.keys() != "packageSetDiffers server:b warning" {
		t.Fatalf("%q", al.keys())
	}
	delete(states, "b") // b does not answer: its alert is neither raised again nor cleared on that evidence
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil || al.keys() != "packageSetDiffers server:b warning" {
		t.Fatalf("%v %q", err, al.keys())
	}
	pk := c.leader().GetServerPackages(context.Background())
	if !pk.Partial || len(pk.MissingServers) != 1 || pk.MissingServers[0].ServerID != "b" || len(pk.Items) != 1 {
		t.Fatalf("%+v", pk)
	}
}

func TestAuthenticationAlerts(t *testing.T) {
	a, b := goodState("a"), goodState("b")
	b.BuildOptions = api.ServerBuildOptions{} // an old build
	b.Keytab = api.ServerFileState{State: api.FileMissing, Path: "/etc/kingres/krb5.keytab"}
	a.LdapTLS = api.LdapTLSState{Verified: false, Request: "never", Source: "ldap.conf"}
	c := packageRig(t, map[string]*api.ServerPackageState{"a": &a, "b": &b}, "a", "b")
	rules := []api.NetworkAccessRule{{Type: "hostssl", Method: "scram-sha-256"}}
	for _, o := range c.ops {
		o.rulesOverride = func(context.Context) ([]api.NetworkAccessRule, error) { return rules, nil }
	}
	al := newSevAlerts()
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil || len(al.open) != 0 {
		t.Fatalf("no rule of the new methods, no alert: %v %q", err, al.keys())
	}
	rules = []api.NetworkAccessRule{
		{Type: "hostssl", Method: "ldap", Options: &api.NetworkRuleOptions{Servers: []string{"h"}, Prefix: "uid="}},
		{Type: "hostgssenc", Method: "gss"},
		{Type: "hostssl", Method: "pam"},
	}
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	want := "authMethodUnavailable server:b critical\nldapTlsUnverified server:a critical"
	if al.keys() != want {
		t.Fatalf("got\n%s\nwant\n%s", al.keys(), want)
	}
	// b has no GSSAPI, so its missing keytab is not what is wrong there; give it the build and the alert changes
	b.BuildOptions = api.ServerBuildOptions{GSSAPI: true, LDAP: true, PAM: true}
	a.LdapTLS = api.LdapTLSState{Verified: true, Request: "demand", Source: "default"}
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	if al.keys() != "kerberosKeytabMissing server:b critical" {
		t.Fatalf("%q", al.keys())
	}
	b.Keytab.State = api.FileOK
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil || len(al.open) != 0 {
		t.Fatalf("%v %q", err, al.keys())
	}
}

func TestPackageChangesAreAudited(t *testing.T) {
	a, b := goodState("a", "plpython"), goodState("b", "plpython")
	c := packageRig(t, map[string]*api.ServerPackageState{"a": &a, "b": &b}, "a", "b")
	type ev struct {
		action string
		d      map[string]any
	}
	var got []ev
	c.leader().SystemAudit = func(_ context.Context, action string, d map[string]any) { got = append(got, ev{action, d}) }
	al := newSevAlerts()
	_ = c.leader().CheckPackageAlerts(context.Background(), al)
	if len(got) != 0 {
		t.Fatalf("the first check only remembers: %v", got)
	}
	b.Packages = nil
	_ = c.leader().CheckPackageAlerts(context.Background(), al)
	if len(got) != 1 || got[0].action != "package.set.changed" || got[0].d["server"] != "b" {
		t.Fatalf("%v", got)
	}
	_ = c.leader().CheckPackageAlerts(context.Background(), al) // no change, no event
	if len(got) != 1 {
		t.Fatalf("%v", got)
	}
}

func TestHostFactsOfAServerThatCannotAskIsUnreachable(t *testing.T) {
	o := &Ops{ServerHost: "a"}
	if _, err := o.serverHostFacts(context.Background(), "b"); !errors.Is(err, errUnreachableHost) {
		t.Fatalf("%v", err)
	}
	st := o.HostFactsLocal(context.Background())
	if st.ServerID != "a" || st.Packages == nil || st.BuildOptions != (api.ServerBuildOptions{}) {
		t.Fatalf("%+v", st)
	}
}

func TestPackageFindingsForNoServers(t *testing.T) {
	if got := packageFindings(nil, nil, nil); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if packagesDiffer(nil) || packagesDiffer([]api.ServerPackageState{goodState("a")}) {
		t.Fatal("one server cannot differ")
	}
}

func TestPreflightOfAServerThatIsToJoin(t *testing.T) {
	a, b, n := goodState("a", "plpython"), goodState("b", "plpython"), goodState("n")
	states := map[string]*api.ServerPackageState{"a": &a, "b": &b, "n": &n}
	c := packageRig(t, states, "a", "b")
	c.install("fx_lang_u", "1.0")
	o := c.leader()
	err := o.PreflightServer(context.Background(), "n")
	wantCode(t, err, problem.ServerRequirementMissing)
	if !strings.Contains(err.Error(), "plpython") || !strings.Contains(err.Error(), "(SQLSTATE KE004)") {
		t.Fatalf("%v", err)
	}
	n.Packages = a.Packages
	if err := o.PreflightServer(context.Background(), "n"); err != nil {
		t.Fatal(err)
	}
	// a rule that uses ldap: a server built without it is refused by name
	rules := []api.NetworkAccessRule{netRule("ldap", "10.0.0.0/8", "all")}
	o.rulesOverride = func(context.Context) ([]api.NetworkAccessRule, error) { return rules, nil }
	n.BuildOptions.LDAP = false
	err = o.PreflightServer(context.Background(), "n")
	if err == nil || !strings.Contains(err.Error(), "ldap") || !strings.Contains(err.Error(), "n ") {
		t.Fatalf("%v", err)
	}
	n.BuildOptions.LDAP = true
	if err := o.PreflightServer(context.Background(), "n"); err != nil {
		t.Fatal(err)
	}
	// a server that cannot be read is not refused
	delete(states, "n")
	if err := o.PreflightServer(context.Background(), "n"); err != nil {
		t.Fatal(err)
	}
}

func TestAServerWhoseFactsStayUnreadableRaisesAnAlertAndClearsItWhenRead(t *testing.T) {
	a, b := goodState("a"), goodState("b")
	states := map[string]*api.ServerPackageState{"a": &a, "b": &b}
	c := packageRig(t, states, "a", "b")
	clock := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for _, o := range c.ops {
		o.pkgNow = func() time.Time { return clock }
	}
	al := newSevAlerts()
	check := func() {
		t.Helper()
		if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil {
			t.Fatal(err)
		}
	}
	check()
	delete(states, "b") // b cannot be read
	check()
	if al.keys() != "" {
		t.Fatalf("raised at once: %q", al.keys())
	}
	clock = clock.Add(FactsUnreadableAfter - time.Minute)
	check()
	if al.keys() != "" {
		t.Fatalf("raised before the bound: %q", al.keys())
	}
	clock = clock.Add(2 * time.Minute)
	check()
	if al.keys() != "serverFactsUnreadable server:b warning" {
		t.Fatalf("%q", al.keys())
	}
	for k, m := range al.open {
		if k.Kind == AlertServerFactsUnreadable && !strings.Contains(m, "server b") {
			t.Fatalf("the text does not name the server: %q", m)
		}
	}
	clock = clock.Add(time.Minute)
	check() // still unreadable: stays, not duplicated
	if al.keys() != "serverFactsUnreadable server:b warning" {
		t.Fatalf("%q", al.keys())
	}
	states["b"] = &b // readable again: cleared
	check()
	if al.keys() != "" {
		t.Fatalf("not cleared: %q", al.keys())
	}
	// a short failure after that starts a new count
	delete(states, "b")
	clock = clock.Add(time.Minute)
	check()
	clock = clock.Add(5 * time.Minute)
	check()
	if al.keys() != "" {
		t.Fatalf("the count was not restarted: %q", al.keys())
	}
}

func TestAStaleFirstSightingOfAnUnreadableServerDoesNotRaise(t *testing.T) {
	a := goodState("a")
	states := map[string]*api.ServerPackageState{"a": &a}
	c := packageRig(t, states, "a", "b")
	clock := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	o := c.leader()
	o.pkgNow = func() time.Time { return clock }
	al := newSevAlerts()
	_ = o.CheckPackageAlerts(context.Background(), al)
	clock = clock.Add(FactsUnreadableGap + time.Minute) // the job did not run for a long time (another leader)
	_ = o.CheckPackageAlerts(context.Background(), al)
	if al.keys() != "" {
		t.Fatalf("%q", al.keys())
	}
}

// The change data capture package is installed on some servers only (and, in a rolling upgrade from a release that does not report it, on the upgraded ones first): that is
// information, like the JIT package, not a warning that the set differs; a version difference of it too.
func TestACdcPackageDifferenceIsInformation(t *testing.T) {
	a, b := goodState("a", "kingres-cdc"), goodState("b")
	c := packageRig(t, map[string]*api.ServerPackageState{"a": &a, "b": &b}, "a", "b")
	al := newSevAlerts()
	if err := c.leader().CheckPackageAlerts(context.Background(), al); err != nil {
		t.Fatal(err)
	}
	if al.keys() != "packageSetDiffers server:b info" {
		t.Fatalf("%q", al.keys())
	}
	if !strings.Contains(packageSig(a, true), "kingres-cdc") || strings.Contains(packageSig(a, false), "kingres-cdc") {
		t.Fatalf("%q %q", packageSig(a, true), packageSig(a, false))
	}
}
