// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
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

// Manager is a package manager as the helper uses it.
type Manager interface {
	// Kind is "dpkg" or "rpm".
	Kind() string
	// ParseFileName reads the name of a package file of this kind.
	ParseFileName(name string) (Pkg, error)
	// Installed returns the installed KingresDB package, or ErrNotInstalled.
	Installed(ctx context.Context) (Pkg, error)
	// Describe reads the package's own idea of its name and version from a file the helper made and checked.
	Describe(ctx context.Context, path string) (Pkg, error)
	// Install installs the file at path (the only action that changes the system) and returns the program's output.
	Install(ctx context.Context, path string) ([]byte, error)
}

// ErrNotInstalled says that no KingresDB package is installed: a first installation is not the helper's job.
var ErrNotInstalled = errors.New("no KingresDB package is installed")

// Dpkg is the Debian package manager.
type Dpkg struct{ R Runner }

// Kind implements Manager.
func (Dpkg) Kind() string { return "dpkg" }

// ParseFileName implements Manager.
func (Dpkg) ParseFileName(name string) (Pkg, error) { return ParseDebName(name) }

// Installed implements Manager: dpkg-query for the package "kingres" in the state "install ok installed".
func (d Dpkg) Installed(ctx context.Context) (Pkg, error) {
	out, err := d.R.Run(ctx, []string{"/usr/bin/dpkg-query", "--show", "--showformat=${Status}\\t${Version}\\n", "kingres"})
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return Pkg{}, ErrNotInstalled // dpkg-query: no packages found matching kingres
		}
		if isExit1(err) {
			return Pkg{}, ErrNotInstalled
		}
		return Pkg{}, fmt.Errorf("dpkg-query failed: %w", err)
	}
	status, version, ok := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\t")
	if !ok || strings.Contains(version, "\n") {
		return Pkg{}, errors.New("dpkg-query gave an answer that is not understood")
	}
	if status != "install ok installed" {
		return Pkg{}, fmt.Errorf("%w (the state of the package is %q)", ErrNotInstalled, cleanLine(status))
	}
	return ParseDebInstalled(version)
}

// Describe implements Manager: dpkg-deb --show of the file.
func (d Dpkg) Describe(ctx context.Context, path string) (Pkg, error) {
	out, err := d.R.Run(ctx, []string{"/usr/bin/dpkg-deb", "--show", "--showformat=${Package} ${Version} ${Architecture}\\n", path})
	if err != nil {
		return Pkg{}, fmt.Errorf("dpkg-deb failed: %w", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 3 || f[0] != "kingres" || f[2] != "amd64" {
		return Pkg{}, errors.New("the package is not the package kingres for amd64")
	}
	return ParseDebInstalled(f[1])
}

// Install implements Manager. The arguments are these and no others: conffiles that the operator changed are kept, a package that is older than the
// installed one is refused by dpkg itself (as it is by the helper first), and nothing is fetched (dpkg has no network).
func (d Dpkg) Install(ctx context.Context, path string) ([]byte, error) {
	return d.R.Run(ctx, []string{"/usr/bin/dpkg", "--install", "--force-confdef", "--force-confold", "--refuse-downgrade", path})
}

// RPM is the package manager of the RHEL family and Fedora.
type RPM struct{ R Runner }

// Kind implements Manager.
func (RPM) Kind() string { return "rpm" }

// ParseFileName implements Manager.
func (RPM) ParseFileName(name string) (Pkg, error) { return ParseRPMName(name) }

// Installed implements Manager: the one package of kingres-pg18 and kingres-pg19 that is installed.
func (r RPM) Installed(ctx context.Context) (Pkg, error) {
	out, err := r.R.Run(ctx, []string{"/usr/bin/rpm", "--query", "--all", "--queryformat", "%{NAME} %{VERSION} %{RELEASE}\\n", "kingres-pg18", "kingres-pg19"})
	if err != nil {
		return Pkg{}, fmt.Errorf("rpm failed: %w", err)
	}
	var found []Pkg
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 3 {
			return Pkg{}, errors.New("rpm gave an answer that is not understood")
		}
		p, err := ParseRPMInstalled(f[0], f[1], f[2])
		if err != nil {
			return Pkg{}, err
		}
		found = append(found, p)
	}
	switch len(found) {
	case 0:
		return Pkg{}, ErrNotInstalled
	case 1:
		return found[0], nil
	}
	return Pkg{}, errors.New("two KingresDB packages are installed")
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

// Install implements Manager: rpm --upgrade, which refuses an older package by itself, resolves dependencies against the installed packages only and
// fetches nothing.
func (r RPM) Install(ctx context.Context, path string) ([]byte, error) {
	return r.R.Run(ctx, []string{"/usr/bin/rpm", "--upgrade", path})
}

// isExit1 recognises status 1 of a program for a Runner that is not ExecRunner (a test double returns ExitStatus).
func isExit1(err error) bool {
	var s interface{ ExitStatus() int }
	return errors.As(err, &s) && s.ExitStatus() == 1
}
