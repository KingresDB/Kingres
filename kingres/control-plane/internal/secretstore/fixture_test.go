// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The fixtures of the library kingres_ldap_password (contrib/kingres_ldap_password/t/fixture): a store made by this package, so that the C code and the Go code
// are tested on the same bytes. KINGRES_WRITE_FIXTURE=<dir> makes them again (the key is random, so the files change together). The key is a test key and
// protects nothing.
const (
	fixtureDir      = "../../../../contrib/kingres_ldap_password/t/fixture"
	fixtureID       = "dirsvc"
	fixturePassword = `Zx9-"quote\back#hash+space é`
	fixtureOther    = "ot-her-Passw0rd"
	// the second secret of the same store: the root password of the test directory of t/002_ldap_login.pl (a plain word: slapd.conf carries it)
	fixtureLdapID       = "ldaproot"
	fixtureLdapPassword = "Sl4pd-r00t-pw"
)

func fixtureTuple(t *testing.T) Tuple {
	return Tuple{SecretID: fixtureID, Servers: []string{"ldap1.example.org", "ldap2.example.org"}, Scheme: "ldaps", Port: 636, BindDN: "cn=svc,dc=example,dc=org", BaseDN: "ou=people,dc=example,dc=org"}
}

func TestWriteHookFixture(t *testing.T) {
	out := os.Getenv("KINGRES_WRITE_FIXTURE")
	if out == "" {
		t.Skip("KINGRES_WRITE_FIXTURE is not set")
	}
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stage(fixtureTuple(t), 7, NewPassword(fixturePassword)); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote(fixtureID, 7); err != nil {
		t.Fatal(err)
	}
	lt := Tuple{SecretID: fixtureLdapID, Servers: []string{"localhost"}, Scheme: "ldap", Port: 389, StartTLS: true, BindDN: "cn=Manager,dc=example,dc=net", BaseDN: "dc=example,dc=net"}
	if err := s.Stage(lt, 1, NewPassword(fixtureLdapPassword)); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote(fixtureLdapID, 1); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "marker-ldaproot.txt"), []byte(HookMarker(fixtureLdapID, mustCanon(t, lt))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// a second store with its own key: the "wrong key" of the tests
	dir2 := t.TempDir()
	s2, _ := Open(dir2)
	if err := s2.Stage(Tuple{SecretID: "other", Servers: []string{"ldap.example.org"}, BindDN: "cn=x", BaseDN: ""}, 1, NewPassword(fixtureOther)); err != nil {
		t.Fatal(err)
	}
	if err := s2.Promote("other", 1); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "marker.txt"), []byte(HookMarker(fixtureID, mustCanon(t, fixtureTuple(t)))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for src, dst := range map[string]string{
		filepath.Join(dir, "store.key"):                    "store.key",
		filepath.Join(dir, fixtureID+".active.sealed"):     fixtureID + ".active.sealed",
		filepath.Join(dir, fixtureLdapID+".active.sealed"): fixtureLdapID + ".active.sealed",
		filepath.Join(dir2, "store.key"):                   "wrong.key",
		filepath.Join(dir2, "other.active.sealed"):         "other.active.sealed",
	} {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, dst), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestHookFixtureOpens reads the committed fixture as the store reads its own files, so that the fixture the C tests use is a real file of this format.
func TestHookFixtureOpens(t *testing.T) {
	if _, err := os.Stat(filepath.Join(fixtureDir, "store.key")); err != nil {
		t.Skip("the fixture is not in this checkout")
	}
	dir := t.TempDir()
	for _, n := range []string{"store.key", fixtureID + ".active.sealed"} {
		b, err := os.ReadFile(filepath.Join(fixtureDir, n))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	gen, tuple, pw, err := s.Active(fixtureID)
	if err != nil {
		t.Fatal(err)
	}
	if gen != 7 || pw.Reveal() != fixturePassword {
		t.Fatalf("gen %d, password differs: %v", gen, pw.Reveal() == fixturePassword)
	}
	want, _ := fixtureTuple(t).Canonical()
	if tuple != want {
		t.Fatalf("tuple %q", tuple)
	}
	got := HookMarker(fixtureID, tuple)
	if !IsHookMarker(got) {
		t.Fatalf("marker %q", got)
	}
	// the C tests read the marker from the fixture: the digits are those of this tuple
	b, err := os.ReadFile(filepath.Join(fixtureDir, "marker.txt"))
	if err != nil || strings.TrimSpace(string(b)) != got {
		t.Fatalf("marker.txt %q does not hold %q (%v)", b, got, err)
	}
}

func TestHookMarkerShape(t *testing.T) {
	m := HookMarker("a-b_1", "tuple")
	if !IsHookMarker(m) {
		t.Fatalf("%q", m)
	}
	for _, bad := range []string{"", "kingres-ldap-ref:1:", "kingres-ldap-ref:1:a:xyz", "kingres-ldap-ref:2:a:" + m[len(m)-32:], "kingres-ldap-ref:1:a b:" + m[len(m)-32:], "kingres-ldap-ref:1:a:" + "ABCDEF0123456789ABCDEF0123456789", "secret"} {
		if IsHookMarker(bad) {
			t.Fatalf("%q accepted", bad)
		}
	}
	if HookMarker("a", "t1") == HookMarker("a", "t2") {
		t.Fatal("two tuples, one marker")
	}
}

func mustCanon(t *testing.T, tu Tuple) string {
	c, err := tu.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestSealForHook makes a store for the real-login test of the library (contrib/kingres_ldap_password/t/002_ldap_login.pl), whose directory has a port that is
// known only when the test runs: the tuple of the secret must be that of the rule, so the secret cannot be a committed file. It does nothing unless
// KINGRES_SEAL_DIR is set. The members come from KINGRES_SEAL_ID, _PASSWORD, _SERVERS (comma separated), _SCHEME, _PORT, _BINDDN and _BASEDN; the reference is
// written to KINGRES_SEAL_MARKER_FILE.
func TestSealForHook(t *testing.T) {
	dir := os.Getenv("KINGRES_SEAL_DIR")
	if dir == "" {
		t.Skip("KINGRES_SEAL_DIR is not set")
	}
	port, err := strconv.Atoi(os.Getenv("KINGRES_SEAL_PORT"))
	if err != nil {
		t.Fatal(err)
	}
	tu := Tuple{SecretID: os.Getenv("KINGRES_SEAL_ID"), Servers: strings.Split(os.Getenv("KINGRES_SEAL_SERVERS"), ","), Scheme: os.Getenv("KINGRES_SEAL_SCHEME"),
		Port: port, BindDN: os.Getenv("KINGRES_SEAL_BINDDN"), BaseDN: os.Getenv("KINGRES_SEAL_BASEDN")}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Stage(tu, 1, NewPassword(os.Getenv("KINGRES_SEAL_PASSWORD"))); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote(tu.SecretID, 1); err != nil {
		t.Fatal(err)
	}
	c, err := tu.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("KINGRES_SEAL_MARKER_FILE"), []byte(HookMarker(tu.SecretID, c)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
