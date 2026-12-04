// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Kerberos logins (phase 16, design 7.3, row "GSSAPI"). They need
//   - an installation built with GSSAPI (KINGRES_TEST_GSS_BUILD=1) whose psql is the one of that build (KINGRES_PG_BIN),
//   - the throw-away KDC of kingres/packaging/test/auth-fixtures.sh (`kdc-up DIR`), whose settings file KINGRES_TEST_KDC_ENV names, and
//   - the keytab that the script wrote, placed as root at /etc/kingres/krb5.keytab (owner root, group of the service user, mode 0640): the path is fixed on purpose (design
//     4.2), so the run is made in a container whose root does that (the log of 2026-12-03 in docs/worklog.md has the way), not on the host.

func loadKdcFixture(t *testing.T) map[string]string {
	t.Helper()
	if os.Getenv("KINGRES_TEST_GSS_BUILD") == "" {
		t.Skip("GSS TESTS SKIPPED: the installation of this run is not a build with GSSAPI (KINGRES_TEST_GSS_BUILD=1 says that it is)")
	}
	path := os.Getenv("KINGRES_TEST_KDC_ENV")
	if path == "" {
		t.Skip("GSS TESTS SKIPPED: no KDC (KINGRES_TEST_KDC_ENV names the settings file that `auth-fixtures.sh kdc-up` writes)")
	}
	if _, err := os.Stat("/etc/kingres/krb5.keytab"); err != nil {
		t.Skip("GSS TESTS SKIPPED: the keytab of the KDC is not at /etc/kingres/krb5.keytab (place it as root; see the header of this file)")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("the settings file of the KDC: %v", err)
	}
	defer f.Close()
	fx := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "="); ok {
			fx[k] = v
		}
	}
	for _, k := range []string{"KDC_REALM", "KDC_KRB5_CONF", "KDC_CC_ALICE", "KDC_CC_EXPIRED"} {
		if fx[k] == "" {
			t.Fatalf("the settings file of the KDC lacks %s", k)
		}
	}
	return fx
}

// psqlGss runs psql of the installation as user with the ticket cache cc and returns whether the login worked and the output.
func psqlGss(t *testing.T, n *clustertest.Node, fx map[string]string, cc, user string) (bool, string) {
	t.Helper()
	psql := os.Getenv("KINGRES_PG_BIN") + "/psql"
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	// The service principal is postgres/localhost (the keytab has that one name), so the host is "localhost".
	cmd := exec.CommandContext(ctx, psql, "-w", "-At", "-c", "SELECT current_user", //nolint:gosec // the psql of the installation under test
		"host=localhost hostaddr="+n.Host+" port="+strconv.Itoa(ldapEntry.port)+" dbname=postgres user="+user+" gssencmode=disable sslmode=require")
	cmd.Env = append(os.Environ(), "KRB5_CONFIG="+fx["KDC_KRB5_CONF"], "KRB5CCNAME=FILE:"+cc)
	out, err := cmd.CombinedOutput()
	return err == nil && strings.TrimSpace(string(out)) == user, string(out)
}

// TestGssLogins: a rule `hostssl ... gss` written by the control plane lets the role alice sign in with a valid ticket, with the realm dropped from the name
// (includeRealm false with krbRealm); an expired ticket and a rule for another realm are refused.
func TestGssLogins(t *testing.T) {
	fx := loadKdcFixture(t)
	// A formed cluster of three servers with a client entry point (the instances have TLS only then); no directory, so no ldaprc is written.
	n := startLdapCluster(t, ldapFixture{})
	base := n.Expect(200, "GET", "/settings/network-access", nil)["rules"].([]any)
	n.Expect(201, "POST", "/roles", map[string]any{"name": "alice", "externalAuth": true})
	rule := func(realm string) map[string]any {
		return map[string]any{"type": "hostssl", "databases": []string{"all"}, "users": []string{"alice"}, "address": "127.0.0.0/8", "method": "gss",
			"options": map[string]any{"includeRealm": false, "krbRealm": realm}}
	}
	apply := func(r map[string]any) {
		cur := n.Expect(200, "GET", "/settings/network-access", nil)
		body := n.Expect(202, "PUT", "/settings/network-access", map[string]any{"revision": cur["revision"], "tlsRequired": cur["tlsRequired"], "rules": append([]any{r}, base...)})
		n.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
	}

	apply(rule(fx["KDC_REALM"]))
	if ok, out := psqlGss(t, n, fx, fx["KDC_CC_ALICE"], "alice"); !ok {
		t.Errorf("a valid ticket does not sign alice in: %s\n%s", out, n.InstanceLogs())
	}
	if ok, out := psqlGss(t, n, fx, fx["KDC_CC_EXPIRED"], "alice"); ok {
		t.Errorf("an expired ticket signed alice in: %s", out)
	}
	apply(rule("OTHER.TEST"))
	if ok, out := psqlGss(t, n, fx, fx["KDC_CC_ALICE"], "alice"); ok {
		t.Errorf("a rule for another realm let alice in: %s", out)
	}
}
