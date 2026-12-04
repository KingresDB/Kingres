// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package clustertest_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The stored LDAP bind password on a cluster (phase 16, increment 9b, design 4.3 and 4.3a). These tests need an installation whose PostgreSQL is built with
// LDAP and whose share/BUILD-OPTIONS says so (the packages of phase 16, or a private installation made with --with-ldap and the file written by
// build-options.sh): a build without LDAP turns an ldap rule into a reject rule and refuses the rule set, and the tests would prove nothing. KINGRES_TEST_LDAP_BUILD=1
// says that the installation of the run is such a build. No directory server is needed: nothing here logs in through LDAP (the logins are in p16_ldap_linux_test.go).

func needLdapBuild(t *testing.T) {
	t.Helper()
	if os.Getenv("KINGRES_TEST_LDAP_BUILD") == "" {
		t.Skip("LDAP TESTS SKIPPED: the installation of this run is not a build with LDAP and a BUILD-OPTIONS file that names it (KINGRES_TEST_LDAP_BUILD=1 says that it is)")
	}
}

const (
	secBindDN   = "cn=svc,dc=example,dc=org"
	secBaseDN   = "ou=people,dc=example,dc=org"
	secLdapHost = "ldap.example.org"
)

// secBody is the write-only request of one generation.
func secBody(password string) map[string]any {
	return map[string]any{"password": password, "servers": []string{secLdapHost}, "scheme": "ldaps", "port": 636, "bindDn": secBindDN, "baseDn": secBaseDN, "acknowledgeClearPassword": true}
}

// stageSecret stores a generation and waits for the task; it returns the generation that is staged afterwards.
func stageSecret(t *testing.T, n *clustertest.Node, id, password string) int64 {
	t.Helper()
	return stageSecretBody(t, n, id, secBody(password))
}

// stageSecretBody is stageSecret with the whole request.
func stageSecretBody(t *testing.T, n *clustertest.Node, id string, req map[string]any) int64 {
	t.Helper()
	body := n.Expect(202, "PUT", "/settings/ldap-bind-secrets/"+id, req)
	n.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
	st := n.Expect(200, "GET", "/settings/ldap-bind-secrets/"+id, nil)
	g, _ := st["stagedGeneration"].(float64)
	return int64(g)
}

func activateSecret(n *clustertest.Node, id string, gen int64) (int, map[string]any) {
	return n.Do("POST", "/settings/ldap-bind-secrets/"+id+"/activation", map[string]any{"generation": gen}, nil)
}

// secretStates is the state each server reports for the reference, by server id.
func secretStates(t *testing.T, n *clustertest.Node, id string) map[string]string {
	t.Helper()
	st := n.Expect(200, "GET", "/settings/ldap-bind-secrets/"+id, nil)
	out := map[string]string{}
	list, _ := st["servers"].([]any)
	for _, x := range list {
		m, _ := x.(map[string]any)
		out[fmt.Sprint(m["serverId"])] = fmt.Sprintf("%v/%v/%v", m["state"], m["activeGeneration"], m["stagedGeneration"])
	}
	return out
}

// useSecretInARule puts a search-and-bind rule that names the reference in front of the rules and waits until every server applied it.
func useSecretInARule(t *testing.T, n *clustertest.Node, id string) {
	t.Helper()
	cur := n.Expect(200, "GET", "/settings/network-access", nil)
	rules, _ := cur["rules"].([]any)
	rule := map[string]any{"type": "hostssl", "databases": []string{"all"}, "users": []string{"ldapuser"}, "address": "10.77.0.0/16", "method": "ldap",
		"options": map[string]any{"servers": []string{secLdapHost}, "scheme": "ldaps", "port": 636, "baseDn": secBaseDN, "searchAttribute": "uid",
			"bindDn": secBindDN, "bindPasswordRef": id, "acknowledgeClearPassword": true}}
	rules = append([]any{rule}, rules...)
	body := n.Expect(202, "PUT", "/settings/network-access", map[string]any{"revision": cur["revision"], "tlsRequired": cur["tlsRequired"], "rules": rules})
	n.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
}

// everyTaskText is the text of every task of the three kinds of the stored password, as the REST API answers it (the list and each task with its steps).
func everyTaskText(t *testing.T, n *clustertest.Node) string {
	t.Helper()
	var sb strings.Builder
	for _, kind := range []string{"ldapSecret.stage", "ldapSecret.activate", "ldapSecret.delete"} {
		list := n.Expect(200, "GET", "/tasks?kind="+kind+"&limit=200", nil)
		sb.WriteString(fmt.Sprint(list))
		for _, it := range items(t, list) {
			_, full := n.Do("GET", fmt.Sprintf("/tasks/%v", it["id"]), nil, nil)
			sb.WriteString(fmt.Sprint(full))
		}
	}
	return sb.String()
}

func hbaOf(t *testing.T, n *clustertest.Node) string {
	t.Helper()
	return string(readFile(t, n.DataDir, "instances", "1", "pgdata", "pg_hba.conf"))
}

// ldapLines are the lines of the access file that use the ldap method.
func ldapLines(hba string) []string {
	var out []string
	for _, l := range strings.Split(hba, "\n") {
		if strings.Contains(l, " ldap ") || strings.HasSuffix(strings.TrimSpace(l), " ldap") {
			out = append(out, l)
		}
	}
	return out
}

// filesHolding walks root and returns the files whose content holds needle (a file over 512 MiB is not read).
func filesHolding(root, needle string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if info, e := d.Info(); e != nil || info.Size() > 512<<20 {
			return nil
		}
		if b, e := os.ReadFile(p); e == nil && bytes.Contains(b, []byte(needle)) {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// TestStoredLdapBindPasswordRotation: store, activate, use in a rule, rotate (the old password stays in force on every server until the activation, also across
// the restart of a server in between), a server that is down refuses the activation and is named, a reference that a rule names cannot be deleted, and no file
// of any server holds the old password after the activation or the new one before it.
func TestStoredLdapBindPasswordRotation(t *testing.T) {
	if storedPasswordHeldOut {
		t.Skip("the stored LDAP bind password is held out of 0.3.0")
	}
	needLdapBuild(t)
	const pw1, pw2, pw3 = "Rot-One-Bind-Secret-71", "Rot-Two-Bind-Secret-72", "Rot-Three-Bind-Secret-73"
	c := clustertest.FormWithExtra(t, 3, []string{"-partition-scheduler-interval", "3s"}, nil)
	leader := c.Leader()

	// 1. Stage generation 1: every server holds it as a staged slot, nothing is rendered, no file holds the password in clear.
	gen := stageSecret(t, leader, "dir", pw1)
	if gen != 1 {
		t.Fatalf("the first staged generation is %d, want 1", gen)
	}
	for id, s := range secretStates(t, leader, "dir") {
		if !strings.HasPrefix(s, "stagedOnly/0/1") {
			t.Errorf("server %s after the stage: %s, want stagedOnly/0/1", id, s)
		}
	}
	for _, n := range c.Nodes {
		if f := filesHolding(n.DataDir, pw1); len(f) != 0 {
			t.Errorf("node %d: a staged password is in clear in %v", n.Index, f)
		}
	}

	// 2. Activate it and use it: every server renders exactly one ldap line with the password of generation 1.
	if st, body := activateSecret(leader, "dir", 1); st != 202 {
		t.Fatalf("the activation: %d %v", st, body)
	} else {
		leader.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
	}
	for id, s := range secretStates(t, leader, "dir") {
		if !strings.HasPrefix(s, "current/1/") {
			t.Errorf("server %s after the activation: %s, want current/1/..", id, s)
		}
	}
	useSecretInARule(t, leader, "dir")
	for _, n := range c.Nodes {
		lines := ldapLines(hbaOf(t, n))
		if len(lines) != 1 || !strings.Contains(lines[0], "ldapbindpasswd=\""+pw1+"\"") {
			t.Errorf("node %d: the ldap lines of pg_hba.conf: %q", n.Index, lines)
		}
	}

	// 3. A reference that a rule names cannot be deleted.
	if st, body := leader.Do("DELETE", "/settings/ldap-bind-secrets/dir", nil, nil); st != 409 || code(body) != "secret_in_use" {
		t.Errorf("delete of a reference in use: %d %v, want 409 secret_in_use", st, body)
	}

	// 4. Rotation: the stage renders nothing; the old password is in force on every server, and no file holds the new one.
	if gen = stageSecret(t, leader, "dir", pw2); gen != 2 {
		t.Fatalf("the staged generation after the second write is %d, want 2", gen)
	}
	for _, n := range c.Nodes {
		if h := hbaOf(t, n); !strings.Contains(h, "ldapbindpasswd=\""+pw1+"\"") || strings.Contains(h, pw2) {
			t.Errorf("node %d: the stage changed the access file", n.Index)
		}
		if f := filesHolding(n.DataDir, pw2); len(f) != 0 {
			t.Errorf("node %d: the staged new password is in clear in %v", n.Index, f)
		}
	}

	// 5. A server restarts between stage and activation: it still renders the old password, and still holds the staged one.
	follower := c.Nodes[1]
	follower.Stop()
	follower.Start()
	if !follower.Login(clustertest.AdminUser, clustertest.AdminPass) {
		t.Fatalf("cannot sign in on the restarted server\n%s", follower.LogTail(2000))
	}
	waitFor(t, c, "the restarted server to hold both generations", 2*time.Minute, func() bool {
		return strings.HasPrefix(secretStates(t, leader, "dir")[follower.Host], "current/1/2")
	})
	if h := hbaOf(t, follower); !strings.Contains(h, "ldapbindpasswd=\""+pw1+"\"") || strings.Contains(h, pw2) {
		t.Errorf("after the restart the access file of node %d is not the old one", follower.Index)
	}

	// 6. A server that is down refuses the activation, and the answer names it; nothing is promoted.
	down := c.Nodes[2]
	down.Stop()
	t.Cleanup(func() {
		if !down.Running() {
			down.Start()
		}
	})
	st, body := activateSecret(leader, "dir", 2)
	if st != 409 || code(body) != "secret_servers_unavailable" || !strings.Contains(fmt.Sprint(body), down.Host) {
		t.Errorf("activation with a server down: %d %v, want 409 secret_servers_unavailable naming %s", st, body, down.Host)
	}
	if h := hbaOf(t, leader); !strings.Contains(h, "ldapbindpasswd=\""+pw1+"\"") {
		t.Errorf("the refused activation changed the access file of the leader")
	}
	// A wrong generation is refused, too.
	down.Start()
	if !down.Login(clustertest.AdminUser, clustertest.AdminPass) {
		t.Fatalf("cannot sign in on the restarted server\n%s", down.LogTail(2000))
	}
	waitFor(t, c, "every server to report the staged generation again", 2*time.Minute, func() bool {
		for _, s := range secretStates(t, leader, "dir") {
			if !strings.HasSuffix(s, "/2") {
				return false
			}
		}
		return true
	})
	if st, body = activateSecret(leader, "dir", 1); st != 409 || code(body) != "secret_generation_mismatch" {
		t.Errorf("activation of a generation that is not staged: %d %v, want 409 secret_generation_mismatch", st, body)
	}

	// 7. Activation: every server renders the new password, and no file of any server holds the old one.
	if st, body = activateSecret(leader, "dir", 2); st != 202 {
		t.Fatalf("the activation of generation 2: %d %v", st, body)
	}
	leader.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
	for _, n := range c.Nodes {
		lines := ldapLines(hbaOf(t, n))
		if len(lines) != 1 || !strings.Contains(lines[0], "ldapbindpasswd=\""+pw2+"\"") {
			t.Errorf("node %d after the activation: %q", n.Index, lines)
		}
	}
	for _, n := range c.Nodes {
		if f := filesHolding(n.DataDir, pw1); len(f) != 0 {
			t.Errorf("node %d: the old password is still in clear in %v", n.Index, f)
		}
	}

	// 8. No password in any answer, task or log of the run (the tasks of the three calls above).
	for _, w := range []string{pw1, pw2, pw3} {
		for _, n := range c.Nodes {
			if strings.Contains(n.Log(), w) {
				t.Errorf("the log of node %d holds a password", n.Index)
			}
		}
		if strings.Contains(everyTaskText(t, leader), w) {
			t.Errorf("a task row or step holds a password")
		}
		if audit := leader.Expect(200, "GET", "/audit?limit=200", nil); strings.Contains(fmt.Sprint(audit), w) {
			t.Errorf("an audit event holds a password")
		}
	}
}

// TestStoredLdapBindPasswordSurvivesTheLeader: the leader stops after the stage and before the activation; a new leader takes the activation and every
// server ends on one generation with none holding a rival of the same generation (design 4.3a, N11).
func TestStoredLdapBindPasswordSurvivesTheLeader(t *testing.T) {
	if storedPasswordHeldOut {
		t.Skip("the stored LDAP bind password is held out of 0.3.0")
	}
	needLdapBuild(t)
	const pw1, pw2 = "Lead-One-Bind-Secret-81", "Lead-Two-Bind-Secret-82"
	c := clustertest.FormWithExtra(t, 3, []string{"-partition-scheduler-interval", "3s"}, nil)
	leader := c.Leader()
	stageSecret(t, leader, "dir", pw1)
	if st, body := activateSecret(leader, "dir", 1); st != 202 {
		t.Fatalf("%d %v", st, body)
	} else {
		leader.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
	}
	useSecretInARule(t, leader, "dir")
	stageSecret(t, leader, "dir", pw2)

	leader.Stop()
	t.Cleanup(func() {
		if !leader.Running() {
			leader.Start()
		}
	})
	other := c.Nodes[1]
	// With the old leader down no activation is accepted (every server must hold the staged generation and be reachable): the answer names the server, and nothing
	// is promoted. The call is repeated while another server is still taking over (503 or no answer).
	var last string
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the last answer of the activation call: %s", last)
		}
	})
	// For a minute no activation may be accepted by any server: the answer is the refusal that names the server that is down (409 secret_servers_unavailable, when
	// another server leads) or 503 leader_unavailable (no server leads while the old leader is away). A 202 would be a half activation.
	refused := 0
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(5 * time.Second) {
		st, body := activateSecret(other, "dir", 2)
		last = fmt.Sprintf("%d %v", st, body)
		if st == 202 {
			t.Fatalf("an activation was accepted with a server down: %s", last)
		}
		if st == 503 || (st == 409 && code(body) == "secret_servers_unavailable") {
			refused++
		}
	}
	if refused == 0 {
		t.Errorf("no refusal of the activation was seen while a server was down; the last answer: %s", last)
	}
	for _, n := range c.Nodes[1:] {
		if h := hbaOf(t, n); !strings.Contains(h, "ldapbindpasswd=\""+pw1+"\"") || strings.Contains(h, pw2) {
			t.Errorf("node %d: the refused activation changed the access file", n.Index)
		}
	}
	// The old leader comes back; the activation is then taken (by whichever server leads) and every server ends on one generation.
	leader.Start()
	if !leader.Login(clustertest.AdminUser, clustertest.AdminPass) {
		t.Fatalf("cannot sign in on the restarted server\n%s", leader.LogTail(2000))
	}
	var task any
	waitFor(t, c, "the activation to be accepted after the old leader is back", 8*time.Minute, func() bool {
		st, body := activateSecret(other, "dir", 2)
		last = fmt.Sprintf("%d %v", st, body)
		if st == 202 {
			task = clustertest.TaskID(body)
			return true
		}
		return false
	})
	other.WaitTaskDone(task, 5*time.Minute)
	// The record of the reference is a row of the system database of the server that leads: the status is read from a server that does not lead, which forwards the read
	// to the leader (found by this test: it first answered 404 for a reference that exists). It is read for up to five minutes.
	waitFor(t, c, "every server to hold generation 2", 5*time.Minute, func() bool {
		st, body := other.Do("GET", "/settings/ldap-bind-secrets/dir", nil, nil)
		last = fmt.Sprintf("%d %v", st, body)
		if st != 200 {
			return false
		}
		states := map[string]string{}
		list, _ := body["servers"].([]any)
		for _, x := range list {
			m, _ := x.(map[string]any)
			states[fmt.Sprint(m["serverId"])] = fmt.Sprintf("%v/%v/%v", m["state"], m["activeGeneration"], m["stagedGeneration"])
		}
		if len(states) != 3 {
			return false
		}
		for _, s := range states {
			if !strings.HasPrefix(s, "current/2/") {
				return false
			}
		}
		for _, n := range c.Nodes {
			if !strings.Contains(hbaOf(t, n), "ldapbindpasswd=\""+pw2+"\"") {
				return false
			}
		}
		return true
	})
	_ = last
}

// TestStoredLdapBindPasswordInCopies (R-P16-1, the accepted exposure, and F3): the copies of an instance that the product makes (the standby copies of a cluster
// with replicas) hold the clear password in their access file, and hold no `.tmp` file with it; nothing of the secret directory (the key and the sealed slots) is
// in any instance directory.
func TestStoredLdapBindPasswordInCopies(t *testing.T) {
	if storedPasswordHeldOut {
		t.Skip("the stored LDAP bind password is held out of 0.3.0")
	}
	needLdapBuild(t)
	const pw = "Copy-One-Bind-Secret-91"
	c := formStandbys(t, 3, 1)
	leader := c.Leader()
	stageSecret(t, leader, "dir", pw)
	if st, body := activateSecret(leader, "dir", 1); st != 202 {
		t.Fatalf("%d %v", st, body)
	} else {
		leader.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
	}
	useSecretInARule(t, leader, "dir")

	// The standby copies get the access file with the next sync of the rules: wait for it (up to three minutes), and say what every access file holds when it does not come.
	var inventory []string
	waitDeadline := time.Now().Add(3 * time.Minute)
	for {
		var h int
		h, inventory = hbaHolders(c, pw)
		if h >= len(c.Nodes)+1 || time.Now().After(waitDeadline) {
			break
		}
		time.Sleep(5 * time.Second)
	}
	holders := 0
	for _, n := range c.Nodes {
		inst := filepath.Join(n.DataDir, "instances")
		_ = filepath.WalkDir(inst, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			if info, e := d.Info(); e != nil || info.Size() > 1<<20 {
				return nil
			}
			b, e := os.ReadFile(p)
			if e != nil || !bytes.Contains(b, []byte(pw)) {
				return nil
			}
			switch base := filepath.Base(p); {
			case strings.HasSuffix(base, ".tmp"):
				t.Errorf("a temporary file holds the password: %s", p)
			case base == "pg_hba.conf":
				holders++
			}
			return nil
		})
		// Nothing of the secret directory is in an instance directory.
		entries, _ := os.ReadDir(filepath.Join(n.DataDir, "secrets"))
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(n.DataDir, "secrets", e.Name()))
			if err != nil || len(raw) < 16 {
				continue
			}
			if f := filesHolding(inst, string(raw)); len(f) != 0 {
				t.Errorf("node %d: the file %s of the secret directory is inside the instance directories: %v", n.Index, e.Name(), f)
			}
		}
	}
	// The primary of every group and its standby have the rule: at least one access file per server holds the password, and the standbys add more.
	if holders < len(c.Nodes)+1 {
		t.Errorf("%d access files hold the password; the instances and at least one standby copy should (the accepted exposure of R-P16-1). The access files:\n%s", holders, strings.Join(inventory, "\n"))
	}
}

// hbaHolders counts the access files under the instance directories of every node that hold the password, and describes every access file (path, whether it holds the
// password, its ldap lines without the password).
func hbaHolders(c *clustertest.Cluster, pw string) (int, []string) {
	n := 0
	var inv []string
	for _, nd := range c.Nodes {
		_ = filepath.WalkDir(filepath.Join(nd.DataDir, "instances"), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() != "pg_hba.conf" {
				return nil
			}
			b, e := os.ReadFile(p)
			if e != nil {
				return nil
			}
			has := bytes.Contains(b, []byte(pw))
			if has {
				n++
			}
			var ld []string
			for _, l := range ldapLines(string(b)) {
				ld = append(ld, strings.ReplaceAll(l, pw, "<password>"))
			}
			rej := strings.Count(string(b), " reject # ")
			inv = append(inv, fmt.Sprintf("node %d %s: holds=%v ldapLines=%q rejectComments=%d", nd.Index, strings.TrimPrefix(p, nd.DataDir), has, ld, rej))
			return nil
		})
	}
	return n, inv
}

// storedPasswordHeldOut is true while the stored LDAP bind password is held out of the release (owner decision of 2026-12-04, internal/secretstore/gate.go): the
// cluster tests that store a password wait for release 0.3.1, which turns the feature on and sets this to false.
const storedPasswordHeldOut = true
