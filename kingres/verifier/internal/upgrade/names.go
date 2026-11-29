// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgrade is the code of the root-owned upgrade helper of KingresDB
// (phase 19, ADR 0036, ADR 0038 and ADR 0039; design/cluster-upgrade-phase19.md).
//
// The helper installs one package file, and only a file whose SHA-256 is in a sums
// file whose signed note verifies with a trusted release key. It takes nothing
// else: no path, no program name, no package manager argument comes from a request.
//
// The package is standard library plus the verifier's own packages that read the
// release (internal/release, internal/signednote, internal/edkey, internal/safefile),
// so that the helper checks a release with the very code that the release tool
// signs it with. The files of the package:
//
//	names.go    the file names and versions that are accepted, and the order of versions
//	keys.go     the set of trusted release keys, the endorsement of a key, retirement
//	verify.go   the signed note and the sums
//	manager.go  dpkg and rpm behind a Runner: the only commands that are ever run
//	helper.go   what a request is, the checks in their order, the audit line
//	wire_*.go   the Unix socket, the peer's credentials, the passed file descriptor (Linux)
package upgrade

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

// Pkg is a KingresDB package, as a file name says it or as the package manager reports it.
type Pkg struct {
	Name     string // the package name: kingres (deb) or kingres-pg<major> (rpm)
	Major    int    // the PostgreSQL major, 18 or 19
	Version  Version
	Revision int
	Dist     string // rpm only: the dist tag of the release field, such as .el9 or .fc45; empty for deb
}

// Version is a KingresDB version: three numbers and, for a version that is not a release, a suffix.
type Version struct {
	Major, Minor, Patch int
	Pre                 string // "" for a release; for example "rc1" or "dev"
}

func (v Version) String() string {
	s := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Pre != "" {
		s += "-" + v.Pre
	}
	return s
}

// MaxNumber bounds every number of a version, a revision and a major, so that a name cannot overflow anything.
const MaxNumber = 9999

var (
	// A name that the helper accepts for a Debian package: kingres_<X.Y.Z>+pg<NN>-<revision>_amd64.deb. A pre-release is not accepted:
	// the releases that GitHub offers are not pre-releases (ADR 0035), and an upload is held to the same rule.
	debNameRE = regexp.MustCompile(`^kingres_([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})\+pg([0-9]{2})-([0-9]{1,4})_amd64\.deb$`)
	// kingres-pg<NN>-<X.Y.Z>-<revision>.<el|fc><N>.x86_64.rpm
	rpmNameRE = regexp.MustCompile(`^kingres-pg([0-9]{2})-([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})-([0-9]{1,4})\.((?:el|fc)[0-9]{1,3})\.x86_64\.rpm$`)
	// What dpkg-query reports for the installed package: 0.2.0+pg18-1, or 0.2.0-rc1+pg18-1 for a build that is not a release.
	debInstalledRE = regexp.MustCompile(`^([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})(?:[-~]([0-9A-Za-z.]{1,16}))?\+pg([0-9]{2})-([0-9]{1,4})$`)
	// The version and the release fields of the installed RPM: 0.2.0 or 0.2.0~rc1, and 1.el9.
	rpmInstalledVersionRE = regexp.MustCompile(`^([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})(?:[-~]([0-9A-Za-z.]{1,16}))?$`)
	rpmInstalledReleaseRE = regexp.MustCompile(`^([0-9]{1,4})\.((?:el|fc)[0-9]{1,3})$`)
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

// ParseDebName reads the name of a Debian package file.
func ParseDebName(name string) (Pkg, error) {
	m := debNameRE.FindStringSubmatch(name)
	if m == nil || !noLeadingZero(m[1], m[2], m[3], m[5]) || m[5] == "0" {
		return Pkg{}, ErrName
	}
	return Pkg{Name: "kingres", Major: atoi(m[4]),
		Version: Version{Major: atoi(m[1]), Minor: atoi(m[2]), Patch: atoi(m[3])}, Revision: atoi(m[5])}, nil
}

// ParseRPMName reads the name of an RPM file.
func ParseRPMName(name string) (Pkg, error) {
	m := rpmNameRE.FindStringSubmatch(name)
	if m == nil || !noLeadingZero(m[2], m[3], m[4], m[5]) || m[5] == "0" {
		return Pkg{}, ErrName
	}
	return Pkg{Name: "kingres-pg" + m[1], Major: atoi(m[1]),
		Version:  Version{Major: atoi(m[2]), Minor: atoi(m[3]), Patch: atoi(m[4])},
		Revision: atoi(m[5]), Dist: "." + m[6]}, nil
}

// ParseDebInstalled reads the version that dpkg reports for the installed (or the described) package.
func ParseDebInstalled(version string) (Pkg, error) {
	m := debInstalledRE.FindStringSubmatch(version)
	if m == nil || !noLeadingZero(m[1], m[2], m[3], m[6]) {
		return Pkg{}, fmt.Errorf("the version %q is not of the form X.Y.Z+pgNN-REVISION", version)
	}
	return Pkg{Name: "kingres", Major: atoi(m[5]),
		Version: Version{Major: atoi(m[1]), Minor: atoi(m[2]), Patch: atoi(m[3]), Pre: m[4]}, Revision: atoi(m[6])}, nil
}

// ParseRPMInstalled reads the name, the version and the release that rpm reports.
func ParseRPMInstalled(name, version, release string) (Pkg, error) {
	var major int
	switch name {
	case "kingres-pg18":
		major = 18
	case "kingres-pg19":
		major = 19
	default:
		return Pkg{}, fmt.Errorf("the package %q is not a KingresDB package", name)
	}
	v := rpmInstalledVersionRE.FindStringSubmatch(version)
	r := rpmInstalledReleaseRE.FindStringSubmatch(release)
	if v == nil || r == nil || !noLeadingZero(v[1], v[2], v[3], r[1]) {
		return Pkg{}, fmt.Errorf("the version %q and release %q are not of the form X.Y.Z and REVISION.distNN", version, release)
	}
	return Pkg{Name: name, Major: major,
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
