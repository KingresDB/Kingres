// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"context"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// W-R1 of phase 20: a PRIMARY that is moved (a group without a standby: three servers and no standby anywhere, the move needs the acknowledgement of the
// outage), kingresd ends after the point of no return, and the machine comes back with the WAL device NOT mounted (kingresd of the node is started with
// no mount at the root, as after a reboot with a device that is late). The instance, whose pg_wal is a link below the root, must not start on an empty
// directory; when the device is mounted and kingresd is started again the local recovery finishes the move and the primary is started by the lease
// manager's path, with every acknowledged row.

func TestWalMoveOfAPrimaryRestartedWithTheDeviceLate(t *testing.T) {
	wmRequire(t)
	port := pgtest.FreePort(t)
	t.Cleanup(func() { pgtest.ReleasePorts(port) })
	lease := []string{"-lease-duration", "12s", "-lease-renew", "2s", "-lease-margin", "3s"}
	c := clustertest.FormEach(t, 3, func(n *clustertest.Node) []string {
		return append(append([]string{"-client-listen", fmt.Sprintf("%s:%d", n.Host, port)}, lease...), standbyArgs...)
	}, func(leader *clustertest.Node) {
		leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"defaultReplicaCount": 0})
	})
	leader := c.Leader()
	mkRole(t, leader, foUser, foPass, "kingres_admin")
	body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "fo", "sharding": map[string]any{"enabled": true, "bucketCount": 16}})
	leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(readFile(t, leader.DataDir, "pki", "ca.crt"))
	ctx := context.Background()
	sc := leader.ServicePG("fo")
	for _, q := range []string{`CREATE TABLE items (id bigint PRIMARY KEY, val text)`, `GRANT ALL ON SCHEMA public TO ` + foUser} {
		if _, err := sc.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	body = leader.Expect(202, "PUT", "/databases/fo/schemas/public/tables/items/distribution", map[string]any{"method": "hash", "distributionColumn": "id"})
	leader.WaitTaskDone(clustertest.TaskID(body), 3*time.Minute)
	if _, err := sc.Exec(ctx, `GRANT SELECT, INSERT, UPDATE, DELETE ON items TO `+foUser); err != nil {
		t.Fatal(err)
	}
	_ = sc.Close(ctx)

	victim := c.Nodes[1]
	prim, _ := primaryOf(t, leader)
	g := -1
	for id, host := range prim {
		if host == victim.Host {
			g = id
		}
	}
	if g < 1 {
		t.Fatalf("the victim runs no primary of a group that is not the map group: %v", prim)
	}
	w := startFoWriters(c.Nodes, port, pool)
	until(t, time.Minute, "rows acknowledged before the move", func() bool { return w.count() > 40 })
	if st, b := leader.Do("PATCH", "/warmup/settings", map[string]any{"enabled": true, "walMove": map[string]any{"enabled": true, "orphanMinutes": 2}}, nil); st != 200 {
		t.Fatalf("switching the WAL move on: %d %v", st, b)
	}
	m := wmEnv{c: c, port: port, leader: leader, old: victim, w: w, e: swEnv{c: c, port: port, pool: pool, leader: leader, g: g, w: w}}

	// the move of the primary: cut after the point of no return
	victim.SetFaults(fault.Spec{WalMoveExitPoint: "before:starting"})
	st, resp := leader.DoThroughRestart("POST", "/servers/"+victim.Host+"/wal-directory/move",
		map[string]any{"directory": wmRoot, "acknowledgeDowntime": true, "acknowledgePrimaryOutage": true}, nil)
	if st != 202 {
		t.Fatalf("moveWalDirectory of a primary: %d %v", st, resp)
	}
	id := clustertest.TaskID(resp)
	if !victim.WaitExit(5 * time.Minute) {
		t.Fatalf("kingresd of the victim did not end at before:starting:\n%s", m.walLog())
	}

	// the machine comes back with the device not mounted: kingresd refuses to start the local instance on a WAL directory that is not there, ends with
	// that reason (the unit starts it again every few seconds until the device is mounted), and nothing runs on the empty root
	os.Setenv("KW_NO_WALMOUNT", "1")
	victim.Heal()
	victim.StartForExit()
	exited := victim.WaitExit(2 * time.Minute)
	os.Unsetenv("KW_NO_WALMOUNT")
	if !exited {
		t.Fatalf("kingresd started with the WAL device not mounted and did not end:\n%s", m.walLog())
	}
	if lg := victim.Log(); !strings.Contains(lg, "the WAL directory is not recognised") || !strings.Contains(lg, "the device may not be mounted") {
		t.Errorf("kingresd did not say why it ended: %s", victim.LogTail(1500))
	} else {
		t.Log("kingresd ended: the WAL directory is not recognised (the device may not be mounted)")
	}
	if lg := victim.Log(); strings.Contains(lg, "finishedLocally") {
		t.Log("the local recovery had finished the move before the start of the instance was refused")
	}

	// the device is there again
	victim.Start()
	runs := func() (bool, string) {
		st, ds := victim.Do("GET", "/this-server/instances", nil, nil)
		if st == 401 {
			victim.Login(clustertest.AdminUser, clustertest.AdminPass)
			st, ds = victim.Do("GET", "/this-server/instances", nil, nil)
		}
		if st != 200 {
			return false, fmt.Sprint("status ", st)
		}
		l, _ := ds["items"].([]any)
		for _, it := range l {
			im := it.(map[string]any)
			if im["serverId"] == victim.Host && im["role"] == "primary" && im["state"] == "running" {
				return true, ""
			}
		}
		return false, fmt.Sprint(l)
	}
	deadline := time.Now().Add(5 * time.Minute)
	for {
		ok, what := runs()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			_, tb := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil)
			t.Fatalf("the primary of group %d does not run on the victim after the device was mounted: %s\nthe task: %v\n%s", g, what, tb, m.walLog())
		}
		time.Sleep(10 * time.Second)
	}
	if b := foWaitTask(t, leader, id, 15*time.Minute, "done", "failed", "paused"); b["state"] == "paused" {
		if st, r := leader.Do("POST", fmt.Sprintf("/tasks/%v/resume", id), nil, nil); st >= 300 {
			t.Logf("resume: %d %v", st, r)
		}
		b = foWaitTask(t, leader, id, 15*time.Minute, "done", "failed")
		t.Logf("the task after the resume: %v %v", b["state"], b["error"])
	} else {
		t.Logf("the task: %v %v", b["state"], b["error"])
	}
	for id, lt := range m.layout(t) {
		if !strings.HasPrefix(lt, wmRoot+"/") {
			t.Errorf("instance %d: the WAL is %q, want a directory below %s", id, lt, wmRoot)
		}
	}
	before := w.count()
	until(t, 3*time.Minute, "writes after the primary came back ("+w.lastError()+")", func() bool { return w.count() > before+20 })
	acked := w.Stop()
	for _, n := range c.Nodes {
		have := foReadIDs(t, n, port, pool)
		for rid := range acked {
			if !have[rid] {
				t.Errorf("acknowledged row %d is missing when read through %s", rid, n.Host)
				break
			}
		}
	}
	if t.Failed() {
		t.Logf("victim log: %s", m.walLog())
	}
}
