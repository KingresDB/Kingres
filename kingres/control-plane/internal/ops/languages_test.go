// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

type auditEv struct {
	actor, action string
	d             map[string]any
}

// languageRig is a cluster whose registry has an untrusted and a trusted language (the shipped registry has none: the owner approves that list).
func languageRig(t *testing.T, ids ...string) (*extCluster, *[]auditEv) {
	t.Helper()
	c := newExtCluster(t, ids...)
	reg := langRegistry(t)
	var events []auditEv
	for _, o := range c.ops {
		o.ExtRegistry = reg
		o.ActorAudit = func(_ context.Context, actor, action string, d map[string]any) {
			events = append(events, auditEv{actor, action, d})
		}
	}
	for _, s := range c.cp.states {
		s.Available["fx_lang_u"], s.Available["fx_lang_t"] = "1.0", "1.0"
	}
	return c, &events
}

func fieldsOf(t *testing.T, err error) string {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.ValidationFailed {
		t.Fatalf("not a validation problem: %v", err)
	}
	var out []string
	for _, f := range p.Errors {
		out = append(out, f.Field)
	}
	return strings.Join(out, ",")
}

func TestAnUntrustedLanguageNeedsItsConfirmationAndReason(t *testing.T) {
	c, events := languageRig(t, "a", "b")
	prep := func(ack, reason string) (any, error) {
		return c.leader().PrepareInstallExtension(context.Background(), "admin", "shop", api.InstallExtensionRequest{Name: "fx_lang_u", AcknowledgeUntrustedLanguage: ack, Reason: reason})
	}
	_, err := prep("", "")
	if got := fieldsOf(t, err); got != "/acknowledgeUntrustedLanguage,/reason" {
		t.Fatalf("fields %s", got)
	}
	_, err = prep(extregistry.PublicUsageText, "needed") // the text of another kind of language is not the confirmation
	if got := fieldsOf(t, err); got != "/acknowledgeUntrustedLanguage" {
		t.Fatalf("fields %s", got)
	}
	_, err = prep(extregistry.UntrustedLanguageText, "   ")
	if got := fieldsOf(t, err); got != "/reason" {
		t.Fatalf("a blank reason: %s", got)
	}
	_, err = prep(extregistry.UntrustedLanguageText, strings.Repeat("x", 501))
	if got := fieldsOf(t, err); got != "/reason" {
		t.Fatalf("a long reason: %s", got)
	}
	if len(*events) != 0 {
		t.Fatalf("a refused request is not audited as an enable: %v", *events)
	}
	in, err := prep(extregistry.UntrustedLanguageText, "  migration of the reports  ")
	if err != nil {
		t.Fatal(err)
	}
	if p := in.(extTaskParams); p.Reason != "migration of the reports" || p.RevokePublic {
		t.Fatalf("%+v", p)
	}
	if len(*events) != 1 || (*events)[0].action != "language.untrusted.enable" || (*events)[0].actor != "admin" || (*events)[0].d["reason"] != "migration of the reports" || (*events)[0].d["language"] != "fx_lang_u" || (*events)[0].d["database"] != "shop" {
		t.Fatalf("%+v", *events)
	}
	// an ordinary entry needs neither, and writes no such event
	if _, err := c.install1(t, "fx_pure", ""); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 1 {
		t.Fatalf("%+v", *events)
	}
}

func TestAnUntrustedLanguageNeedsItsPackageOnEveryServer(t *testing.T) {
	c, _ := languageRig(t, "a", "b")
	delete(c.cp.states["b"].Available, "fx_lang_u") // the server has no plpython package
	_, err := c.leader().PrepareInstallExtension(context.Background(), "admin", "shop", api.InstallExtensionRequest{Name: "fx_lang_u", AcknowledgeUntrustedLanguage: extregistry.UntrustedLanguageText, Reason: "x"})
	wantCode(t, err, problem.ServerRequirementMissing)
	// the plan says the same, and the switch stays off: no setting makes the language appear without its files
	p := plan(t, c, "fx_lang_u", "on")
	if p.Allowed || !strings.Contains(blockerCodes(p.Blockers), blkPackage) {
		t.Fatalf("allowed %v, blockers %s", p.Allowed, blockerCodes(p.Blockers))
	}
	found := false
	for _, b := range p.Blockers {
		found = found || strings.Contains(b.Reason, "optional package plpython")
	}
	if !found {
		t.Fatalf("the blocker must name the package: %+v", p.Blockers)
	}
}

func TestTheTrustedLanguageHasItsPublicUsageRevokedOnEveryServer(t *testing.T) {
	c, events := languageRig(t, "a", "b", "c")
	type rev struct{ server, db, lang string }
	var revoked []rev
	for id, o := range c.ops {
		o.revokeOverride = func(_ context.Context, db, lang string) error {
			revoked = append(revoked, rev{id, db, lang})
			return nil
		}
	}
	in, err := c.leader().PrepareInstallExtension(context.Background(), "admin", "shop", api.InstallExtensionRequest{Name: "fx_lang_t", AcknowledgeUntrustedLanguage: extregistry.PublicUsageText, Reason: "reports"})
	if err != nil {
		t.Fatal(err)
	}
	if !in.(extTaskParams).RevokePublic {
		t.Fatal("the task must revoke")
	}
	got := c.run(t, KindExtensionInstall, "extension", "shop/fx_lang_t", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if len(revoked) != 3 {
		t.Fatalf("the revoke must run on every server: %v", revoked)
	}
	for _, r := range revoked {
		if r.db != "shop" || r.lang != "fx_lang_t" {
			t.Fatalf("%+v", r)
		}
	}
	// a trusted language is not an untrusted one: no enable event
	if len(*events) != 0 {
		t.Fatalf("%+v", *events)
	}
	// a failed revoke fails the step: the language must not be left open to PUBLIC
	for _, o := range c.ops {
		o.revokeOverride = func(context.Context, string, string) error { return errors.New("no connection") }
	}
	for _, s := range c.cp.states {
		delete(s.Installed, "fx_lang_t")
	}
	in, _ = c.leader().PrepareInstallExtension(context.Background(), "admin", "shop", api.InstallExtensionRequest{Name: "fx_lang_t", AcknowledgeUntrustedLanguage: extregistry.PublicUsageText, Reason: "reports"})
	if got := c.run(t, KindExtensionInstall, "extension", "shop/fx_lang_t", in); got.State == task.Done {
		t.Fatal("the task ended done with the revoke failing")
	}
}

func TestRemovingAnUntrustedLanguageIsAudited(t *testing.T) {
	c, events := languageRig(t, "a", "b")
	c.install("fx_lang_u", "1.0")
	if _, err := c.leader().PrepareRemoveExtensionWithReason(context.Background(), "admin", "shop", "fx_lang_u", "  not needed any more "); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 1 || (*events)[0].action != "language.untrusted.disable" || (*events)[0].d["reason"] != "not needed any more" {
		t.Fatalf("%+v", *events)
	}
	if _, err := c.leader().PrepareRemoveExtensionWithReason(context.Background(), "admin", "shop", "fx_lang_u", strings.Repeat("y", 501)); err == nil {
		t.Fatal("a long reason was accepted")
	}
	// the removal of another entry writes nothing
	c.install("fx_pure", "1.0")
	if _, err := c.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_pure"); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 1 {
		t.Fatalf("%+v", *events)
	}
}

func TestRegistryRefusesAnInconsistentLanguage(t *testing.T) {
	base := extregistry.Entry{Name: "fx_bad", Summary: "x", Status: extregistry.StatusSupported, Classes: []string{"pureTypes"}, Placement: extregistry.PlacementEverywhere,
		Versions: []extregistry.MajorVersions{{Major: 18, Versions: []string{"1.0"}, Default: "1.0"}}, Bundled: true, Contrib: true, TestedVersion: "1.0"}
	for name, mod := range map[string]func(*extregistry.Entry){
		"untrusted without a package": func(e *extregistry.Entry) { e.UntrustedLanguage = true },
		"untrusted and trustedOk":     func(e *extregistry.Entry) { e.UntrustedLanguage, e.Package, e.TrustedOK = true, "plpython", true },
		"an unknown package":          func(e *extregistry.Entry) { e.Package = "plruby" },
		"jit is not an entry":         func(e *extregistry.Entry) { e.Package = "jit" },
		"revoke without a package":    func(e *extregistry.Entry) { e.RevokePublicUsage = true },
	} {
		e := base
		mod(&e)
		if _, err := fixtureRegistry(t).With(e); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := base
	ok.Package, ok.UntrustedLanguage = "plpython", true
	if _, err := fixtureRegistry(t).With(ok); err != nil {
		t.Fatal(err)
	}
}

func TestTheCatalogueTellsAboutALanguage(t *testing.T) {
	c, _ := languageRig(t, "a")
	cat := c.leader().ExtensionCatalog()
	byName := map[string]api.ExtensionCatalogEntry{}
	for _, e := range cat.Items {
		byName[e.Name] = e
	}
	u, tr, pure := byName["fx_lang_u"], byName["fx_lang_t"], byName["fx_pure"]
	if u.Package == nil || *u.Package != "plpython" || !u.UntrustedLanguage || u.UntrustedLanguageText == nil || *u.UntrustedLanguageText != extregistry.UntrustedLanguageText {
		t.Fatalf("%+v", u)
	}
	if tr.Package == nil || *tr.Package != "plperl" || tr.UntrustedLanguage || tr.UntrustedLanguageText == nil || *tr.UntrustedLanguageText != extregistry.PublicUsageText {
		t.Fatalf("%+v", tr)
	}
	if pure.Package != nil || pure.UntrustedLanguage || pure.UntrustedLanguageText != nil {
		t.Fatalf("%+v", pure)
	}
}

// Security review of increment 11, L2: the setting that lets unlisted extensions be installed does not reach the untrusted languages, which go through
// languageGate as entries of the registry only.
func TestTheEscapeHatchRefusesKnownUntrustedLanguages(t *testing.T) {
	c, events := languageRig(t, "a", "b")
	c.leader().ExtAllowUnlisted = true
	for _, name := range []string{"plpython3u", "plpythonu", "plpython2u", "plperlu", "pltclu", "PLPERLU"} {
		_, err := c.leader().PrepareInstallExtension(context.Background(), "admin", "shop", api.InstallExtensionRequest{Name: name, AcknowledgeUntrustedLanguage: extregistry.UntrustedLanguageText, Reason: "x"})
		if got := fieldsOf(t, err); got != "/name" {
			t.Errorf("%s: fields %q (err %v)", name, got, err)
		}
	}
	if len(*events) != 0 {
		t.Fatalf("%+v", *events)
	}
	// the switch of the hatch does not change what it did before for other names
	if err := refuseUnlistedUntrustedLanguage("somethingelse", false); err != nil {
		t.Fatal(err)
	}
	// a listed entry of that kind is not touched here: it goes through languageGate
	if err := refuseUnlistedUntrustedLanguage("plpython3u", true); err != nil {
		t.Fatal(err)
	}
}
