// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

// Runner runs one program with fixed arguments and returns what it wrote. It is the only way the helper starts a process, and the commands of Dpkg and RPM
// below are the only commands it is given: absolute program paths, no shell, no environment from the caller, no input.
type Runner interface {
	Run(ctx context.Context, argv []string) (output []byte, err error)
}

// MaxOutput is how much of a program's output is kept; the rest is dropped.
const MaxOutput = 64 << 10

// ExecRunner is the Runner of the production helper.
type ExecRunner struct{}

// fixedEnv is the whole environment of every program the helper starts.
var fixedEnv = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "LANG=C", "DEBIAN_FRONTEND=noninteractive", "TERM=dumb"}

type capped struct {
	buf bytes.Buffer
}

func (c *capped) Write(p []byte) (int, error) {
	if room := MaxOutput - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil // never an error: a full buffer must not stop the program
}

// Run implements Runner. The program's standard input is empty. The program is not killed when ctx ends after it started: a package manager that is
// stopped in the middle leaves the system worse than one that is slow, so ctx only stops a program that has not started.
func (ExecRunner) Run(ctx context.Context, argv []string) ([]byte, error) {
	if len(argv) == 0 || !strings.HasPrefix(argv[0], "/") {
		return nil, errors.New("the program path is not absolute")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- argv comes from Dpkg and RPM below, never from a request
	cmd.Env = fixedEnv
	var out capped
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.buf.Bytes(), err
}

// Inventory is the KingresDB packages that are installed: the main package and the optional packages (ADR 0046).
type Inventory struct {
	Main  Pkg
	Parts map[string]Pkg // by Part
}

// Text is the inventory in one line for answers and the audit log: the main package first, the parts in name order.
func (i Inventory) Text() string {
	if i.Main.Name == "" {
		return ""
	}
	s := pkgText(i.Main)
	var parts []string
	for p := range i.Parts {
		parts = append(parts, p)
	}
	sort.Strings(parts)
	for _, p := range parts {
		s += "; " + pkgText(i.Parts[p])
	}
	return s
}

// Manager is a package manager as the helper uses it.
type Manager interface {
	// Kind is "dpkg" or "rpm".
	Kind() string
	// ParseFileName reads the name of a package file of this kind.
	ParseFileName(name string) (Pkg, error)
	// Installed returns the installed KingresDB packages: ErrNotInstalled when the main package is not installed, ErrHalfInstalled when a package is in a
	// state that is not "installed" (unpacked, half configured, held, two versions at once), ErrUnknownInstalled for an installed package of the family
	// that this program does not know.
	Installed(ctx context.Context) (Inventory, error)
	// Describe reads the package's own idea of its name and version from a file the helper made and checked.
	Describe(ctx context.Context, path string) (Pkg, error)
	// Check is a dry run of Install that changes nothing and fails when the package manager would not install the files (an unmet dependency, a
	// conflict). It returns the program's output.
	Check(ctx context.Context, paths []string) ([]byte, error)
	// Install installs the files at paths in one transaction (the only action that changes the system) and returns the program's output.
	Install(ctx context.Context, paths []string) ([]byte, error)
}

// Errors of Installed.
var (
	// ErrNotInstalled says that no KingresDB main package is installed: a first installation is not the helper's job.
	ErrNotInstalled = errors.New("no KingresDB package is installed")
	// ErrHalfInstalled says that a KingresDB package is not in the state "installed": an install that stopped in the middle left it unpacked or half
	// configured, or two versions of one package are installed. The operator completes or undoes it with the system's own tools.
	ErrHalfInstalled = errors.New("a KingresDB package is not completely installed")
	// ErrUnknownInstalled says that a package of the family is installed that this program does not know how to upgrade.
	ErrUnknownInstalled = errors.New("an installed package of the KingresDB family is not one this program upgrades")
)

// Dpkg is the Debian package manager.
type Dpkg struct{ R Runner }

// Kind implements Manager.
func (Dpkg) Kind() string { return "dpkg" }

// ParseFileName implements Manager.
func (Dpkg) ParseFileName(name string) (Pkg, error) { return ParseDebName(name) }

// Installed implements Manager: dpkg-query for every package whose name starts with "kingres".
func (d Dpkg) Installed(ctx context.Context) (Inventory, error) {
	out, err := d.R.Run(ctx, []string{"/usr/bin/dpkg-query", "--show", "--showformat=${Package}\\t${Status}\\t${Version}\\n", "kingres*"})
	if err != nil && !isExit1(err) && !isExecExit1(err) {
		return Inventory{}, fmt.Errorf("dpkg-query failed: %w", err)
	}
	inv := Inventory{Parts: map[string]Pkg{}}
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "dpkg-query:") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			return Inventory{}, errors.New("dpkg-query gave an answer that is not understood")
		}
		name, status, version := f[0], f[1], f[2]
		// the status is "<want> <error flag> <state>"; only the state says whether files are on
		// disk, whatever is wanted: a package removed down to its configuration files, or one
		// dpkg only knows of (for example one named in the Breaks of the main package,
		// "unknown ok not-installed"), has none; an interrupted removal ("deinstall ok
		// half-installed", "purge reinstreq unpacked", ...) still has them and is refused below
		words := strings.Fields(status)
		switch {
		case len(words) == 3 && (words[2] == "not-installed" || words[2] == "config-files"):
			continue
		case status != "install ok installed":
			return Inventory{}, fmt.Errorf("%w: %s is in the state %q", ErrHalfInstalled, cleanLine(name), cleanLine(status))
		}
		p, err := ParseDebInstalled(name, version)
		if err != nil {
			if strings.HasPrefix(err.Error(), "the package ") {
				return Inventory{}, fmt.Errorf("%w: %s", ErrUnknownInstalled, cleanLine(name))
			}
			return Inventory{}, err
		}
		if err := inv.add(p); err != nil {
			return Inventory{}, err
		}
	}
	return inv.finish()
}

func (i *Inventory) add(p Pkg) error {
	if p.Part == "" {
		if i.Main.Name != "" {
			return fmt.Errorf("%w: %s is installed twice", ErrHalfInstalled, p.Name)
		}
		i.Main = p
		return nil
	}
	if _, dup := i.Parts[p.Part]; dup {
		return fmt.Errorf("%w: %s is installed twice", ErrHalfInstalled, p.Name)
	}
	i.Parts[p.Part] = p
	return nil
}

func (i Inventory) finish() (Inventory, error) {
	if i.Main.Name == "" {
		return Inventory{}, ErrNotInstalled
	}
	for _, p := range i.Parts {
		if p.Major != i.Main.Major {
			return Inventory{}, fmt.Errorf("%w: %s is of another PostgreSQL major than the main package", ErrHalfInstalled, p.Name)
		}
	}
	return i, nil
}

// Describe implements Manager: dpkg-deb --show of the file.
func (d Dpkg) Describe(ctx context.Context, path string) (Pkg, error) {
	out, err := d.R.Run(ctx, []string{"/usr/bin/dpkg-deb", "--show", "--showformat=${Package} ${Version} ${Architecture}\\n", path})
	if err != nil {
		return Pkg{}, fmt.Errorf("dpkg-deb failed: %w", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 3 || f[2] != "amd64" {
		return Pkg{}, errors.New("the package is not a KingresDB package for amd64")
	}
	return ParseDebInstalled(f[0], f[1])
}

func dpkgInstallArgs(extra string, paths []string) []string {
	a := []string{"/usr/bin/dpkg", "--install"}
	if extra != "" {
		a = append(a, extra)
	}
	a = append(a, "--force-confdef", "--force-confold", "--refuse-downgrade")
	return append(a, paths...)
}

// Check implements Manager. dpkg unpacks before it checks Depends, so a dependency that is not met must be found before the install, or the files are replaced
// and the package is left unconfigured (review M1). The helper reads Depends and Pre-Depends itself (checkDepends, deps.go); the same command as Install
// with --dry-run is the second line. [Needs verification in the container test, a gate of increment H1: a package with a missing dependency is refused here
// and nothing changes; and whether the dry run alone reports it.]
func (d Dpkg) Check(ctx context.Context, paths []string) ([]byte, error) {
	if err := d.checkDepends(ctx, paths); err != nil {
		return []byte(err.Error()), err
	}
	out, err := d.R.Run(ctx, dpkgInstallArgs("--dry-run", paths))
	if err == nil && (bytes.Contains(out, []byte("dependency problems")) || bytes.Contains(out, []byte("depends on"))) {
		err = errors.New("dpkg reports a dependency problem")
	}
	return out, err
}

// Install implements Manager. The arguments are these and no others: conffiles that the operator changed are kept, a package that is older than the
// installed one is refused by dpkg itself (as it is by the helper first), the files are one transaction, and nothing is fetched (dpkg has no network)
// and nothing is removed (dpkg removes a package only for a Conflicts that this command does not allow it to resolve).
func (d Dpkg) Install(ctx context.Context, paths []string) ([]byte, error) {
	return d.R.Run(ctx, dpkgInstallArgs("", paths))
}

// RPM is the package manager of the RHEL family and Fedora.
type RPM struct{ R Runner }

// Kind implements Manager.
func (RPM) Kind() string { return "rpm" }

// ParseFileName implements Manager.
func (RPM) ParseFileName(name string) (Pkg, error) { return ParseRPMName(name) }

// Installed implements Manager: every package whose name starts with "kingres".
func (r RPM) Installed(ctx context.Context) (Inventory, error) {
	out, err := r.R.Run(ctx, []string{"/usr/bin/rpm", "--query", "--all", "--queryformat", "%{NAME} %{VERSION} %{RELEASE}\\n", "kingres*"})
	if err != nil {
		return Inventory{}, fmt.Errorf("rpm failed: %w", err)
	}
	inv := Inventory{Parts: map[string]Pkg{}}
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			return Inventory{}, errors.New("rpm gave an answer that is not understood")
		}
		p, err := ParseRPMInstalled(f[0], f[1], f[2])
		if err != nil {
			if strings.HasPrefix(err.Error(), "the package ") {
				return Inventory{}, fmt.Errorf("%w: %s", ErrUnknownInstalled, cleanLine(f[0]))
			}
			return Inventory{}, err
		}
		if err := inv.add(p); err != nil {
			return Inventory{}, err
		}
	}
	return inv.finish()
}

// Describe implements Manager: rpm --query --package of the file.
func (r RPM) Describe(ctx context.Context, path string) (Pkg, error) {
	out, err := r.R.Run(ctx, []string{"/usr/bin/rpm", "--query", "--package", "--queryformat", "%{NAME} %{VERSION} %{RELEASE} %{ARCH}\\n", path})
	if err != nil {
		return Pkg{}, fmt.Errorf("rpm failed: %w", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 4 || f[3] != "x86_64" {
		return Pkg{}, errors.New("the package is not a KingresDB package for x86_64")
	}
	return ParseRPMInstalled(f[0], f[1], f[2])
}

// Check implements Manager: rpm --upgrade --test checks the dependencies and the conflicts of the whole set and changes nothing.
func (r RPM) Check(ctx context.Context, paths []string) ([]byte, error) {
	return r.R.Run(ctx, append([]string{"/usr/bin/rpm", "--upgrade", "--test"}, paths...))
}

// Install implements Manager: rpm --upgrade of the files in one transaction. It refuses an older package by itself, resolves dependencies against the
// installed packages only, fetches nothing and erases only the old version of each package it upgrades (and what a package declares as obsoleted;
// the helper reads the installed packages again afterwards and refuses the result if it is not exactly the set, review ADR 0046).
func (r RPM) Install(ctx context.Context, paths []string) ([]byte, error) {
	return r.R.Run(ctx, append([]string{"/usr/bin/rpm", "--upgrade"}, paths...))
}

// isExit1 recognises status 1 of a program for a Runner that is not ExecRunner (a test double returns ExitStatus).
func isExit1(err error) bool {
	var s interface{ ExitStatus() int }
	return errors.As(err, &s) && s.ExitStatus() == 1
}

// isExecExit1 recognises status 1 of a program that ExecRunner ran.
func isExecExit1(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == 1
}
