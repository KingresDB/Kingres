// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The file never carries the password (release 0.3.1): only the reference of the library kingres_ldap_password, and so a password with any character is fine.
func TestPasswordsOfAnyShapeNeverReachTheFile(t *testing.T) {
	rules := []HBARule{searchBind("dirpw")}
	for _, pw := range []string{`a"b`, `a\b`, "a\nhost all all 0.0.0.0/0 trust", "pa55 word#", "p\x00q", "é-ü-ß"} {
		res := func(string) (string, string, error) { return canon(t, "dirpw"), pw, nil }
		out, err := RenderHBAForBuildSecrets(rules, true, NodeTrust{}, nil, res)
		if err != nil {
			t.Fatalf("%q: %v", pw, err)
		}
		if strings.Contains(out, pw) || strings.Contains(out, "trust") {
			t.Errorf("%q: the password is in the file:\n%s", pw, out)
		}
		want := `ldapbindpasswd="` + secretstore.HookMarker("dirpw", canon(t, "dirpw")) + `"`
		if !strings.Contains(out, want) || strings.Count(out, "ldapbindpasswd") != 1 {
			t.Errorf("%q: no reference in the file:\n%s", pw, out)
		}
	}
}

// A server whose installation lacks the library writes a reject line, not a reference that the directory would take for a password.
func TestMissingHookLibraryRendersReject(t *testing.T) {
	rules := []HBARule{searchBind("dirpw"), rule("hostssl", "scram-sha-256", nil)}
	res := func(string) (string, string, error) { return canon(t, "dirpw"), "pw", nil }
	asked := 0
	pol := RenderPolicy{Secrets: res, Real: true, HookReady: func() bool { asked++; return false }}
	out, err := RenderHBAForBuildPolicy(rules, true, NodeTrust{}, nil, pol)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "ldapbindpasswd") || strings.Contains(out, "kingres-ldap-ref") || !strings.Contains(out, "reject # "+RejectSecretMarker) {
		t.Fatalf("a reference without the library:\n%s", out)
	}
	pol.HookReady = func() bool { return true }
	out, err = RenderHBAForBuildPolicy(rules, true, NodeTrust{}, nil, pol)
	if err != nil || !strings.Contains(out, "kingres-ldap-ref:1:dirpw:") {
		t.Fatalf("%v\n%s", err, out)
	}
	if asked != 1 {
		t.Fatalf("the library was looked up %d times for one render", asked)
	}
}

// RejectBindPasswordLines keeps a reference and turns a clear password (an old file, a hand edit) into a reject; with the gate closed it turns both.
func TestClearBindPasswordLinesAreRejectedAtStart(t *testing.T) {
	marker := secretstore.HookMarker("dirpw", canon(t, "dirpw"))
	text := "hostssl all \"a\" 10.0.0.0/8 ldap ldapserver=\"h\" ldapbinddn=\"cn=x\" ldapbindpasswd=\"" + marker + "\"\n" +
		"hostssl all \"b\" 10.0.0.0/8 ldap ldapserver=\"h\" ldapbinddn=\"cn=x\" ldapbindpasswd=\"clear-secret\"\n" +
		"hostssl all \"c\" 10.0.0.0/8 ldap ldapserver=\"h\" ldapbinddn=\"cn=x\" ldapbindpasswd=\"" + marker + "\" ldapbindpasswd=\"x\"\n" +
		"host all all 10.0.0.0/8 scram-sha-256\n"
	got, n := RejectBindPasswordLines(text)
	if n != 2 || !strings.Contains(got, marker) || strings.Contains(got, "clear-secret") || strings.Count(got, "ldapbindpasswd") != 1 {
		t.Fatalf("%d\n%s", n, got)
	}
	restore := secretstore.SetStoredPasswordAvailable(false)
	defer restore()
	got, n = RejectBindPasswordLines(text)
	if n != 3 || strings.Contains(got, "ldapbindpasswd") {
		t.Fatalf("closed gate: %d\n%s", n, got)
	}
}

// The guard at the end of a render refuses a file that carries anything but a reference.
func TestCheckBindPasswords(t *testing.T) {
	marker := secretstore.HookMarker("dirpw", canon(t, "dirpw"))
	for text, ok := range map[string]bool{
		"host all all 1.2.3.4/32 scram-sha-256\n":                 true,
		`ldap ldapbindpasswd="` + marker + `"`:                    true,
		`ldap ldapbindpasswd="secret"`:                            false,
		`ldap ldapbindpasswd=secret`:                              false,
		`ldap LDAPBINDPASSWD="` + marker + `" ldapbindpasswd="x"`: false,
		`ldap ldapbindpasswd = "` + marker + `"`:                  true,
	} {
		if err := checkBindPasswords(text); (err == nil) != ok {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// The setting of the library is written with the list, and only when the library is in it.
func TestStoreDirIsWrittenWithTheLibrary(t *testing.T) {
	SetLdapSecretDir("/var/lib/kingres/secrets")
	defer SetLdapSecretDir("")
	got, err := RenderManaged(ManagedSettings{Port: 5432})
	if err != nil || !strings.Contains(got, "kingres_ldap_password.store_dir = '/var/lib/kingres/secrets'") {
		t.Fatalf("%v\n%s", err, got)
	}
	got, err = RenderManaged(ManagedSettings{Port: 5432, Preload: "kingres_shard,kingres_ledger"})
	if err != nil || strings.Contains(got, "store_dir") {
		t.Fatalf("a list without the library must not carry its setting: %v\n%s", err, got)
	}
}

// hookReady fails closed: an installation whose pg_config cannot be run is not one that has the library (libraryExists, for the optional libraries of the preload
// list, answers true then).
func TestHookReadyFailsClosedWhenPgConfigCannotRun(t *testing.T) {
	bin := fakeInstallation(t, true)
	m2, err := New(Options{Root: t.TempDir(), BinDir: bin})
	if err != nil {
		t.Fatal(err)
	}
	if !m2.hookReady() {
		t.Fatal("an installation with the library is not ready")
	}
	if err := os.WriteFile(filepath.Join(bin, "pg_config"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if m2.hookReady() {
		t.Fatal("pg_config fails and the library is taken for there")
	}
	if !m2.libraryExists(HookLibrary) {
		t.Fatal("the optional libraries of the preload list keep their old answer")
	}
}

// The key file that the administrator provides is written with the library's settings, only when it is set and only with the library in the list (design 18).
func TestKeyFileIsWrittenWithTheLibraryWhenSet(t *testing.T) {
	SetLdapSecretDir("/var/lib/kingres/secrets")
	defer SetLdapSecretDir("")
	got, err := RenderManaged(ManagedSettings{Port: 5432})
	if err != nil || strings.Contains(got, "key_file") {
		t.Fatalf("no key file is configured, so none is written: %v\n%s", err, got)
	}
	SetLdapSecretKeyFile("/run/credentials/kingresd/secrets.key")
	defer SetLdapSecretKeyFile("")
	got, err = RenderManaged(ManagedSettings{Port: 5432})
	if err != nil || !strings.Contains(got, "kingres_ldap_password.key_file = '/run/credentials/kingresd/secrets.key'") {
		t.Fatalf("%v\n%s", err, got)
	}
	got, err = RenderManaged(ManagedSettings{Port: 5432, Preload: "kingres_shard,kingres_ledger"})
	if err != nil || strings.Contains(got, "key_file") {
		t.Fatalf("a list without the library must not carry its setting: %v\n%s", err, got)
	}
	SetLdapSecretKeyFile("relative/key")
	if _, err = RenderManaged(ManagedSettings{Port: 5432}); err == nil {
		t.Fatal("a relative key file path must be refused")
	}
}
