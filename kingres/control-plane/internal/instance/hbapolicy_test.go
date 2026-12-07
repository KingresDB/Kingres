// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// the three ways an ldap rule can send a password over the connection: a stored bind password, a simple bind and an anonymous search
func ldapRulesOfAllKinds() []HBARule {
	return []HBARule{
		searchBind("dirpw"),
		rule("hostssl", "ldap", ldapSimple()),
		rule("hostssl", "ldap", &HBAOptions{Servers: []string{"ldap.example.org"}, BaseDN: "ou=people,dc=example,dc=org", SearchAttribute: "uid"}),
		rule("hostssl", "scram-sha-256", nil),
	}
}

func goodResolver(t *testing.T) SecretResolver {
	c := canon(t, "dirpw")
	return func(ref string) (string, string, error) { return c, "the-bind-password", nil }
}

// TestLdapTlsFailsClosedAtRender: while the LDAP client of this server does not verify the certificate, EVERY ldap rule is written as reject (a stored password,
// a simple bind and an anonymous search), through the one function that every write uses; with the check verified they are written; the list of the status shows
// the rejected positions.
func TestLdapTlsFailsClosedAtRender(t *testing.T) {
	m := buildRig(t, BuildOptions{LDAP: true}, 1)
	verified := false
	m.SetRenderPolicy(goodResolver(t), func() bool { return verified })
	data, _ := m.DataDir(1)
	rules := ldapRulesOfAllKinds()
	if err := m.WriteHBA(1, rules, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(data, "pg_hba.conf"))
	if strings.Contains(string(b), "ldapserver") || strings.Contains(string(b), "the-bind-password") || strings.Count(string(b), RejectTLSMarker) != 3 || !strings.Contains(string(b), "scram-sha-256") {
		t.Fatalf("unverified TLS must reject all three ldap rules and keep the rest:\n%s", b)
	}
	if got := m.PolicyRejectedRules(rules); len(got) != 3 || got[0] != 0 || got[1] != 1 || got[2] != 2 {
		t.Fatalf("applyStatus positions: %v", got)
	}
	verified = true
	if err := m.WriteHBA(1, rules, false); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(data, "pg_hba.conf"))
	if strings.Contains(string(b), "the-bind-password") || strings.Count(string(b), "ldapserver") != 3 || !strings.Contains(string(b), `ldapbindpasswd="`+secretstore.HookMarker("dirpw", canon(t, "dirpw"))+`"`) || strings.Contains(string(b), RejectTLSMarker) {
		t.Fatalf("verified TLS must write the rules:\n%s", b)
	}
	if got := m.PolicyRejectedRules(rules); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	// the stored password that cannot be used here is a reject, never an empty password
	m.SetRenderPolicy(func(string) (string, string, error) { return "", "", os.ErrNotExist }, func() bool { return true })
	if err := m.WriteHBA(1, rules[:1], false); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(data, "pg_hba.conf"))
	if strings.Contains(string(b), "ldapbindpasswd") || !strings.Contains(string(b), RejectSecretMarker) {
		t.Fatalf("%s", b)
	}
	if got := m.PolicyRejectedRules(rules[:1]); len(got) != 1 {
		t.Fatalf("%v", got)
	}
}

// The turn to reject is a textual change of the file in force: it needs no database, it changes the copy of the real rules of a held instance and never the
// hold file, and the restore is a render.
func TestRejectLdapRespectsTheHold(t *testing.T) {
	m := buildRig(t, BuildOptions{LDAP: true}, 1)
	m.SetRenderPolicy(goodResolver(t), nil)
	data, _ := m.DataDir(1)
	rules := ldapRulesOfAllKinds()
	if err := m.WriteHBA(1, rules, false); err != nil {
		t.Fatal(err)
	}
	if m.HasLdapReject(1) {
		t.Fatal("nothing was rejected yet")
	}
	// a held instance: pg_hba.conf is the hold file, the real rules are in the copy
	real, _ := os.ReadFile(filepath.Join(data, "pg_hba.conf"))
	hold := HoldRules(string(real))
	if err := os.WriteFile(filepath.Join(data, hbaBackupName), real, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(hold), 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := m.RejectLdap(1)
	if err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
	if got, _ := os.ReadFile(filepath.Join(data, "pg_hba.conf")); string(got) != hold {
		t.Fatalf("the hold file was written:\n%s", got)
	}
	cp, _ := os.ReadFile(filepath.Join(data, hbaBackupName))
	if strings.Contains(string(cp), "ldapserver") || strings.Contains(string(cp), "the-bind-password") || strings.Count(string(cp), RejectTLSMarker) != 3 {
		t.Fatalf("the copy of the real rules must carry the reject lines:\n%s", cp)
	}
	if !m.HasLdapReject(1) {
		t.Fatal("the reject lines were not seen")
	}
	// a second pass changes nothing, and the restore is the render (behind the hold: the copy again has the rules)
	if n, _ := m.RejectLdap(1); n != 0 {
		t.Fatalf("second pass %d", n)
	}
	if err := m.WriteHBA(1, rules, false); err != nil {
		t.Fatal(err)
	}
	cp, _ = os.ReadFile(filepath.Join(data, hbaBackupName))
	if strings.Count(string(cp), "ldapserver") != 3 {
		t.Fatalf("restored copy:\n%s", cp)
	}
	if got, _ := os.ReadFile(filepath.Join(data, "pg_hba.conf")); string(got) != HoldRules(string(cp)) {
		t.Fatalf("the hold file must stay the hold of the restored rules:\n%s", got)
	}
}

// A start with the check unverified turns the ldap rules of the file on disk to reject without a render, and the standby sync does the same on its host.
func TestStartAndSyncFailClosedOnUnverifiedTls(t *testing.T) {
	m := buildRig(t, BuildOptions{LDAP: true}, 1, 101)
	m.SetRenderPolicy(goodResolver(t), func() bool { return true })
	data, _ := m.DataDir(1)
	if err := m.WriteHBA(1, ldapRulesOfAllKinds(), false); err != nil {
		t.Fatal(err)
	}
	m.SetRenderPolicy(goodResolver(t), func() bool { return false })
	if n, err := m.refilterHBA(1); err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
	if b, _ := os.ReadFile(filepath.Join(data, "pg_hba.conf")); strings.Contains(string(b), "ldapserver") {
		t.Fatalf("%s", b)
	}
	// the sync copies from a source that still has the rules
	m.SetRenderPolicy(goodResolver(t), func() bool { return true })
	_ = m.WriteHBA(1, ldapRulesOfAllKinds(), false)
	m.SetRenderPolicy(goodResolver(t), func() bool { return false })
	if _, err := m.SyncAccess(context.Background(), 1, 101, "kingres"); err != nil {
		t.Fatal(err)
	}
	dst, _ := m.DataDir(101)
	if b, _ := os.ReadFile(filepath.Join(dst, "pg_hba.conf")); strings.Contains(string(b), "ldapserver") || strings.Contains(string(b), "the-bind-password") {
		t.Fatalf("the standby copy of an unverified host:\n%s", b)
	}
}

// TestNoFileHoldsTheOldPassword (F5, N6), the part that belongs to pg_hba.conf: a stale .tmp of mode 0644 that holds the old password is pre-created; the write
// removes it and writes a 0600 file, and the next start removes a stale .tmp. A crash test alone cannot tell the safe write from a plain one.
func TestNoFileHoldsTheOldPassword(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes are not meaningful here; the test runs on Linux")
	}
	m := buildRig(t, BuildOptions{LDAP: true}, 1)
	m.SetRenderPolicy(goodResolver(t), nil)
	data, _ := m.DataDir(1)
	for _, n := range []string{"pg_hba.conf.tmp", hbaBackupName + ".tmp"} {
		if err := os.WriteFile(filepath.Join(data, n), []byte("host all all all ldap ldapbindpasswd=\"the-old-password\"\n"), 0o644); err != nil { //nolint:gosec // the stale file of the test
			t.Fatal(err)
		}
	}
	if err := m.WriteHBA(1, ldapRulesOfAllKinds(), false); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(data, "pg_hba.conf"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("pg_hba.conf mode %v %v", st.Mode(), err)
	}
	// the whole data directory holds the old password nowhere
	_ = filepath.Walk(data, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "the-old-password") {
				t.Errorf("%s holds the old password", p)
			}
		}
		return nil
	})
	// a crash between the write and the rename: the next start removes the leftover
	stale := filepath.Join(data, "pg_hba.conf.tmp")
	if err := os.WriteFile(stale, []byte("the-old-password"), 0o644); err != nil { //nolint:gosec // the stale file of the test
		t.Fatal(err)
	}
	if _, err := m.refilterHBA(1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("the start left a stale temp file")
	}
	// the write over a stale file of a wide mode: the new file has 0600 (a plain WriteFile keeps the mode)
	if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil { //nolint:gosec // the stale file of the test
		t.Fatal(err)
	}
	if err := writeAtomic(filepath.Join(data, "pg_hba.conf"), []byte("x\n")); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(filepath.Join(data, "pg_hba.conf")); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
}
