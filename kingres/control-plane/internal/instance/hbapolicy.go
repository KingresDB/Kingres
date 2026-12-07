// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// HookLibrary is the preload library that gives the bind password to the server at login (release 0.3.1, contrib/kingres_ldap_password).
const HookLibrary = "kingres_ldap_password"

// hookReady says whether the installation has the library of the hook, so that a reference is never sent to a directory as if it were a password.
func (m *Manager) hookReady() bool {
	if m.hookLibrary != nil { // a test says whether the installation has the library
		return m.hookLibrary()
	}
	return m.libraryExistsStrict(HookLibrary)
}

// withHookReady makes a resolver refuse every reference while the library of the hook is not available on this server (the check is made once, at the first
// reference of a render).
func withHookReady(res SecretResolver, ready func() bool) SecretResolver {
	if res == nil || ready == nil {
		return res
	}
	var done, ok bool
	return func(ref string) (string, string, error) {
		if !done {
			done, ok = true, ready()
		}
		if !ok {
			return "", "", errSecretUnavailable
		}
		return res(ref)
	}
}

var bindPasswordRE = regexp.MustCompile(`(?i)ldapbindpasswd\s*=\s*(?:"([^"]*)"|(\S+))`)

// bindPasswordValues returns the value of every ldapbindpasswd option of a text.
func bindPasswordValues(text string) []string {
	var out []string
	for _, m := range bindPasswordRE.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1]+m[2])
	}
	return out
}

// checkBindPasswords fails when a file carries an ldapbindpasswd that is not a reference of the hook library, or any while the gate is closed.
func checkBindPasswords(text string) error {
	n := strings.Count(strings.ToLower(text), "ldapbindpasswd")
	if n == 0 {
		return nil
	}
	if !secretstore.StoredPasswordAvailable() {
		return errors.New("the stored LDAP bind password is not available: ldapbindpasswd is never written")
	}
	vals := bindPasswordValues(text)
	if n != len(vals) {
		return errors.New("an ldapbindpasswd of the file could not be read as one value")
	}
	for _, v := range vals {
		if !secretstore.IsHookMarker(v) {
			return errors.New("ldapbindpasswd is written only as a reference of the library " + HookLibrary + ", never as a password")
		}
	}
	return nil
}

// SetRenderPolicy gives the manager what it needs to render the access rules of this server (phase 16, design 4.3a A.2 and A.9): res resolves a stored bind
// password from the ACTIVE slot of the store of this server, and ldapVerified says whether the LDAP client library verifies the certificate of the directory
// (a nil function counts as verified, a function that says false rejects every ldap rule). Every write of the rules, every start of an instance and the
// standby sync use it, so that the product never renders from another source.
func (m *Manager) SetRenderPolicy(res SecretResolver, ldapVerified func() bool) {
	m.secrets, m.ldapVerified = res, ldapVerified
}

// policy is the policy of this moment: the check of the TLS is made when the file is written, not cached here.
func (m *Manager) policy() RenderPolicy {
	p := RenderPolicy{Secrets: m.secrets, Real: true, HookReady: m.hookReady}
	if m.ldapVerified != nil && !m.ldapVerified() {
		p.LdapUnverified = true
	}
	return p
}

// PolicyRejectedRules returns the positions (from 0) of the rules that this server writes as reject because of its render policy: an ldap rule while the TLS of
// the directory is not verified, and a rule whose stored bind password is not usable here (design 4.3a A.2).
func (m *Manager) PolicyRejectedRules(rules []HBARule) []int {
	pol := m.policy()
	var out []int
	for i, r := range rules {
		if r.Method != "ldap" {
			continue
		}
		if pol.LdapUnverified {
			out = append(out, i)
			continue
		}
		if r.Options != nil && r.Options.BindPasswordRef != "" && pol.Secrets != nil {
			if _, err := renderRuleWith(r, false, withHookReady(pol.Secrets, pol.HookReady)); err == errSecretUnavailable { //nolint:errorlint // the sentinel is returned as it is
				out = append(out, i)
			}
		}
	}
	return out
}

// RejectLdapLines rewrites, in the text of a pg_hba.conf that kingresd rendered, every ldap rule into a reject rule with the same type, databases, users and
// address, and returns the text and how many rules it changed. It is the textual turn that needs no database (design 4.3a A.9 (a)): the restore is a render
// from the rules and the active slot.
func RejectLdapLines(text string) (string, int) {
	lines := strings.Split(text, "\n")
	changed := 0
	for i, ln := range lines {
		f := strings.Fields(ln)
		if len(f) < 5 || strings.HasPrefix(f[0], "#") || !strings.HasPrefix(f[0], "host") || f[4] != "ldap" {
			continue
		}
		lines[i] = f[0] + " " + f[1] + " " + f[2] + " " + f[3] + " reject # " + RejectTLSMarker
		changed++
	}
	return strings.Join(lines, "\n"), changed
}

// RejectLdap turns the ldap rules of the instance into reject rules in the file in force and in the copy that a held instance keeps of its real rules (the hold
// file itself has no ldap rules and is never written), and reloads nothing: the caller reloads. It reports how many rules it changed.
func (m *Manager) RejectLdap(id int) (int, error) {
	data, err := m.DataDir(id)
	if err != nil {
		return 0, err
	}
	defer hbaLock(data)()
	removeStaleHBATemps(data)
	total := 0
	for _, name := range []string{"pg_hba.conf", hbaBackupName} {
		p := filepath.Join(data, name)
		b, err := os.ReadFile(p) //nolint:gosec // fixed names below the manager root
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return total, err
		}
		text, n := RejectLdapLines(string(b))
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

// HasLdapReject reports whether the file in force of the instance has an ldap rule that was turned into a reject rule by the check of the TLS (the restore is
// needed when the check is verified again).
func (m *Manager) HasLdapReject(id int) bool {
	data, err := m.DataDir(id)
	if err != nil {
		return false
	}
	for _, name := range []string{"pg_hba.conf", hbaBackupName} {
		b, err := os.ReadFile(filepath.Join(data, name)) //nolint:gosec // fixed names below the manager root
		if err == nil && strings.Contains(string(b), RejectTLSMarker) {
			return true
		}
	}
	return false
}

// removeStaleHBATemps removes the temp files that a crash between a write and its rename leaves next to the files that can hold the password.
func removeStaleHBATemps(data string) {
	for _, n := range []string{"pg_hba.conf", hbaBackupName, "pg_ident.conf"} {
		p := filepath.Join(data, n)
		unlock := pathLock(p) // a writer that is between the creation of the temporary file and its rename keeps it
		_ = os.Remove(p + ".tmp")
		unlock()
	}
}

// syncDirOf fsyncs a directory (not possible on Windows, where kingresd does not run).
func syncDirOf(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir) //nolint:gosec // the directory of the file that was written
	if err != nil {
		return err
	}
	defer d.Close()
	_ = d.Sync() // some file systems cannot sync a directory; the file itself is synced
	return nil
}

// RejectBindPasswordLines rewrites, in the text of a pg_hba.conf, every rule that carries an ldapbindpasswd that is not a reference of the hook library into a
// reject rule with the same type, databases, users and address (every such rule while the gate of secretstore/gate.go is closed), and returns the text and how many
// rules it changed. No file may carry a clear bind password, whatever wrote it (a file left by a build that had the feature in 0.3.0 code, or one edited by hand):
// the start of the instance turns such a line into a reject and does not keep the password.
func RejectBindPasswordLines(text string) (string, int) {
	lines := strings.Split(text, "\n")
	changed := 0
	open := secretstore.StoredPasswordAvailable()
	for i, ln := range lines {
		f := strings.Fields(ln)
		if len(f) < 5 || strings.HasPrefix(f[0], "#") || !strings.HasPrefix(f[0], "host") || !strings.Contains(strings.ToLower(ln), "ldapbindpasswd") {
			continue
		}
		if vals := bindPasswordValues(ln); open && len(vals) == 1 && secretstore.IsHookMarker(vals[0]) && strings.Count(strings.ToLower(ln), "ldapbindpasswd") == 1 {
			continue
		}
		lines[i] = f[0] + " " + f[1] + " " + f[2] + " " + f[3] + " reject # " + RejectSecretMarker
		changed++
	}
	return strings.Join(lines, "\n"), changed
}

var ldapSecretDir atomic.Pointer[string]

// SetLdapSecretDir tells the renderer of the managed file where the secret store of this server is, so that kingres_ldap_password.store_dir is written (kingresd
// sets it once at its start, before any instance is rendered).
func SetLdapSecretDir(dir string) { ldapSecretDir.Store(&dir) }

// LdapSecretDir returns the directory of the secret store, empty when it was not set.
func LdapSecretDir() string {
	if p := ldapSecretDir.Load(); p != nil {
		return *p
	}
	return ""
}

var ldapSecretKeyFile atomic.Pointer[string]

// SetLdapSecretKeyFile tells the renderer of the managed file which key file the administrator provides for the secret store (the config key secrets-key-file of
// kingresd), so that kingres_ldap_password.key_file is written and the library reads the key from there instead of <store dir>/store.key (design 18 of
// credential-store-040.md). Empty means the default key file. kingresd sets it once at its start, before any instance is rendered.
func SetLdapSecretKeyFile(path string) { ldapSecretKeyFile.Store(&path) }

// LdapSecretKeyFile returns the key file of the external provider, empty when none is configured.
func LdapSecretKeyFile() string {
	if p := ldapSecretKeyFile.Load(); p != nil {
		return *p
	}
	return ""
}
