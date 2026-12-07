// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// BuildOptionsFile is the file of the installation (below its share directory) that records the options the packages were built with (phase 16,
// section 1.1: one key=value line for each of gssapi, ldap, pam, plpython, plperl and llvm, written by the build).
const BuildOptionsFile = "BUILD-OPTIONS"

// PamService is the PAM service name of every rule with the method pam. The package ships /etc/pam.d/kingres; PostgreSQL's own default would be another
// file, so the renderer always writes it.
const PamService = "kingres"

// BuildOptions is what an installation of PostgreSQL has. The zero value has none of it, which is the answer for a missing or unreadable file (a hand
// built or repackaged install): the safe one, because a rule whose method the build lacks is written as reject.
type BuildOptions struct {
	GSSAPI, LDAP, PAM     bool
	PLPython, PLPerl, JIT bool
}

// ParseBuildOptions reads the text of the file: lines key=value, # for a comment. The keys are the names of the meson options (llvm is the JIT option);
// a value of enabled, true, on, yes or 1 switches the option on and anything else leaves it off. A line that is not key=value is ignored.
func ParseBuildOptions(text string) BuildOptions {
	var b BuildOptions
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		on := false
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "enabled", "true", "on", "yes", "1":
			on = true
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "gssapi":
			b.GSSAPI = on
		case "ldap":
			b.LDAP = on
		case "pam":
			b.PAM = on
		case "plpython":
			b.PLPython = on
		case "plperl":
			b.PLPerl = on
		case "llvm", "jit":
			b.JIT = on
		}
	}
	return b
}

// ReadBuildOptions reads the file of the installation whose binary directory is binDir (the installation is its parent, as for share/BUILD-INFO). A
// missing or unreadable file gives the zero value.
func ReadBuildOptions(binDir string) BuildOptions {
	if binDir == "" {
		return BuildOptions{}
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Clean(binDir)), "share", BuildOptionsFile)) //nolint:gosec // a fixed name below the installation
	if err != nil {
		return BuildOptions{}
	}
	return ParseBuildOptions(string(b))
}

// BuildOptions returns the options of the installation this manager starts instances from.
func (m *Manager) BuildOptions() BuildOptions {
	if m.buildOptions != nil {
		return m.buildOptions()
	}
	return ReadBuildOptions(m.bin)
}

// SetBuildOptionsHook replaces the reading of the file (tests only).
func (m *Manager) SetBuildOptionsHook(f func() BuildOptions) { m.buildOptions = f }

// HasMethod reports whether the build has the authentication method. The methods that need no library (scram-sha-256, cert, reject, peer) are always
// there.
func (b BuildOptions) HasMethod(method string) bool {
	switch method {
	case "gss":
		return b.GSSAPI
	case "ldap":
		return b.LDAP
	case "pam":
		return b.PAM
	}
	return true
}

// ExternalMethod reports whether the method needs a library of the build (gss, ldap, pam).
func ExternalMethod(method string) bool {
	return method == "gss" || method == "ldap" || method == "pam"
}

// FilterHBAForBuild rewrites, in the text of a pg_hba.conf that kingresd rendered, every rule whose method the build lacks into a reject rule with the
// same type, databases, users and address, and returns the text and how many rules it changed.
// The server does not start with a line of a method that it lacks (hba.c), and a rule that is simply dropped would let a later, weaker rule admit the
// users, so the line is kept and refuses. Comments and the lines of other types (local, the hold rules) are left as they are.
func FilterHBAForBuild(text string, caps BuildOptions) (string, int) {
	lines := strings.Split(text, "\n")
	changed := 0
	for i, ln := range lines {
		f := strings.Fields(ln)
		if len(f) < 5 || strings.HasPrefix(f[0], "#") || !strings.HasPrefix(f[0], "host") {
			continue
		}
		if ExternalMethod(f[4]) && !caps.HasMethod(f[4]) {
			lines[i] = rejectLine(f[0], f[1], f[2], f[3], f[4])
			changed++
		}
	}
	return strings.Join(lines, "\n"), changed
}

func rejectLine(typ, dbs, users, addr, method string) string {
	return typ + " " + dbs + " " + users + " " + addr + " reject # kingresd: the method " + method + " is not in this build"
}

// refilterHBA makes the access rules of the instance fit the build it starts with (phase 16, section 4.1: every start of an instance reads the file of
// the installation, so a package downgrade, or a reinstall of an older package, is covered at the next start). It rewrites pg_hba.conf, and the copy that
// a quiesced instance keeps of its real rules, only when a rule of a method that the build lacks is in them. It reports how many rules it changed.
func (m *Manager) refilterHBA(id int) (int, error) {
	data, err := m.DataDir(id)
	if err != nil {
		return 0, err
	}
	caps := m.BuildOptions()
	total := 0
	defer hbaLock(data)()
	removeStaleHBATemps(data) // a crash between a write and its rename must not leave a file with a password for a base backup to carry (design 4.3a A.5)
	for _, name := range []string{"pg_hba.conf", hbaBackupName} {
		p := filepath.Join(data, name)
		b, err := os.ReadFile(p) //nolint:gosec // fixed names below the manager root
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return total, err
		}
		text, n := FilterHBAForBuild(string(b), caps)
		if !secretstore.StoredPasswordAvailable() {
			// the stored bind password is held out of the release: a file that still carries one is turned into reject lines at the start (secretstore/gate.go)
			var k int
			text, k = RejectBindPasswordLines(text)
			n += k
		}
		if m.policy().LdapUnverified {
			// fail closed at every start: the file is read as it is (no database is needed) and the ldap rules refuse until the check is verified again
			var k int
			text, k = RejectLdapLines(text)
			n += k
		}
		if n == 0 {
			continue
		}
		if err := writeAtomic(p, []byte(text)); err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}
