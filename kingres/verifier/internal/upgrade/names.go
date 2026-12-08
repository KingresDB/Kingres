// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgrade is the code of the root-owned upgrade helper of KingresDB
// (phase 19, ADR 0036, ADR 0038 and ADR 0039; design/cluster-upgrade-phase19.md).
//
// The helper installs a set of package files (one main package and the optional packages that are installed with it, ADR 0046), and only files
// whose checksums are in a sums file whose signed note verifies with a trusted release key. It takes nothing else: no path, no program name, no
// package manager argument comes from a request.
//
// The package is standard library plus the verifier's own packages that read the
// release (internal/release, internal/signednote, internal/edkey, internal/safefile),
// so that the helper checks a release with the very code that the release tool
// signs it with. The files of the package:
//
//	names.go    the file names and versions that are accepted, and the order of versions
//	keys.go     the set of trusted release keys, the endorsement and retirement statements
//	verify.go   the signed note and the sums
//	manager.go  dpkg and rpm behind a Runner: the only commands that are ever run
//	helper.go   what a request is, the checks in their order, the audit line
//	strict.go   the strict decoding of a request
//	wire_*.go   the Unix socket, the peer's credentials, the passed file descriptors (Linux)
package upgrade

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Pkg is a KingresDB package, as a file name says it or as the package manager reports it.
type Pkg struct {
	Name     string // the package name: kingres or kingres-<part> (deb), kingres-pg<major> or kingres-pg<major>-<part> (rpm)
	Part     string // "" for the main package, else plpython, plperl, jit, dev (the RPM names the last one devel)
	Major    int    // the PostgreSQL major, 18 or 19
	Version  Version
	Revision int
	Dist     string // rpm: the dist tag of the release field, such as .el9 or .fc45; deb: "" on Ubuntu, "+deb12" or "+deb13" on a Debian target (ADR 0076)
}

// Version is a KingresDB version: three numbers and, for a version that is not a release, a suffix.
type Version struct {
	Major, Minor, Patch int
	Pre                 string // "" for a release; for example "rc1" (written with a tilde in a package version)
}

func (v Version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		s += "~" + v.Pre
	}
	return s
}

var (
	// A name that the helper accepts for a Debian package: kingres[-<part>]_<X.Y.Z>+pg<NN>-<revision>[+deb<N>]_amd64.deb (the suffix of a Debian 12 or 13 package, ADR 0076; none on Ubuntu). A pre-release is not accepted:
	// the releases that GitHub offers are not pre-releases (ADR 0035), and an upload is held to the same rule.
	debNameRE = regexp.MustCompile(`^kingres(?:-(plpython|plperl|jit|dev))?_([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})\+pg([0-9]{2})-([0-9]{1,4})(\+deb[1-9][0-9]{0,2})?_amd64\.deb$`)
	// kingres-pg<NN>[-<part>]-<X.Y.Z>-<revision>.<el|fc><N>.x86_64.rpm
	rpmNameRE = regexp.MustCompile(`^kingres-pg([0-9]{2})(?:-(plpython|plperl|jit|devel))?-([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})-([0-9]{1,4})\.((?:el|fc)[0-9]{1,3})\.x86_64\.rpm$`)
	// What dpkg reports for an installed or described package: 0.2.0+pg18-1 (0.4.0+pg18-1+deb12 on a Debian target), or 0.2.0~rc1+pg18-1 for a build that is not a release. A "-rc1" suffix
	// is not accepted: dpkg orders "-" after "+", so the order of such a version is not the order that Newer gives (review L3).
	debInstalledRE = regexp.MustCompile(`^([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})(?:~([0-9A-Za-z.]{1,16}))?\+pg([0-9]{2})-([0-9]{1,4})(\+deb[1-9][0-9]{0,2})?$`)
	// The version and the release fields of the installed RPM: 0.2.0 or 0.2.0~rc1, and 1.el9.
	rpmInstalledVersionRE = regexp.MustCompile(`^([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})(?:~([0-9A-Za-z.]{1,16}))?$`)
	rpmInstalledReleaseRE = regexp.MustCompile(`^([0-9]{1,4})\.((?:el|fc)[0-9]{1,3})$`)
	rpmInstalledNameRE    = regexp.MustCompile(`^kingres-pg(18|19)(?:-(plpython|plperl|jit|devel))?$`)
)

// Errors of the names.
var (
	ErrName = errors.New("the file name is not the name of a KingresDB package for this system")
)

func atoi(s string) int {
	n, _ := strconv.Atoi(s) // the expressions above allow digits only, at most four
	return n
}

// noLeadingZero reports whether every number text is "0" or does not start with a zero: 01.2.3 and 1.2.3 must not be two names of one version.
func noLeadingZero(texts ...string) bool {
	for _, s := range texts {
		if len(s) > 1 && s[0] == '0' {
			return false
		}
	}
	return true
}

func debPkgName(part string) string {
	if part == "" {
		return "kingres"
	}
	return "kingres-" + part
}

func rpmPkgName(major int, part string) string {
	if part == "" {
		return fmt.Sprintf("kingres-pg%d", major)
	}
	return fmt.Sprintf("kingres-pg%d-%s", major, part)
}

// ParseDebName reads the name of a Debian package file.
func ParseDebName(name string) (Pkg, error) {
	m := debNameRE.FindStringSubmatch(name)
	if m == nil || !noLeadingZero(m[2], m[3], m[4], m[6]) || m[6] == "0" {
		return Pkg{}, ErrName
	}
	return Pkg{Name: debPkgName(m[1]), Part: m[1], Major: atoi(m[5]),
		Version: Version{Major: atoi(m[2]), Minor: atoi(m[3]), Patch: atoi(m[4])}, Revision: atoi(m[6]), Dist: m[7]}, nil
}

// ParseRPMName reads the name of an RPM file.
func ParseRPMName(name string) (Pkg, error) {
	m := rpmNameRE.FindStringSubmatch(name)
	if m == nil || !noLeadingZero(m[3], m[4], m[5], m[6]) || m[6] == "0" {
		return Pkg{}, ErrName
	}
	major := atoi(m[1])
	return Pkg{Name: rpmPkgName(major, m[2]), Part: m[2], Major: major,
		Version:  Version{Major: atoi(m[3]), Minor: atoi(m[4]), Patch: atoi(m[5])},
		Revision: atoi(m[6]), Dist: "." + m[7]}, nil
}

// ParseDebInstalled reads the package name and the version that dpkg reports for the installed (or the described) package.
func ParseDebInstalled(name, version string) (Pkg, error) {
	part := ""
	switch name {
	case "kingres":
	case "kingres-plpython", "kingres-plperl", "kingres-jit", "kingres-dev":
		part = strings.TrimPrefix(name, "kingres-")
	default:
		return Pkg{}, fmt.Errorf("the package %q is not a KingresDB package", cleanLine(name))
	}
	m := debInstalledRE.FindStringSubmatch(version)
	if m == nil || !noLeadingZero(m[1], m[2], m[3], m[6]) {
		return Pkg{}, fmt.Errorf("the version %q is not of the form X.Y.Z+pgNN-REVISION", cleanLine(version))
	}
	return Pkg{Name: name, Part: part, Major: atoi(m[5]),
		Version: Version{Major: atoi(m[1]), Minor: atoi(m[2]), Patch: atoi(m[3]), Pre: m[4]}, Revision: atoi(m[6]), Dist: m[7]}, nil
}

// ParseRPMInstalled reads the name, the version and the release that rpm reports.
func ParseRPMInstalled(name, version, release string) (Pkg, error) {
	n := rpmInstalledNameRE.FindStringSubmatch(name)
	if n == nil {
		return Pkg{}, fmt.Errorf("the package %q is not a KingresDB package", cleanLine(name))
	}
	v := rpmInstalledVersionRE.FindStringSubmatch(version)
	r := rpmInstalledReleaseRE.FindStringSubmatch(release)
	if v == nil || r == nil || !noLeadingZero(v[1], v[2], v[3], r[1]) {
		return Pkg{}, fmt.Errorf("the version %q and release %q are not of the form X.Y.Z and REVISION.distNN", cleanLine(version), cleanLine(release))
	}
	return Pkg{Name: name, Part: n[2], Major: atoi(n[1]),
		Version:  Version{Major: atoi(v[1]), Minor: atoi(v[2]), Patch: atoi(v[3]), Pre: v[4]},
		Revision: atoi(r[1]), Dist: "." + r[2]}, nil
}

// Newer reports whether candidate is strictly newer than installed: a larger X.Y.Z; the same X.Y.Z when the installed one is not a release (a
// build with a suffix) and the candidate is; or the same release with a larger revision. The same version and revision is not newer, so a reinstall
// is refused, and so is every older one.
func Newer(installed, candidate Pkg) bool {
	a, b := installed.Version, candidate.Version
	switch {
	case a.Major != b.Major:
		return b.Major > a.Major
	case a.Minor != b.Minor:
		return b.Minor > a.Minor
	case a.Patch != b.Patch:
		return b.Patch > a.Patch
	}
	switch {
	case a.Pre != "" && b.Pre == "":
		return true
	case a.Pre == "" && b.Pre != "":
		return false
	case a.Pre != b.Pre:
		return false // two different suffixes have no order that this code claims to know
	}
	return candidate.Revision > installed.Revision
}
