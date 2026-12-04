// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// The dependency check of the Debian packages (review R1). dpkg unpacks before it checks Depends, and its dry run is not shown to report an unmet
// dependency, so the helper reads the Depends and Pre-Depends of every package of the set itself, after the signature and the hash were checked, and
// asks dpkg-query for each alternative. A package of the set satisfies a dependency on its own name. A dependency that is not installed by name (a virtual
// package, which no package of ours depends on) is not satisfied: the check fails closed. The dry run of dpkg stays as a second line.

var (
	debDepName    = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*$`)
	debDepVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z.+~:-]*$`) // it starts with a digit: a version is never read as an option of dpkg (review P3b)
	debDepAlt     = regexp.MustCompile(`^([a-z0-9][a-z0-9+.-]*)(?::([a-z0-9-]+))?(?:\s*\(\s*(<<|<=|=|>=|>>)\s*([0-9][0-9A-Za-z.+~:-]*)\s*\))?$`)
	dpkgRelation  = map[string]string{"<<": "lt", "<=": "le", "=": "eq", ">=": "ge", ">>": "gt"}
)

type depAlt struct{ name, arch, op, version string }

// parseDepends reads the value of Depends or Pre-Depends: clauses separated by commas, alternatives of a clause by bars.
func parseDepends(value string) ([][]depAlt, error) {
	var out [][]depAlt
	for _, clause := range strings.Split(value, ",") {
		clause = strings.TrimSpace(clause)
		if clause == "" {
			continue
		}
		var alts []depAlt
		for _, a := range strings.Split(clause, "|") {
			m := debDepAlt.FindStringSubmatch(strings.TrimSpace(a))
			if m == nil {
				return nil, fmt.Errorf("the dependency %q is not understood", cleanLine(a))
			}
			if m[2] != "" && m[2] != "any" {
				return nil, fmt.Errorf("the architecture qualifier %q of a dependency is not understood: only \":any\" is", cleanLine(m[2]))
			}
			alts = append(alts, depAlt{name: m[1], arch: m[2], op: m[3], version: m[4]})
		}
		out = append(out, alts)
	}
	return out, nil
}

// fieldsOf reads the output of dpkg-deb --field with several fields: "Name: value", a line that starts with a blank continues the value.
func fieldsOf(out string) map[string]string {
	m := map[string]string{}
	cur := ""
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if cur != "" {
				m[cur] += " " + strings.TrimSpace(line)
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			cur = ""
			continue
		}
		cur = k
		m[k] = strings.TrimSpace(v)
	}
	return m
}

// versionHolds asks dpkg whether have <op> want.
func (d Dpkg) versionHolds(ctx context.Context, have, op, want string) (bool, error) {
	rel, ok := dpkgRelation[op]
	if !ok || !debDepVersion.MatchString(have) || !debDepVersion.MatchString(want) {
		return false, errors.New("a version cannot be compared")
	}
	_, err := d.R.Run(ctx, []string{"/usr/bin/dpkg", "--compare-versions", have, rel, want})
	if err == nil {
		return true, nil
	}
	if isExit1(err) || isExecExit1(err) {
		return false, nil
	}
	return false, fmt.Errorf("dpkg --compare-versions failed: %w", err)
}

// checkDepends returns an error that names the first dependency of the set that is not met.
func (d Dpkg) checkDepends(ctx context.Context, paths []string) error {
	type member struct{ name, version string }
	var set []member
	for _, p := range paths {
		out, err := d.R.Run(ctx, []string{"/usr/bin/dpkg-deb", "--show", "--showformat=${Package} ${Version}\\n", p})
		if err != nil {
			return fmt.Errorf("dpkg-deb failed: %w", err)
		}
		f := strings.Fields(string(out))
		if len(f) != 2 || !debDepName.MatchString(f[0]) || !debDepVersion.MatchString(f[1]) {
			return errors.New("a package of the set cannot be described")
		}
		set = append(set, member{f[0], f[1]})
	}
	for _, p := range paths {
		out, err := d.R.Run(ctx, []string{"/usr/bin/dpkg-deb", "--field", p, "Depends", "Pre-Depends"})
		if err != nil {
			return fmt.Errorf("dpkg-deb failed: %w", err)
		}
		fl := fieldsOf(string(out))
		for _, field := range []string{"Pre-Depends", "Depends"} {
			clauses, err := parseDepends(fl[field])
			if err != nil {
				return err
			}
			for _, alts := range clauses {
				ok, err := d.clauseHolds(ctx, alts, func(a depAlt) (string, bool) {
					for _, m := range set {
						if m.name == a.name {
							return m.version, true
						}
					}
					return "", false
				})
				if err != nil {
					return err
				}
				if !ok {
					var names []string
					for _, a := range alts {
						names = append(names, a.name)
					}
					return fmt.Errorf("%s of %s is not met: %s", field, cleanLine(filepathBase(p)), strings.Join(names, " | "))
				}
			}
		}
	}
	return nil
}

func filepathBase(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// clauseHolds reports whether one alternative of the clause is satisfied by the set or by an installed package.
func (d Dpkg) clauseHolds(ctx context.Context, alts []depAlt, inSet func(depAlt) (string, bool)) (bool, error) {
	for _, a := range alts {
		if have, ok := inSet(a); ok {
			if a.op == "" {
				return true, nil
			}
			held, err := d.versionHolds(ctx, have, a.op, a.version)
			if err != nil {
				return false, err
			}
			if held {
				return true, nil
			}
			continue
		}
		out, err := d.R.Run(ctx, []string{"/usr/bin/dpkg-query", "--show", "--showformat=${Architecture} ${Status} ${Version}\n", a.name})
		if err != nil {
			if isExit1(err) || isExecExit1(err) {
				continue // not installed by this name
			}
			return false, fmt.Errorf("dpkg-query failed: %w", err)
		}
		// a library of Multi-Arch: same prints one line for each architecture that is installed (review P3): each line is judged by itself; a line of the
		// architecture of the package or of "all" (or of any architecture when the dependency says ":any") may satisfy the dependency
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			f := strings.Fields(line)
			if len(f) != 5 || strings.Join(f[1:4], " ") != "install ok installed" {
				continue // not completely installed, or not a line of ours
			}
			if f[0] != "amd64" && f[0] != "all" && a.arch != "any" {
				continue // another architecture
			}
			if a.op == "" {
				return true, nil
			}
			held, err := d.versionHolds(ctx, f[4], a.op, a.version)
			if err != nil {
				return false, err
			}
			if held {
				return true, nil
			}
		}
	}
	return false, nil
}
