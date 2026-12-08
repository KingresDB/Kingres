// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"strings"
	"testing"
)

func TestDebNames(t *testing.T) {
	ok := map[string]Pkg{
		"kingres_0.2.0+pg18-1_amd64.deb":     {Name: "kingres", Major: 18, Version: Version{0, 2, 0, ""}, Revision: 1},
		"kingres_10.20.30+pg19-12_amd64.deb": {Name: "kingres", Major: 19, Version: Version{10, 20, 30, ""}, Revision: 12},
	}
	for n, want := range ok {
		got, err := ParseDebName(n)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v", n, got, err)
		}
	}
	bad := []string{
		"", "kingres_0.2.0+pg18-1_amd64.deb ", " kingres_0.2.0+pg18-1_amd64.deb", "../kingres_0.2.0+pg18-1_amd64.deb", "/kingres_0.2.0+pg18-1_amd64.deb",
		"kingres_0.2.0+pg18-1_arm64.deb", "kingres_0.2.0+pg18-1_amd64.rpm", "kingres_0.2+pg18-1_amd64.deb", "kingres_0.2.0-rc1+pg18-1_amd64.deb",
		"kingres_00.2.0+pg18-1_amd64.deb", "kingres_0.2.0+pg18-0_amd64.deb", "kingres_0.2.0+pg18-01_amd64.deb", "kingres_0.2.0+pg1-1_amd64.deb",
		"kingres_0.2.0+pg18-1_amd64.deb\n", "kingres_0.2.0+pg18-1_amd64.deb\x00", "kingres_99999.2.0+pg18-1_amd64.deb", "Kingres_0.2.0+pg18-1_amd64.deb",
		"kingres-pg18-0.2.0-1.el9.x86_64.rpm", "-kingres_0.2.0+pg18-1_amd64.deb",
	}
	for _, n := range bad {
		if _, err := ParseDebName(n); err == nil {
			t.Errorf("%q was accepted", n)
		}
	}
}

func TestRPMNames(t *testing.T) {
	got, err := ParseRPMName("kingres-pg19-0.2.0-3.fc45.x86_64.rpm")
	if err != nil || got != (Pkg{Name: "kingres-pg19", Major: 19, Version: Version{0, 2, 0, ""}, Revision: 3, Dist: ".fc45"}) {
		t.Fatalf("%+v %v", got, err)
	}
	for _, n := range []string{
		"kingres-pg18-0.2.0-1.el9.aarch64.rpm", "kingres-pg18-0.2.0-1.x86_64.rpm", "kingres-pg18-0.2.0-1.el9.x86_64.rpm.sig", "kingres-pg18-pgvector-0.8.7-1.el9.x86_64.rpm",
		"kingres-pg18-0.2.0~rc1-1.el9.x86_64.rpm", "kingres-pg18-0.2.0-1.suse15.x86_64.rpm", "kingres-pg18-0.2.0-1.el9.x86_64.rpm\n", "kingres_0.2.0+pg18-1_amd64.deb",
	} {
		if _, err := ParseRPMName(n); err == nil {
			t.Errorf("%q was accepted", n)
		}
	}
}

func TestInstalledVersions(t *testing.T) {
	p, err := ParseDebInstalled("kingres", "0.2.0~rc1+pg18-2")
	if err != nil || p.Version != (Version{0, 2, 0, "rc1"}) || p.Revision != 2 || p.Major != 18 {
		t.Fatalf("%+v %v", p, err)
	}
	for _, v := range []string{"1:0.2.0+pg18-1", "0.2.0-rc1+pg18-1"} {
		if _, err := ParseDebInstalled("kingres", v); err == nil {
			t.Fatalf("%q was accepted", v)
		}
	}
	if pp, err := ParseDebInstalled("kingres-plpython", "0.2.0+pg18-1"); err != nil || pp.Part != "plpython" {
		t.Fatal(pp, err)
	}
	if _, err := ParseDebInstalled("kingres-foo", "0.2.0+pg18-1"); err == nil {
		t.Fatal("an unknown package was accepted")
	}
	r, err := ParseRPMInstalled("kingres-pg18", "0.2.0~rc1", "1.el9")
	if err != nil || r.Version.Pre != "rc1" || r.Dist != ".el9" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, c := range [][3]string{{"kingres", "0.2.0", "1.el9"}, {"kingres-pg20", "0.2.0", "1.el9"}, {"kingres-pg18", "0.2", "1.el9"}, {"kingres-pg18", "0.2.0", "1"}} {
		if _, err := ParseRPMInstalled(c[0], c[1], c[2]); err == nil {
			t.Errorf("%v was accepted", c)
		}
	}
}

func TestNewer(t *testing.T) {
	mk := func(a, b, c int, pre string, rev int) Pkg { return Pkg{Version: Version{a, b, c, pre}, Revision: rev} }
	cases := []struct {
		inst, cand Pkg
		want       bool
	}{
		{mk(0, 1, 0, "", 1), mk(0, 2, 0, "", 1), true},
		{mk(0, 1, 9, "", 1), mk(0, 2, 0, "", 1), true},
		{mk(0, 2, 0, "", 1), mk(0, 2, 0, "", 2), true},
		{mk(0, 2, 0, "", 1), mk(0, 2, 0, "", 1), false}, // the same: a reinstall
		{mk(0, 2, 0, "", 2), mk(0, 2, 0, "", 1), false},
		{mk(0, 3, 0, "", 1), mk(0, 2, 9, "", 9), false}, // a downgrade
		{mk(1, 0, 0, "", 1), mk(0, 9, 9, "", 9), false},
		{mk(0, 2, 0, "rc1", 1), mk(0, 2, 0, "", 1), true}, // a build that is not a release gives way to the release
		{mk(0, 2, 0, "rc1", 1), mk(0, 2, 0, "", 1), true},
		{mk(0, 2, 0, "", 1), mk(0, 2, 0, "rc1", 5), false},
		{mk(0, 2, 0, "rc1", 1), mk(0, 2, 0, "rc2", 1), false}, // two suffixes: no claim
	}
	for i, c := range cases {
		if got := Newer(c.inst, c.cand); got != c.want {
			t.Errorf("case %d: %+v -> %+v: %v", i, c.inst, c.cand, got)
		}
	}
}

func TestOptionalPackageNames(t *testing.T) {
	d, err := ParseDebName("kingres-plpython_0.2.0+pg18-1_amd64.deb")
	if err != nil || d.Name != "kingres-plpython" || d.Part != "plpython" {
		t.Fatalf("%+v %v", d, err)
	}
	r, err := ParseRPMName("kingres-pg18-devel-0.2.0-1.el9.x86_64.rpm")
	if err != nil || r.Name != "kingres-pg18-devel" || r.Part != "devel" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, n := range []string{"kingres-foo_0.2.0+pg18-1_amd64.deb", "kingres-dev-plpython_0.2.0+pg18-1_amd64.deb", "kingres-pg18-pgvector-0.8.7-1.el9.x86_64.rpm", "kingres-pg18-dev-0.2.0-1.el9.x86_64.rpm"} {
		if _, e1 := ParseDebName(n); e1 == nil {
			if _, e2 := ParseRPMName(n); e2 == nil {
				t.Errorf("%q was accepted", n)
			}
		}
	}
}

// The package of a Debian target (ADR 0076) has +deb12 or +deb13 after the revision; the Ubuntu forms stay as they are.
func TestDebianTargetNames(t *testing.T) {
	ok := map[string]Pkg{
		"kingres_0.4.0+pg18-1+deb12_amd64.deb": {Name: "kingres", Major: 18, Version: Version{0, 4, 0, ""}, Revision: 1, Dist: "+deb12"},
		"kingres_0.4.0+pg19-3+deb13_amd64.deb": {Name: "kingres", Major: 19, Version: Version{0, 4, 0, ""}, Revision: 3, Dist: "+deb13"},
		"kingres_0.4.0+pg18-1_amd64.deb":       {Name: "kingres", Major: 18, Version: Version{0, 4, 0, ""}, Revision: 1},
	}
	for n, want := range ok {
		got, err := ParseDebName(n)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v", n, got, err)
		}
	}
	for _, n := range []string{
		"kingres_0.4.0+pg18-1+deb_amd64.deb", "kingres_0.4.0+pg18-1+deb012_amd64.deb", "kingres_0.4.0+pg18-1+deb0_amd64.deb", "kingres_0.4.0+pg18-1~deb12_amd64.deb",
		"kingres_0.4.0+pg18-1+deb12+deb13_amd64.deb", "kingres_0.4.0+pg18-1+deb1234_amd64.deb", "kingres_0.4.0+pg18-1+ubuntu_amd64.deb", "kingres_0.4.0+pg18-1-deb12_amd64.deb",
	} {
		if _, err := ParseDebName(n); err == nil {
			t.Errorf("%q was accepted", n)
		}
	}
	// the version that dpkg reports for the installed package is the file name without the package name and the architecture, and both agree
	for n, want := range ok {
		ver := strings.TrimSuffix(strings.TrimPrefix(n, "kingres_"), "_amd64.deb")
		got, err := ParseDebInstalled("kingres", ver)
		if err != nil || got != want {
			t.Errorf("installed %s: %+v %v", ver, got, err)
		}
	}
	for _, v := range []string{"0.4.0+pg18-1+deb", "0.4.0+pg18-1~deb12", "0.4.0+pg18+deb12", "0.4.0+pg18-1+deb012"} {
		if _, err := ParseDebInstalled("kingres", v); err == nil {
			t.Errorf("installed %q was accepted", v)
		}
	}
	// an optional package of a Debian target carries the suffix too
	if p, err := ParseDebName("kingres-plpython_0.4.0+pg18-1+deb12_amd64.deb"); err != nil || p.Part != "plpython" || p.Dist != "+deb12" {
		t.Errorf("optional package: %+v %v", p, err)
	}
	// the order of versions does not depend on the target; the helper refuses a package of another target by Dist
	a, _ := ParseDebInstalled("kingres", "0.4.0+pg18-1+deb12")
	b, _ := ParseDebInstalled("kingres", "0.4.0+pg18-2+deb12")
	if !Newer(a, b) || Newer(b, a) || Newer(a, a) {
		t.Error("the revision decides within one target")
	}
}
