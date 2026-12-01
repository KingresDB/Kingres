// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/upgrade"
)

func newRunner(t *testing.T, manager string, installed ...Installed) (*Runner, string) {
	t.Helper()
	dir := t.TempDir()
	r := &Runner{Manager: manager, StateFile: filepath.Join(dir, "state.json"), CallsFile: filepath.Join(dir, "calls.jsonl"), FailFile: filepath.Join(dir, "fail.json")}
	if err := r.save(State{Installed: installed}); err != nil {
		t.Fatal(err)
	}
	return r, dir
}

var ctx = context.Background()

const (
	debMain = "kingres_0.3.0+pg18-1_amd64.deb"
	debJit  = "kingres-jit_0.3.0+pg18-1_amd64.deb"
	rpmMain = "kingres-pg18-0.3.0-1.el9.x86_64.rpm"
)

// The helper reads the answers of the stand-in with its own parsers: the installed packages before and after an install, and a package file that it describes.
func TestADebInstallGoesThroughTheRealParsers(t *testing.T) {
	r, _ := newRunner(t, "dpkg", Installed{Name: "kingres", Version: "0.2.0+pg18-1"})
	m := upgrade.Dpkg{R: r}
	inv, err := m.Installed(ctx)
	if err != nil || inv.Main.Version.String() != "0.2.0" || inv.Main.Major != 18 {
		t.Fatalf("%+v %v", inv, err)
	}
	p, err := m.Describe(ctx, "/x/"+debMain)
	if err != nil || p.Version.String() != "0.3.0" || p.Revision != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	if out, err := m.Check(ctx, []string{"/x/" + debMain}); err != nil {
		t.Fatalf("%s %v", out, err)
	}
	if _, err := m.Install(ctx, []string{"/x/" + debMain, "/x/" + debJit}); err != nil {
		t.Fatal(err)
	}
	inv, err = m.Installed(ctx)
	if err != nil || inv.Main.Version.String() != "0.3.0" || inv.Parts["jit"].Version.String() != "0.3.0" {
		t.Fatalf("%+v %v", inv, err)
	}
	// older than the installed one: refused, nothing changes
	if _, err := m.Install(ctx, []string{"/x/kingres_0.2.0+pg18-1_amd64.deb"}); err == nil {
		t.Error("a downgrade was installed")
	}
	if inv, _ := m.Installed(ctx); inv.Main.Version.String() != "0.3.0" {
		t.Errorf("%+v", inv)
	}
}

func TestNothingInstalledIsTheStateOfAFirstInstall(t *testing.T) {
	r, _ := newRunner(t, "dpkg")
	if _, err := (upgrade.Dpkg{R: r}).Installed(ctx); !errors.Is(err, upgrade.ErrNotInstalled) {
		t.Errorf("%v", err)
	}
}

func TestADependencyThatIsNotMetIsRefusedByTheHelperCheck(t *testing.T) {
	r, _ := newRunner(t, "dpkg", Installed{Name: "kingres", Version: "0.2.0+pg18-1"})
	st, _ := r.load()
	st.Depends = map[string]string{debMain: "Depends: libmissing (>= 1.0), kingres-jit (= 0.3.0+pg18-1)"}
	st.System = []System{{Name: "libother", Arch: "amd64", Version: "2.0"}}
	_ = r.save(st)
	if _, err := (upgrade.Dpkg{R: r}).Check(ctx, []string{"/x/" + debMain}); err == nil || !strings.Contains(err.Error(), "libmissing") {
		t.Errorf("%v", err)
	}
	st.System = append(st.System, System{Name: "libmissing", Arch: "amd64", Version: "1.5"})
	_ = r.save(st)
	if _, err := (upgrade.Dpkg{R: r}).Check(ctx, []string{"/x/" + debMain, "/x/" + debJit}); err != nil {
		t.Errorf("a dependency that is installed, and one that the set satisfies: %v", err)
	}
}

func writeRules(t *testing.T, r *Runner, rules string) {
	t.Helper()
	if err := os.WriteFile(r.FailFile, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A rule fails the call that matches, the number of times it says, and changes nothing; "half" unpacks and fails, which the helper reads as a half installed system.
func TestTheStandInFailsOnDemand(t *testing.T) {
	r, _ := newRunner(t, "dpkg", Installed{Name: "kingres", Version: "0.2.0+pg18-1"})
	m := upgrade.Dpkg{R: r}
	writeRules(t, r, `[{"match":"--install","mode":"fail","times":1,"output":"dpkg: error: out of space"}]`)
	out, err := m.Install(ctx, []string{"/x/" + debMain})
	if err == nil || !strings.Contains(string(out), "out of space") {
		t.Fatalf("%q %v", out, err)
	}
	if inv, _ := m.Installed(ctx); inv.Main.Version.String() != "0.2.0" {
		t.Errorf("a failed install changed the system: %+v", inv)
	}
	if _, err := m.Install(ctx, []string{"/x/" + debMain}); err != nil {
		t.Errorf("the rule was for one call: %v", err)
	}
	r2, _ := newRunner(t, "dpkg", Installed{Name: "kingres", Version: "0.2.0+pg18-1"})
	writeRules(t, r2, `[{"match":"--install","mode":"half","output":"dpkg: error processing package"}]`)
	if _, err := (upgrade.Dpkg{R: r2}).Install(ctx, []string{"/x/" + debMain}); err == nil {
		t.Fatal("a half install succeeded")
	}
	if _, err := (upgrade.Dpkg{R: r2}).Installed(ctx); !errors.Is(err, upgrade.ErrHalfInstalled) {
		t.Errorf("the helper did not see the half installed state: %v", err)
	}
}

func TestAnRPMInstallGoesThroughTheRealParsers(t *testing.T) {
	r, _ := newRunner(t, "rpm", Installed{Name: "kingres-pg18", Version: "0.2.0", Release: "1.el9"})
	m := upgrade.RPM{R: r}
	inv, err := m.Installed(ctx)
	if err != nil || inv.Main.Version.String() != "0.2.0" || inv.Main.Dist != ".el9" {
		t.Fatalf("%+v %v", inv, err)
	}
	p, err := m.Describe(ctx, "/x/"+rpmMain)
	if err != nil || p.Version.String() != "0.3.0" || p.Dist != ".el9" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := m.Check(ctx, []string{"/x/" + rpmMain}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(ctx, []string{"/x/" + rpmMain}); err != nil {
		t.Fatal(err)
	}
	if inv, _ := m.Installed(ctx); inv.Main.Version.String() != "0.3.0" {
		t.Errorf("%+v", inv)
	}
	if _, err := m.Install(ctx, []string{"/x/kingres-pg18-0.2.5-1.el9.x86_64.rpm"}); err == nil {
		t.Error("an older package was installed")
	}
	writeRules(t, r, `[{"match":"--upgrade --test","mode":"fail","output":"error: Failed dependencies"}]`)
	if _, err := m.Check(ctx, []string{"/x/" + rpmMain}); err == nil {
		t.Error("the check did not fail on demand")
	}
}

func TestEveryCallIsRecordedAndASlowRuleWaits(t *testing.T) {
	r, dir := newRunner(t, "dpkg", Installed{Name: "kingres", Version: "0.2.0+pg18-1"})
	m := upgrade.Dpkg{R: r}
	_, _ = m.Installed(ctx)
	_, _ = m.Check(ctx, []string{"/x/" + debMain})
	b, _ := os.ReadFile(filepath.Join(dir, "calls.jsonl"))
	if n := strings.Count(string(b), "\n"); n < 4 || !strings.Contains(string(b), "dpkg-query") || !strings.Contains(string(b), "--dry-run") {
		t.Errorf("%d calls recorded: %s", n, b)
	}
	writeRules(t, r, `[{"match":"dpkg-query","mode":"slow","times":1,"delay_ms":50}]`)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.Run(cctx, []string{"/usr/bin/dpkg-query", "--show", "kingres*"}); err == nil {
		t.Error("a slow call ignored the end of its context")
	}
	if c := compare("0.10.0", "0.9.0"); c != 1 {
		t.Errorf("0.10.0 against 0.9.0: %d", c)
	}
}

// A rule with "not" fails the install and leaves its dry run alone.
func TestARuleCanLeaveTheDryRunAlone(t *testing.T) {
	r, _ := newRunner(t, "dpkg", Installed{Name: "kingres", Version: "0.2.0+pg18-1"})
	m := upgrade.Dpkg{R: r}
	writeRules(t, r, `[{"match":"--install","not":"--dry-run","mode":"fail","output":"dpkg: error: out of space"}]`)
	if _, err := m.Install(ctx, []string{"/x/" + debMain}); err == nil {
		t.Error("the install was not failed")
	}
	if _, err := m.Check(ctx, []string{"/x/" + debMain}); err != nil {
		t.Errorf("the dry run was failed by a rule that excludes it: %v", err)
	}
}
