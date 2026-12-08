// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradestore

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The rules of the upgrade manifest, the same as the strict parser of the verifier (kingres/verifier/internal/upgrade/manifest.go): the control plane cannot import that
// module, so every rule is written here too, and a test reads the same fixtures (kingres/verifier/internal/upgrade/testdata/manifest-cases.json) and requires the two to agree
// on every case. A release that one of them reads and the other refuses is a bug of one of them.

var (
	manVersionRE  = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})$`)
	manNameRE     = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,63}$`)
	manPlatformRE = regexp.MustCompile(`^(deb|deb[1-9][0-9]{0,2}|(el|fc)[0-9]{1,3})-amd64$`)
	manExtVerRE   = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,31}$`)
	manInternalRE = regexp.MustCompile(`^[0-9]{1,4}$`)
	manCommitRE   = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	manKeyRE      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]{0,63}$`)
	manPkgRE      = regexp.MustCompile(`^[a-z][a-z0-9+.-]{0,63}$`)
	debNameRE     = regexp.MustCompile(`^kingres(?:-(plpython|plperl|jit|dev))?_([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})\+pg([0-9]{2})-([0-9]{1,4})(\+deb[1-9][0-9]{0,2})?_amd64\.deb$`)
	rpmNameRE     = regexp.MustCompile(`^kingres-pg([0-9]{2})(?:-(plpython|plperl|jit|devel))?-([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})-([0-9]{1,4})\.((?:el|fc)[0-9]{1,3})\.x86_64\.rpm$`)
)

// maxFilesPerSet is the most files the helper takes in one set (the main package and seven optional ones).
const maxFilesPerSet = 8

func manErr(format string, a ...any) error {
	return fmt.Errorf("the upgrade manifest is not valid: %s", fmt.Sprintf(format, a...))
}

func three(s string) ([3]int, bool) {
	m := manVersionRE.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := 0; i < 3; i++ {
		out[i], _ = strconv.Atoi(m[i+1])
	}
	return out, true
}

func lessThree(a, b [3]int) bool {
	for i := 0; i < 3; i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func noLeadingZero(texts ...string) bool {
	for _, s := range texts {
		if len(s) > 1 && s[0] == '0' {
			return false
		}
	}
	return true
}

// pkgOf reads a package file name: the part ("" for the main package), the major and the version, the family of the platform ("deb", "el9"...) and whether it is a main package.
func pkgOf(name string, deb bool) (part, version, family string, major int, ok bool) {
	if deb {
		m := debNameRE.FindStringSubmatch(name)
		if m == nil || !noLeadingZero(m[2], m[3], m[4], m[6]) || m[6] == "0" {
			return
		}
		mj, _ := strconv.Atoi(m[5])
		fam := "deb"
		if m[7] != "" {
			fam = strings.TrimPrefix(m[7], "+") // a Debian 12 or 13 package: deb12, deb13 (ADR 0076)
		}
		return m[1], m[2] + "." + m[3] + "." + m[4], fam, mj, true
	}
	m := rpmNameRE.FindStringSubmatch(name)
	if m == nil || !noLeadingZero(m[3], m[4], m[5], m[6]) || m[6] == "0" {
		return
	}
	mj, _ := strconv.Atoi(m[1])
	return m[2], m[3] + "." + m[4] + "." + m[5], m[7], mj, true
}

// Validate checks every member of a manifest, as the verifier does.
func (m Manifest) Validate() error {
	if m.BuildCommit != nil && !manCommitRE.MatchString(*m.BuildCommit) {
		return manErr("build_commit %q is not a lowercase hex commit id of 7 to 64 characters", *m.BuildCommit)
	}
	ver, ok := three(m.Version)
	if !ok {
		return manErr("version %q is not three numbers", m.Version)
	}
	from, ok := three(m.MinFrom)
	if !ok {
		return manErr("min_from %q is not three numbers", m.MinFrom)
	}
	if !lessThree(from, ver) {
		return manErr("min_from %s is not lower than the version %s", m.MinFrom, m.Version)
	}
	if m.SysdbVersion < 1 || m.SysdbVersion > 100000 {
		return manErr("sysdb_version %d is not between 1 and 100000", m.SysdbVersion)
	}
	if !manInternalRE.MatchString(m.InternalVersion) {
		return manErr("internal_version %q is not a number of at most four digits", m.InternalVersion)
	}
	if len(m.Packages) == 0 || len(m.Packages) > 2 {
		return manErr("packages has %d majors, expected one or two", len(m.Packages))
	}
	for major, plats := range m.Packages {
		if major != "pg18" && major != "pg19" {
			return manErr("package major %q is not pg18 or pg19", major)
		}
		if len(plats) == 0 || len(plats) > 16 {
			return manErr("%s has %d platforms", major, len(plats))
		}
		for plat, p := range plats {
			if !manPlatformRE.MatchString(plat) {
				return manErr("platform %q is not deb-amd64, deb<N>-amd64, el<N>-amd64 or fc<N>-amd64", plat)
			}
			if err := checkPlatform(m.Version, major, plat, p); err != nil {
				return err
			}
		}
	}
	if len(m.Extensions) == 0 || len(m.Extensions) > 64 {
		return manErr("extensions has %d entries", len(m.Extensions))
	}
	for name, e := range m.Extensions {
		if !manNameRE.MatchString(name) || !manExtVerRE.MatchString(e.DefaultVersion) || !manExtVerRE.MatchString(e.UpdatesFrom) {
			return manErr("extension %q has a name or a version that is not valid", name)
		}
	}
	if err := checkNames("routing_settings", m.RoutingSettings, manNameRE, 64); err != nil {
		return err
	}
	if err := checkNames("conffile_changes.removed", m.ConffileChanges.Removed, manKeyRE, 64); err != nil {
		return err
	}
	if err := checkNames("conffile_changes.new_mandatory", m.ConffileChanges.NewMandatory, manKeyRE, 64); err != nil {
		return err
	}
	if len(m.ConffileChanges.Renamed) > 64 {
		return manErr("conffile_changes.renamed has %d entries", len(m.ConffileChanges.Renamed))
	}
	for from, to := range m.ConffileChanges.Renamed {
		if !manKeyRE.MatchString(from) || !manKeyRE.MatchString(to) || from == to {
			return manErr("conffile_changes.renamed %q to %q is not valid", from, to)
		}
	}
	if len(m.NotesURL) > 256 || !strings.HasPrefix(m.NotesURL, "https://") || strings.ContainsAny(m.NotesURL, " \t\r\n\x00\"<>") {
		return manErr("notes_url is not an https address")
	}
	return nil
}

func checkNames(what string, list []string, re *regexp.Regexp, max int) error {
	if len(list) > max {
		return manErr("%s has %d entries", what, len(list))
	}
	seen := map[string]bool{}
	for _, s := range list {
		if !re.MatchString(s) || seen[s] {
			return manErr("%s: %q is not valid or is listed twice", what, s)
		}
		seen[s] = true
	}
	return nil
}

func checkPlatform(version, major, plat string, p ManifestPlatform) error {
	if len(p.Optional) > maxFilesPerSet-1 {
		return manErr("%s %s has %d optional packages", major, plat, len(p.Optional))
	}
	family := strings.TrimSuffix(plat, "-amd64")
	seen := map[string]bool{}
	check := func(name string, wantMain bool) error {
		part, ver, fam, mj, ok := pkgOf(name, strings.HasPrefix(family, "deb"))
		switch {
		case !ok:
			return manErr("%s %s: %q is not a package file of this platform", major, plat, name)
		case "pg"+strconv.Itoa(mj) != major:
			return manErr("%s %s: %q is of another major", major, plat, name)
		case ver != version:
			return manErr("%s %s: %q is not of version %s", major, plat, name, version)
		case fam != family:
			return manErr("%s %s: %q is of another target", major, plat, name)
		case (part == "") != wantMain:
			return manErr("%s %s: %q is in the wrong list (main or optional)", major, plat, name)
		case seen[name]:
			return manErr("%s %s: %q is listed twice", major, plat, name)
		}
		seen[name] = true
		return nil
	}
	if err := check(p.Main, true); err != nil {
		return err
	}
	for _, o := range p.Optional {
		if err := check(o, false); err != nil {
			return err
		}
	}
	for _, s := range p.System {
		if !manPkgRE.MatchString(s) {
			return manErr("%s %s: the system package %q is not valid", major, plat, s)
		}
	}
	if len(p.System) > 64 {
		return manErr("%s %s: %d system packages", major, plat, len(p.System))
	}
	return nil
}
