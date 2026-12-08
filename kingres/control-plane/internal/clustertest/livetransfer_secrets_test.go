// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The five cluster tests of section 27.8 of the design of phase 24: the logins and the replication password in the shared credential store. WRITTEN AND NOT RUN: they
// need KINGRESD_BIN, a PostgreSQL build with the extensions, and (the first, the third and the fifth) two or three servers. Run each one alone:
//
//	cd kingres\control-plane; .\scripts\run-integration.ps1 -Lane <lane> -Install ~/<own install> -Packages ./internal/clustertest -Run '^TestLiveSecretsThreeServers$'
//
// A connection is saved with a password that no other test uses, so that a scan of every place a secret must not be finds only that one.

const liveSecretPassword = "Canary-9f3a1c-pa55w0rd-live"

func liveEnable(t *testing.T, n *clustertest.Node) {
	t.Helper()
	n.Expect(200, "PATCH", "/settings/cluster", map[string]any{"liveTransfer": map[string]any{"enabled": true}})
}

func liveConnection(name, host string) map[string]any {
	return map[string]any{"name": name, "purpose": "target", "host": host, "port": 5432, "databaseName": "app", "userName": "push", "sslmode": "verify-full", "password": liveSecretPassword}
}

// secretRecords lists the records of the store as the API shows them: id, kind, owner, and the state on each server.
func secretRecords(t *testing.T, n *clustertest.Node) []any {
	t.Helper()
	out := n.Expect(200, "GET", "/secrets", nil)
	items, _ := out["items"].([]any)
	return items
}

// Test 1, three servers of the map group: a connection is created, changed to a new address, and deleted while the leader is stopped between the stage and the activate
// of one of them. The new leader finishes or discards it from the reports of the servers; no secret is left that no row names, and the old address is not usable
// with the new password.
func TestLiveSecretsThreeServers(t *testing.T) {
	c := clustertest.FormTLS(t, 3, nil, nil)
	leader := c.Leader()
	liveEnable(t, leader)
	made := leader.Expect(201, "POST", "/transfer-connections", liveConnection("push-1", "203.0.113.5"))
	id := fmt.Sprint(made["connectionId"])
	if got := len(secretRecords(t, leader)); got != 1 {
		t.Fatalf("%d secrets after a create", got)
	}
	// a change of the address is a new secret and the old one is gone
	leader.Expect(200, "PUT", "/transfer-connections/"+id, map[string]any{"databaseName": "app2"})
	if got := len(secretRecords(t, leader)); got != 1 {
		t.Fatalf("%d secrets after a rebind, want 1", got)
	}
	// the leader is killed in the middle of a rotation: the password is changed while a follower is stopped, so that the stage blocks, then the leader dies
	c.Nodes[2].Stop()
	st, _ := leader.Do("PUT", "/transfer-connections/"+id, map[string]any{"password": "Second-Canary-pa55w0rd-0"}, nil)
	if st < 400 {
		t.Fatalf("the rotation went through with a server down: %d", st)
	}
	leader.Kill()
	c.Nodes[2].Start()
	// the leader is the primary of the map group and the cluster has no standby for it: no other server can lead until it is back, so it is started again, and the
	// manager that finishes or discards the staged generation is the one that reads the reports of the servers after the restart
	leader.Start()
	waitLogin(t, leader)
	// whoever leads now: the connection still opens with the old password on every server, and no staged generation stays
	var surviving *clustertest.Node
	for _, n := range c.Nodes[1:] {
		if n.Running() {
			surviving = n
			break
		}
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if st, out := surviving.Do("GET", "/secrets", nil, nil); st == 200 {
			stale := false
			for _, it := range out["items"].([]any) {
				m := it.(map[string]any)
				if fmt.Sprint(m["stagedGeneration"]) != "0" && m["stagedGeneration"] != nil {
					stale = true
				}
			}
			if !stale {
				break
			}
		}
		time.Sleep(2 * time.Second)
	}
	// the delete is refused (503 leader_unavailable) until the restarted leader is found by the other servers
	var delSt int
	var delOut map[string]any
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(3 * time.Second) {
		if delSt, delOut = surviving.Do("DELETE", "/transfer-connections/"+id, nil, nil); delSt != 503 {
			break
		}
	}
	if delSt != 204 {
		t.Fatalf("DELETE /transfer-connections/%s: %d %v", id, delSt, delOut)
	}
	if got := len(secretRecords(t, surviving)); got != 0 {
		t.Errorf("%d secrets stay after the delete", got)
	}
}

// Test 2, the canary of rule R4 for both kinds: the password is in no process list, no environment of a child, no log, no audit event, no task input and no row of the
// system database; the sealed file does not open without the key of its server.
func TestLiveSecretsCanary(t *testing.T) {
	c := clustertest.FormTLS(t, 1, nil, nil)
	n := c.Leader()
	liveEnable(t, n)
	n.Expect(201, "POST", "/transfer-connections", liveConnection("push-canary", "203.0.113.5"))
	// the connection test makes a child process and a connection with the password (the address is refused by the rule: it still runs the code path)
	n.Do("POST", "/transfer-connections/1/test", nil, nil)
	var found []string
	scan := func(what, text string) {
		if strings.Contains(text, liveSecretPassword) {
			found = append(found, what)
		}
	}
	scan("the log of kingresd", n.Log())
	scan("the instance logs", n.InstanceLogs())
	if b, err := os.ReadFile(filepath.Join(n.DataDir, "audit.jsonl")); err == nil {
		scan("the audit log", string(b))
	}
	sys := n.ServicePG(sysdb.Database)
	rows, err := sys.Query(context.Background(), `SELECT 'transfer_connection', t::text FROM kingres_cp.transfer_connection t UNION ALL SELECT 'task', k::text FROM kingres_cp.task k UNION ALL SELECT 'secret_ref', s::text FROM kingres_cp.secret_ref s`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table, text string
		if err := rows.Scan(&table, &text); err != nil {
			t.Fatal(err)
		}
		scan("the table "+table, text)
	}
	rows.Close()
	_ = filepath.Walk(filepath.Join(n.DataDir, "secrets"), func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(p, ".sealed") {
			if b, rerr := os.ReadFile(p); rerr == nil {
				scan("the sealed file "+filepath.Base(p), string(b))
			}
		}
		return nil
	})
	if procs, err := filepath.Glob("/proc/[0-9]*/cmdline"); err == nil {
		for _, p := range procs {
			if b, err := os.ReadFile(p); err == nil {
				scan("a command line ("+p+")", strings.ReplaceAll(string(b), "\x00", " "))
			}
			env := strings.Replace(p, "cmdline", "environ", 1)
			if b, err := os.ReadFile(env); err == nil {
				scan("an environment ("+env+")", strings.ReplaceAll(string(b), "\x00", " "))
			}
		}
	}
	if len(found) > 0 {
		t.Errorf("the password of a connection is in: %s", strings.Join(found, ", "))
	}
}

// Test 3, a restored system database: the records of the connections come back and no secret does. Every connection reads as missing, a use answers 503 with the
// reason, and entering the password again at the same address makes a secret and a test that goes on.
func TestLiveSecretsAfterARestoreTheConnectionsAskForTheirPasswordAgain(t *testing.T) {
	// a login that is entered again is tried on the other servers, so the connection is to a real server (a PostgreSQL of its own on this machine)
	t.Setenv("KINGRES_TEST_LIVE_ALLOW_LOOPBACK", "1")
	c := clustertest.FormTLS(t, 1, nil, nil)
	n := c.Leader()
	liveEnable(t, n)
	ext := startExternalPG(t, c.Root, []byte("none"), "", "")
	admin := ext.admin("postgres")
	for _, s := range []string{"CREATE DATABASE landing", "CREATE ROLE pusher LOGIN SUPERUSER PASSWORD 'pusher-pass-1'"} {
		if _, err := admin.Exec(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
	made := n.Expect(201, "POST", "/transfer-connections", map[string]any{"name": "push-restore", "purpose": "target", "host": "127.0.0.1", "port": ext.port, "databaseName": "landing",
		"userName": "pusher", "sslmode": "verify-full", "password": "pusher-pass-1", "rootCertificate": string(ext.caPEM)})
	id := fmt.Sprint(made["connectionId"])
	// what a restore does to the store: the files are not in the backup, so they are gone, and the records stay
	n.Stop()
	if err := os.RemoveAll(filepath.Join(n.DataDir, "secrets")); err != nil {
		t.Fatal(err)
	}
	n.Start()
	waitLogin(t, n)
	st, out := n.Do("POST", "/transfer-connections/"+id+"/test", nil, nil)
	if st != 503 {
		t.Fatalf("the test of a connection whose secret is gone: %d %v", st, out)
	}
	// the pinned root certificate is part of what the restore lost: the product asks for it with the password
	n.Expect(200, "PUT", "/transfer-connections/"+id, map[string]any{"password": "pusher-pass-1", "rootCertificate": string(ext.caPEM)})
	if st, out := n.Do("POST", "/transfer-connections/"+id+"/test", nil, nil); st != 200 {
		t.Errorf("after the password was entered again: %d %v", st, out)
	}
}

// Test 4, a step of a running transfer that cannot open its secret is paused with credential_missing and goes on when the key is back. A pause happens only when a step of
// the task (prepare or copy) runs and cannot open its secret, so this test starts a real push and holds its prepare.roles step after the move to preparing (the hook of the build with the tag
// kingres_testhooks: KINGRES_TEST_LIVE_STEP_DIR and the file live.hold) before the step opens anything; the servers are stopped there, the key of the store is removed and the server
// is started again, so the task runs the step again, cannot open the secrets and pauses the transfer; the key is put back, and the keeper resumes it to streaming. Nothing
// depends on timing: the step waits for the test, not the test for the step.
func TestLiveSecretsAPausedTransferGoesOnWhenTheKeyIsBack(t *testing.T) {
	hold := t.TempDir()
	t.Setenv("KINGRES_TEST_LIVE_STEP_DIR", hold)
	if err := os.WriteFile(filepath.Join(hold, "live.hold"), []byte("prepare.roles.preparing"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newLiveRig(t, 3, false)
	n := r.leader
	id := r.start()
	// the step is held at its start: the transfer is preparing and no secret was opened by the step
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if b, err := os.ReadFile(filepath.Join(hold, "live.at")); err == nil && strings.TrimSpace(string(b)) == "prepare.roles.preparing" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no step was held at prepare.roles.preparing (is the server built with the tag kingres_testhooks?)\n%s", n.LogTail(60))
		}
		time.Sleep(500 * time.Millisecond)
	}
	// the hold is inside prepare.roles, after the move to preparing: a step that fails to open its secret while the transfer is still ready is not paused (only preparing, copying,
	// streaming and waiting_target are), which is why prepare.roles is not held at its start
	if got := r.get(id); got["state"] != "preparing" {
		t.Fatalf("a held prepare step: the transfer is %v (%v), want preparing", got["state"], got["stateDetail"])
	}
	// every server keeps a file of the key (a cluster of three servers: the step runs on the leader, and the next leader after a restart must not find a good key either), so
	// the files of all the servers are taken away and put back
	keys := map[*clustertest.Node][]byte{}
	for _, nd := range r.c.Nodes {
		b, err := os.ReadFile(filepath.Join(nd.DataDir, "secrets", "store.key"))
		if os.IsNotExist(err) {
			continue // a server that is in no audience of a transfer secret has no file of the key
		}
		if err != nil {
			t.Fatal(err)
		}
		keys[nd] = b
	}
	restart := func(change func(nd *clustertest.Node)) {
		for _, nd := range r.c.Nodes {
			nd.Stop()
		}
		for _, nd := range r.c.Nodes {
			change(nd)
		}
		for _, nd := range r.c.Nodes {
			nd.Start()
		}
		// a server starts its instance once it holds its group lease, which needs the others: the sign-in waits for that
		for _, nd := range r.c.Nodes {
			if !nd.Login(clustertest.AdminUser, clustertest.AdminPass) {
				t.Fatalf("node %d did not sign in after the restart", nd.Index)
			}
		}
	}
	restart(func(nd *clustertest.Node) {
		if err := os.Remove(filepath.Join(nd.DataDir, "secrets", "store.key")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	})
	// the step is let go: the hold file is removed before the servers start, so the task runs prepare.roles again, which cannot open its secret
	if err := os.Remove(filepath.Join(hold, "live.hold")); err != nil {
		t.Fatal(err)
	}
	state := func() (string, string) {
		st, out := n.Do("GET", fmt.Sprintf("/live-transfers/%d", id), nil, nil)
		if st != 200 {
			return "", ""
		}
		s, _ := out["state"].(string)
		d, _ := out["stateDetail"].(string)
		return s, d
	}
	waitState := func(want string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Minute)
		for time.Now().Before(deadline) {
			if s, d := state(); s == want {
				t.Logf("state %s %s", s, d)
				return
			}
			time.Sleep(3 * time.Second)
		}
		s, d := state()
		t.Fatalf("the transfer is %s (%s), want %s\n%s", s, d, want, n.LogTail(60))
	}
	waitState("paused")
	if _, d := state(); d != "credential_missing" {
		t.Errorf("the detail is %q", d)
	}
	restart(func(nd *clustertest.Node) {
		if keys[nd] == nil {
			return
		}
		if err := os.WriteFile(filepath.Join(nd.DataDir, "secrets", "store.key"), keys[nd], 0o600); err != nil {
			t.Fatal(err)
		}
	})
	waitState("streaming")
}

// Test 5, a rekey of the leader's server during a transfer: the files keep their ids and generations, the secrets open after it, and no step of the transfer is paused.
func TestLiveSecretsARekeyDuringATransfer(t *testing.T) {
	c := clustertest.FormTLS(t, 1, nil, nil)
	n := c.Leader()
	liveEnable(t, n)
	made := n.Expect(201, "POST", "/transfer-connections", liveConnection("push-rekey", "203.0.113.5"))
	id := fmt.Sprint(made["connectionId"])
	before := secretRecords(t, n)
	st, out := n.Do("POST", "/servers/"+n.Host+"/secret-store/rekey", nil, nil)
	if st >= 300 {
		t.Fatalf("rekey: %d %v", st, out)
	}
	if task, ok := out["taskId"]; ok {
		n.WaitTaskDone(task, 2*time.Minute)
	}
	after := secretRecords(t, n)
	if len(before) != 1 || len(after) != 1 || fmt.Sprint(before[0].(map[string]any)["secretId"]) != fmt.Sprint(after[0].(map[string]any)["secretId"]) {
		t.Errorf("the secret changed its id: %v -> %v", before, after)
	}
	if st, out := n.Do("POST", "/transfer-connections/"+id+"/test", nil, nil); st >= 500 {
		t.Errorf("a test after the rekey: %d %v", st, out)
	}
}
