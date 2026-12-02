// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Real logins through a directory server (phase 16, design 7.3, rows "LDAP", "LDAP TLS" and the rotation of the stored bind password). They need two things that
// the ordinary lanes do not have:
//   - an installation built with LDAP (KINGRES_TEST_LDAP_BUILD=1, see p16_ldapsecret_test.go), and
//   - the throw-away OpenLDAP of kingres/packaging/test/auth-fixtures.sh (`auth-fixtures.sh ldap-up DIR`), a container with TLS, whose settings file is named by
//     KINGRES_TEST_LDAP_ENV. The container is test infrastructure and is never part of a package.
// Without both, every test here is skipped with a message that says why.

// ldapFixture is the content of the settings file of the fixture (NAME=value lines).
type ldapFixture map[string]string

func loadLdapFixture(t *testing.T) ldapFixture {
	t.Helper()
	needLdapBuild(t)
	path := os.Getenv("KINGRES_TEST_LDAP_ENV")
	if path == "" {
		t.Skip("LDAP TESTS SKIPPED: no directory server (KINGRES_TEST_LDAP_ENV names the settings file that `auth-fixtures.sh ldap-up` writes)")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("the settings file of the fixture: %v", err)
	}
	defer f.Close()
	fx := ldapFixture{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "="); ok && !strings.HasPrefix(k, "#") {
			fx[k] = v
		}
	}
	for _, k := range []string{"LDAP_CONTAINER", "LDAP_CA", "LDAP_HOST", "LDAP_PORT", "LDAP_PEOPLE", "LDAP_SVC_DN", "LDAP_SVC_PW", "LDAP_ALICE_PW", "LDAP_BOB_PW"} {
		if fx[k] == "" {
			t.Fatalf("the settings file of the fixture lacks %s", k)
		}
	}
	return fx
}

func (fx ldapFixture) port() int {
	var p int
	_, _ = fmt.Sscan(fx["LDAP_PORT"], &p)
	return p
}

// loginAs tries to sign in to the instance of node n as user over TLS (the rules here are hostssl rules); it returns the error of the attempt.
func loginAs(n *clustertest.Node, user, pass string) error {
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return err
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password = "127.0.0.1", uint16(n.PGPort), "postgres", user, pass //nolint:gosec // test ports
	cfg.TLSConfig, cfg.Fallbacks, cfg.ConnectTimeout = &tls.Config{InsecureSkipVerify: true}, nil, 15*time.Second    //nolint:gosec // test: only the way the server checks the client is under test
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	return c.Close(ctx)
}

func mustLogin(t *testing.T, n *clustertest.Node, user, pass, what string) {
	t.Helper()
	if err := loginAs(n, user, pass); err != nil {
		t.Errorf("%s: %s cannot sign in: %v\n%s", what, user, err, n.InstanceLogs())
	}
}

func mustRefuse(t *testing.T, n *clustertest.Node, user, pass, what string) {
	t.Helper()
	if err := loginAs(n, user, pass); err == nil {
		t.Errorf("%s: %s signed in, the login must be refused", what, user)
	}
}

// onlyRule makes the rule set the given rule in front of the default rules, taken from the rules at the first call of the test (base), and waits for the task.
func onlyRule(t *testing.T, n *clustertest.Node, base []any, rule map[string]any) {
	t.Helper()
	cur := n.Expect(200, "GET", "/settings/network-access", nil)
	rules := append([]any{rule}, base...)
	body := n.Expect(202, "PUT", "/settings/network-access", map[string]any{"revision": cur["revision"], "tlsRequired": cur["tlsRequired"], "rules": rules})
	n.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
}

func ldapRule(users []string, opts map[string]any) map[string]any {
	return map[string]any{"type": "hostssl", "databases": []string{"all"}, "users": users, "address": "127.0.0.0/8", "method": "ldap", "options": opts}
}

// TestLdapLogins: the simple-bind rule and the search-and-bind rule (anonymous, and with the stored bind password) log in a directory user, refuse a wrong password,
// an unknown user and a filter that matches two entries; the directory refuses an anonymous search, so the stored password is shown to be used; a rotation of the
// stored password takes effect at the activation and not before; ldaps to a name that is not in the certificate is refused.
func TestLdapLogins(t *testing.T) {
	fx := loadLdapFixture(t)
	// The libraries of the instance trust the CA of the fixture and nothing else is changed in their configuration.
	t.Setenv("LDAPTLS_CACERT", fx["LDAP_CA"])
	n := clustertest.New(t, 1).Leader()
	n.Extra = []string{"-partition-scheduler-interval", "3s"}
	n.Start()
	n.InitCluster("ldap-logins")
	base := n.Expect(200, "GET", "/settings/network-access", nil)["rules"].([]any)
	for _, name := range []string{"alice", "bob", "ghost", "dup"} {
		n.Expect(201, "POST", "/roles", map[string]any{"name": name, "externalAuth": true})
	}
	people := fx["LDAP_PEOPLE"]
	users := []string{"alice", "bob", "ghost", "dup"}
	common := func(m map[string]any) map[string]any {
		m["servers"], m["scheme"], m["port"] = []string{fx["LDAP_HOST"]}, "ldaps", fx.port()
		return m
	}

	// Simple bind: the DN is prefix + user + suffix.
	onlyRule(t, n, base, ldapRule(users, common(map[string]any{"prefix": "uid=", "suffix": "," + people})))
	mustLogin(t, n, "alice", fx["LDAP_ALICE_PW"], "simple bind")
	mustLogin(t, n, "bob", fx["LDAP_BOB_PW"], "simple bind")
	mustRefuse(t, n, "alice", "not-the-password", "simple bind, wrong password")
	mustRefuse(t, n, "ghost", "anything", "simple bind, unknown user")

	// Search and bind without a bind DN: the directory does not let an anonymous client search, so every login is refused.
	search := func(extra map[string]any) map[string]any {
		o := common(map[string]any{"baseDn": people, "searchAttribute": "uid"})
		for k, v := range extra {
			o[k] = v
		}
		return ldapRule(users, o)
	}
	onlyRule(t, n, base, search(nil))
	mustRefuse(t, n, "alice", fx["LDAP_ALICE_PW"], "anonymous search against a directory that refuses it")

	// With the stored bind password.
	stageSecretBody(t, n, "dir", secretBodyOf(fx, fx["LDAP_SVC_PW"]))
	if st, body := activateSecret(n, "dir", 1); st != 202 {
		t.Fatalf("activation: %d %v", st, body)
	} else {
		n.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
	}
	withRef := map[string]any{"bindDn": fx["LDAP_SVC_DN"], "bindPasswordRef": "dir", "acknowledgeClearPassword": true}
	onlyRule(t, n, base, search(withRef))
	mustLogin(t, n, "alice", fx["LDAP_ALICE_PW"], "search and bind with the stored password")
	mustLogin(t, n, "bob", fx["LDAP_BOB_PW"], "search and bind with the stored password")
	mustRefuse(t, n, "alice", "not-the-password", "search and bind, wrong password")
	mustRefuse(t, n, "ghost", "anything", "search and bind, a user that is not in the directory")
	mustRefuse(t, n, "dup", "anything", "search and bind, a filter that matches two entries")

	// Rotation: the new password is staged; the directory still has the old one, and the login still works. Then the directory is changed and the staged
	// generation is activated: the login works with the new password, which proves that it is the new one that is rendered.
	const newPW = "Dir-Svc-Rotated-Secret-91"
	stageSecretBody(t, n, "dir", secretBodyOf(fx, newPW))
	mustLogin(t, n, "alice", fx["LDAP_ALICE_PW"], "after the stage of a new bind password")
	if out, err := exec.Command("docker", "exec", fx["LDAP_CONTAINER"], "ldappasswd", "-x", "-D", "cn=admin,"+fx["LDAP_BASE"], "-w", fx["LDAP_ADMIN_PW"], "-s", newPW, fx["LDAP_SVC_DN"]).CombinedOutput(); err != nil { //nolint:gosec // the test fixture
		t.Fatalf("changing the password of the service account in the directory: %v\n%s", err, out)
	}
	mustRefuse(t, n, "alice", fx["LDAP_ALICE_PW"], "the directory has the new bind password and the old one is still rendered")
	if st, body := activateSecret(n, "dir", 2); st != 202 {
		t.Fatalf("activation of the rotation: %d %v", st, body)
	} else {
		n.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
	}
	mustLogin(t, n, "alice", fx["LDAP_ALICE_PW"], "after the activation of the rotated bind password")

	// ldaps to a name that is not in the certificate: refused. The certificate has the address of the fixture, not this name.
	onlyRule(t, n, base, ldapRule(users, map[string]any{"servers": []string{"localhost"}, "scheme": "ldaps", "port": fx.port(), "prefix": "uid=", "suffix": "," + people}))
	mustRefuse(t, n, "alice", fx["LDAP_ALICE_PW"], "ldaps to a name that the certificate does not carry")
}

// TestLdapTlsCheckFollowsTheConfiguration: a file ldaprc in the data directory of the instance with TLS_REQCERT never turns every ldap rule into a reject rule
// within the re-check of 60 seconds and raises the alert ldapTlsUnverified; removing the file restores the rule and clears the alert.
func TestLdapTlsCheckFollowsTheConfiguration(t *testing.T) {
	fx := loadLdapFixture(t)
	t.Setenv("LDAPTLS_CACERT", fx["LDAP_CA"])
	n := clustertest.New(t, 1).Leader()
	n.Extra = []string{"-partition-scheduler-interval", "3s"}
	n.Start()
	n.InitCluster("ldap-tls")
	base := n.Expect(200, "GET", "/settings/network-access", nil)["rules"].([]any)
	n.Expect(201, "POST", "/roles", map[string]any{"name": "alice", "externalAuth": true})
	people := fx["LDAP_PEOPLE"]
	onlyRule(t, n, base, ldapRule([]string{"alice"}, map[string]any{"servers": []string{fx["LDAP_HOST"]}, "scheme": "ldaps", "port": fx.port(), "prefix": "uid=", "suffix": "," + people}))
	mustLogin(t, n, "alice", fx["LDAP_ALICE_PW"], "before the setting")

	rc := filepath.Join(n.DataDir, "instances", "1", "pgdata", "ldaprc")
	if err := os.WriteFile(rc, []byte("TLS_REQCERT never\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(rc) })
	open := func() bool {
		for _, a := range items(t, n.Expect(200, "GET", "/alerts?state=open&limit=200", nil)) {
			if a["kind"] == "ldapTlsUnverified" {
				return true
			}
		}
		return false
	}
	deadline := time.Now().Add(5 * time.Minute)
	for !open() || loginAs(n, "alice", fx["LDAP_ALICE_PW"]) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("after ldaprc with TLS_REQCERT never: the alert is open: %v, the login still works: %v\n%s", open(), loginAs(n, "alice", fx["LDAP_ALICE_PW"]) == nil, n.LogTail(3000))
		}
		time.Sleep(5 * time.Second)
	}
	if err := os.Remove(rc); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Minute)
	for open() || loginAs(n, "alice", fx["LDAP_ALICE_PW"]) != nil {
		if time.Now().After(deadline) {
			t.Fatalf("after the file was removed: the alert is open: %v\n%s", open(), n.LogTail(3000))
		}
		time.Sleep(5 * time.Second)
	}
}

// secretBodyOf is the write-only request for the bind account of the fixture.
func secretBodyOf(fx ldapFixture, password string) map[string]any {
	return map[string]any{"password": password, "servers": []string{fx["LDAP_HOST"]}, "scheme": "ldaps", "port": fx.port(), "bindDn": fx["LDAP_SVC_DN"], "baseDn": fx["LDAP_PEOPLE"], "acknowledgeClearPassword": true}
}
