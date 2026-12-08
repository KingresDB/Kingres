// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package standin is a stand-in for dpkg and rpm, for the cluster tests of the upgrade (phase 19, design cluster-upgrade-phase19-cluster-tests.md, "Decided"). It is a
// upgrade.Runner: the helper asks it the commands that it would ask the real package manager, with the same arguments and the same answers in the same formats, and it
// keeps what is "installed" in a file, records every call, and fails on demand. The real dpkg and rpm are tested by the container tests (H1) only.
//
// The state file is JSON: {"installed":[{"name":"kingres","version":"0.2.0+pg18-1"}],"system":[...],"depends":{"<package file>":"Depends: libx (>= 1)"}}. The version of a
// deb is what dpkg prints (X.Y.Z+pgNN-REVISION); for an rpm version and release are separate fields. The fail file is a JSON list of rules, read again at every call so that
// a test changes it between two requests: {"match":"--install","mode":"fail","times":1,"output":"..."}; match is a substring of the command line (not, when given, one that it must not contain), times 0 means every time,
// and the modes are "fail" (exit status 1, nothing changes), "half" (an install unpacks the packages, leaves them "install ok unpacked", and fails) and "slow" (the call waits
// for the milliseconds of "delay_ms" and then goes on).
package standin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/upgrade"
)

// Installed is one installed package.
type Installed struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// Release is the release field of an rpm ("1.el9"); empty for a deb.
	Release string `json:"release,omitempty"`
	// Status is the status that dpkg prints ("install ok installed" when empty).
	Status string `json:"status,omitempty"`
}

// System is a package that is not ours, for the dependency checks of a deb.
type System struct {
	Name    string `json:"name"`
	Arch    string `json:"arch"`
	Version string `json:"version"`
}

// State is the file of the stand-in.
type State struct {
	Installed []Installed       `json:"installed"`
	System    []System          `json:"system,omitempty"`
	Depends   map[string]string `json:"depends,omitempty"`
}

// Rule makes a call fail, half-complete or slow.
type Rule struct {
	Match string `json:"match"`
	// Not is a substring that the command line must not contain (a rule for an install and not for its dry run: "--install" with Not "--dry-run").
	Not     string `json:"not,omitempty"`
	Mode    string `json:"mode"`
	Times   int    `json:"times,omitempty"`
	Output  string `json:"output,omitempty"`
	DelayMS int    `json:"delay_ms,omitempty"`
}

// Runner is the stand-in. Manager is "dpkg" or "rpm".
type Runner struct {
	Manager string
	// StateFile, CallsFile and FailFile are paths; the last two may be empty.
	StateFile, CallsFile, FailFile string
	mu                             sync.Mutex
}

var _ upgrade.Runner = (*Runner)(nil)

// ExitError is what a program that ends with a status gives.
type ExitError struct {
	Code int
	Out  string
}

func (e *ExitError) Error() string   { return fmt.Sprintf("exit status %d", e.Code) }
func (e *ExitError) ExitStatus() int { return e.Code }

func (r *Runner) load() (State, error) {
	var s State
	b, err := os.ReadFile(r.StateFile)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

func (r *Runner) save(s State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.StateFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, r.StateFile)
}

func (r *Runner) record(argv []string) {
	if r.CallsFile == "" {
		return
	}
	f, err := os.OpenFile(r.CallsFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(argv)
	_, _ = f.Write(append(b, '\n'))
}

// rule returns the rule that applies to the command line and uses one of its times.
func (r *Runner) rule(line string) (Rule, bool) {
	if r.FailFile == "" {
		return Rule{}, false
	}
	b, err := os.ReadFile(r.FailFile)
	if err != nil {
		return Rule{}, false
	}
	var rules []Rule
	if json.Unmarshal(b, &rules) != nil {
		return Rule{}, false
	}
	for i, ru := range rules {
		if ru.Match == "" || !strings.Contains(line, ru.Match) || (ru.Not != "" && strings.Contains(line, ru.Not)) {
			continue
		}
		if ru.Times > 0 {
			rules[i].Times--
			if rules[i].Times == 0 {
				rules[i].Match = "\x00used" // a rule that has had its times matches nothing any more
			}
			nb, _ := json.Marshal(rules)
			_ = os.WriteFile(r.FailFile, nb, 0o600)
		}
		return ru, true
	}
	return Rule{}, false
}

// Run implements upgrade.Runner.
func (r *Runner) Run(ctx context.Context, argv []string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.record(argv)
	if len(argv) == 0 {
		return nil, errors.New("no command")
	}
	line := strings.Join(argv, " ")
	ru, ruled := r.rule(line)
	if ruled && ru.Mode == "slow" {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(ru.DelayMS) * time.Millisecond):
		}
		ruled = false
	}
	if ruled && ru.Mode == "fail" {
		return []byte(ru.Output), &ExitError{Code: 1, Out: ru.Output}
	}
	st, err := r.load()
	if err != nil {
		return nil, err
	}
	half := ruled && ru.Mode == "half"
	switch filepath.Base(argv[0]) {
	case "dpkg-query":
		return r.dpkgQuery(st, argv)
	case "dpkg-deb":
		return r.dpkgDeb(st, argv)
	case "dpkg":
		return r.dpkg(st, argv, half, ru.Output)
	case "rpm":
		return r.rpm(st, argv, half, ru.Output)
	}
	return nil, &ExitError{Code: 127, Out: "not found"}
}

func (r *Runner) dpkgQuery(st State, argv []string) ([]byte, error) {
	name := argv[len(argv)-1]
	var b strings.Builder
	if name == "kingres*" {
		list := append([]Installed(nil), st.Installed...)
		sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
		for _, p := range list {
			s := p.Status
			if s == "" {
				s = "install ok installed"
			}
			fmt.Fprintf(&b, "%s\t%s\t%s\n", p.Name, s, p.Version)
		}
		if b.Len() == 0 {
			return []byte("dpkg-query: no packages found matching kingres*\n"), &ExitError{Code: 1}
		}
		return []byte(b.String()), nil
	}
	for _, s := range st.System {
		if s.Name == name {
			fmt.Fprintf(&b, "%s install ok installed %s\n", s.Arch, s.Version)
		}
	}
	for _, p := range st.Installed {
		if p.Name == name {
			fmt.Fprintf(&b, "amd64 install ok installed %s\n", p.Version)
		}
	}
	if b.Len() == 0 {
		return nil, &ExitError{Code: 1}
	}
	return []byte(b.String()), nil
}

func debVersion(p upgrade.Pkg) string {
	return fmt.Sprintf("%s+pg%d-%d%s", p.Version, p.Major, p.Revision, p.Dist)
}

func (r *Runner) dpkgDeb(st State, argv []string) ([]byte, error) {
	if len(argv) < 3 {
		return nil, &ExitError{Code: 2}
	}
	if argv[1] == "--field" {
		return []byte(st.Depends[filepath.Base(argv[2])]), nil
	}
	path := argv[len(argv)-1]
	p, err := upgrade.ParseDebName(filepath.Base(path))
	if err != nil {
		return []byte("dpkg-deb: error: not a Debian package\n"), &ExitError{Code: 2}
	}
	if strings.Contains(strings.Join(argv, " "), "Architecture") {
		return []byte(p.Name + " " + debVersion(p) + " amd64\n"), nil
	}
	return []byte(p.Name + " " + debVersion(p) + "\n"), nil
}

// numbers splits a version into the numbers that it holds, which is enough to order the versions of the tests.
func numbers(v string) []int {
	var out []int
	n, in := 0, false
	for _, c := range v {
		if c >= '0' && c <= '9' {
			n, in = n*10+int(c-'0'), true
			continue
		}
		if in {
			out = append(out, n)
		}
		n, in = 0, false
	}
	if in {
		out = append(out, n)
	}
	return out
}

func compare(a, b string) int {
	x, y := numbers(a), numbers(b)
	for i := 0; i < len(x) || i < len(y); i++ {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		if p != q {
			if p < q {
				return -1
			}
			return 1
		}
	}
	return 0
}

func (r *Runner) dpkg(st State, argv []string, half bool, out string) ([]byte, error) {
	if len(argv) >= 5 && argv[1] == "--compare-versions" {
		c := compare(argv[2], argv[4])
		ok := map[string]bool{"lt": c < 0, "le": c <= 0, "eq": c == 0, "ge": c >= 0, "gt": c > 0}[argv[3]]
		if ok {
			return nil, nil
		}
		return nil, &ExitError{Code: 1}
	}
	if len(argv) < 2 || argv[1] != "--install" {
		return nil, &ExitError{Code: 2}
	}
	dry := false
	var paths []string
	for _, a := range argv[2:] {
		switch {
		case a == "--dry-run":
			dry = true
		case strings.HasPrefix(a, "--"):
		default:
			paths = append(paths, a)
		}
	}
	var pkgs []upgrade.Pkg
	for _, p := range paths {
		pkg, err := upgrade.ParseDebName(filepath.Base(p))
		if err != nil {
			return []byte("dpkg: error: not a Debian package\n"), &ExitError{Code: 2}
		}
		pkgs = append(pkgs, pkg)
	}
	for _, pkg := range pkgs {
		for _, in := range st.Installed {
			if in.Name == pkg.Name && compare(in.Version, debVersion(pkg)) > 0 {
				return []byte("dpkg: error: downgrading " + pkg.Name + " is refused\n"), &ExitError{Code: 2}
			}
		}
	}
	if dry {
		return []byte("(dry run)\n"), nil
	}
	for _, pkg := range pkgs {
		status := ""
		if half {
			status = "install ok unpacked"
		}
		st = put(st, Installed{Name: pkg.Name, Version: debVersion(pkg), Status: status})
	}
	if err := r.save(st); err != nil {
		return nil, err
	}
	if half {
		return []byte(out), &ExitError{Code: 1, Out: out}
	}
	return []byte("installed\n"), nil
}

func put(st State, p Installed) State {
	for i := range st.Installed {
		if st.Installed[i].Name == p.Name {
			st.Installed[i] = p
			return st
		}
	}
	st.Installed = append(st.Installed, p)
	return st
}

func (r *Runner) rpm(st State, argv []string, half bool, out string) ([]byte, error) {
	if len(argv) < 2 {
		return nil, &ExitError{Code: 2}
	}
	has := func(s string) bool {
		for _, a := range argv {
			if a == s {
				return true
			}
		}
		return false
	}
	switch {
	case has("--query") && has("--all"):
		var b strings.Builder
		list := append([]Installed(nil), st.Installed...)
		sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
		for _, p := range list {
			fmt.Fprintf(&b, "%s %s %s\n", p.Name, p.Version, p.Release)
		}
		return []byte(b.String()), nil
	case has("--query") && has("--package"):
		p, err := upgrade.ParseRPMName(filepath.Base(argv[len(argv)-1]))
		if err != nil {
			return []byte("error: not an rpm package\n"), &ExitError{Code: 1}
		}
		return []byte(fmt.Sprintf("%s %s %d%s x86_64\n", p.Name, p.Version, p.Revision, p.Dist)), nil
	case has("--upgrade"):
		test := has("--test")
		var pkgs []upgrade.Pkg
		for _, a := range argv[2:] {
			if strings.HasPrefix(a, "--") {
				continue
			}
			p, err := upgrade.ParseRPMName(filepath.Base(a))
			if err != nil {
				return []byte("error: not an rpm package\n"), &ExitError{Code: 1}
			}
			pkgs = append(pkgs, p)
		}
		for _, p := range pkgs {
			for _, in := range st.Installed {
				if in.Name == p.Name && compare(in.Version+"."+in.Release, fmt.Sprintf("%s.%d", p.Version, p.Revision)) > 0 {
					return []byte("error: package " + p.Name + " is newer than the one to install\n"), &ExitError{Code: 1}
				}
			}
		}
		if test {
			return nil, nil
		}
		for _, p := range pkgs {
			status := ""
			if half {
				status = "unpacked"
			}
			st = put(st, Installed{Name: p.Name, Version: p.Version.String(), Release: fmt.Sprintf("%d%s", p.Revision, strings.TrimPrefix(p.Dist, "")), Status: status})
		}
		if half {
			// an rpm transaction that stopped in the middle leaves two versions of a package: the old and the new; the stand-in leaves the new one only and fails
			_ = r.save(st)
			return []byte(out), &ExitError{Code: 1, Out: out}
		}
		if err := r.save(st); err != nil {
			return nil, err
		}
		return nil, nil
	}
	return nil, &ExitError{Code: 2}
}
