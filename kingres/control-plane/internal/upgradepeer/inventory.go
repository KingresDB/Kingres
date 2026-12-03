// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradepeer

import (
	"regexp"
	"strings"
)

var (
	rpmMainRE = regexp.MustCompile(`^kingres-pg[0-9]{2}$`)
	versionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})`)
)

func isRPMMain(name string) bool { return rpmMainRE.MatchString(name) }

func splitItems(text string) []string {
	var out []string
	for _, it := range strings.Split(text, ";") {
		if it = strings.TrimSpace(it); it != "" {
			out = append(out, it)
		}
	}
	return out
}

// fieldsOf reads "<name> <version>-<revision> pg<major> [dist]": the name and the version without the revision.
func fieldsOf(item string) (name, version string, ok bool) {
	f := strings.Fields(item)
	if len(f) < 3 {
		return "", "", false
	}
	v, _, _ := strings.Cut(f[1], "-")
	if !versionRE.MatchString(v) {
		return "", "", false
	}
	return f[0], v, true
}

// partOf is the optional part that a package name stands for: kingres-jit and kingres-pg18-jit are "jit", kingres-dev and kingres-pg18-devel are "dev".
func partOf(name string) string {
	name = strings.TrimPrefix(name, "kingres-")
	if i := strings.Index(name, "-"); strings.HasPrefix(name, "pg") && i > 0 {
		name = name[i+1:]
	}
	if name == "devel" {
		return "dev"
	}
	return name
}

// PartOfFile is the optional part of a package file of a set ("" for the main package).
func PartOfFile(name string) string {
	for _, p := range []string{"plpython", "plperl", "jit"} {
		if strings.Contains(name, "kingres-"+p+"_") || strings.Contains(name, "-"+p+"-") {
			return p
		}
	}
	if strings.Contains(name, "kingres-dev_") || strings.Contains(name, "-devel-") {
		return "dev"
	}
	return ""
}
