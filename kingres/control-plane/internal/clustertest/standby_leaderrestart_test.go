// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// copyHost returns the node whose data directory a running pg_basebackup copies into (the server of the new standby), or nil (its arguments name a directory below the data directory of a node).
func copyHost(c *clustertest.Cluster) *clustertest.Node {
	out, err := exec.Command("ps", "-eo", "args").Output()
	if err != nil {
		return nil
	}
	for _, l := range strings.Split(string(out), "\n") {
		if !strings.Contains(l, "pg_basebackup") {
			continue
		}
		for _, n := range c.Nodes {
			if strings.Contains(l, n.DataDir) {
				return n
			}
		}
	}
	return nil
}

// standbyState reads what the stuck case is judged from: the standby records and the tasks of the standbys, from every server whose catalogue answers.
func standbyState(t *testing.T, c *clustertest.Cluster) string {
	var b strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, n := range c.Nodes {
		if !n.Running() {
			continue
		}
		conn := n.ServicePG("kingres_system")
		rows, err := conn.Query(ctx, `SELECT id, kind, state, coalesce(lease_holder,''), lease_epoch, (lease_expires_at - clock_timestamp())::text, progress::text, coalesce(error::text, '') FROM kingres_cp.task ORDER BY id`)
		if err == nil {
			for rows.Next() {
				var id, epoch int64
				var kind, state, holder, prog, errText string
				_ = prog
				var left *string
				if rows.Scan(&id, &kind, &state, &holder, &epoch, &left, &prog, &errText) == nil {
					fmt.Fprintf(&b, "node %d: task %d %s %s holder %q epoch %d lease left %s error %s\n", n.Index, id, kind, state, holder, epoch, deref(left), errText)
				}
			}
			rows.Close()
		}
		rows, err = conn.Query(ctx, `SELECT standby_id, group_id, server_id, state, port, slot_name FROM kingres_cp.standby ORDER BY standby_id`)
		if err == nil {
			for rows.Next() {
				var id, g, port int
				var srv, state, slot string
				if rows.Scan(&id, &g, &srv, &state, &port, &slot) == nil {
					fmt.Fprintf(&b, "node %d: standby %d group %d on %s state %s port %d slot %q\n", n.Index, id, g, srv, state, port, slot)
				}
			}
			rows.Close()
		}
		break
	}
	return b.String()
}

// A leader that restarts while a standby is being copied does not leave the standby in the state creating for good: the task of the standbys is taken
// over and the copy is made again. The restart is a stop or a kill of kingresd at the moment the copy runs.
func TestAStandbyCopyIsTakenOverWhenAServerRestartsMidCopy(t *testing.T) {
	for _, tc := range []struct {
		name               string
		hard, host, noData bool
	}{{"leader-stop", false, false, false}, {"leader-kill", true, false, false}, {"host-stop", false, true, false}, {"host-kill", true, true, false}, {"host-kill-no-data", true, true, true}} {
		name, hard := tc.name, tc.hard
		t.Run(name, func(t *testing.T) {
			c := formStandbys(t, 3, 1)
			leader := c.Leader()
			// Ballast in the primary of the map group (about 300 MB), so that its copy takes long enough to be met by the poll below and cannot finish between two polls.
			if _, err := leader.ServicePG("postgres").Exec(context.Background(), `CREATE TABLE ballast AS SELECT i, repeat('x', 1000) AS pad FROM generate_series(1, 300000) i`); err != nil {
				t.Fatal(err)
			}
			leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"defaultReplicaCount": 2})
			var victim *clustertest.Node
			copyDeadline := time.Now().Add(3 * time.Minute)
			for victim = copyHost(c); victim == nil; victim = copyHost(c) {
				if time.Now().After(copyDeadline) {
					t.Fatal("no copy ran within 3 minutes")
				}
				time.Sleep(100 * time.Millisecond)
			}
			if !tc.host {
				victim = leader
			}
			t.Logf("a copy runs; the leader is restarted (%s)", name)
			if hard {
				victim.Kill()
			} else {
				victim.Stop()
			}
			time.Sleep(2 * time.Second)
			if tc.noData {
				dropCopiedData(t, victim)
			}
			victim.Start()
			victim.Login(clustertest.AdminUser, clustertest.AdminPass)
			deadline := time.Now().Add(6 * time.Minute)
			for {
				top := topology(t, leader)
				ok := len(top) == len(c.Nodes)
				for _, v := range top {
					if len(v) != 2 || streamingCount(v) != 2 {
						ok = false
					}
				}
				if ok {
					return
				}
				if time.Now().After(deadline) {
					break
				}
				time.Sleep(2 * time.Second)
			}
			t.Logf("the state after the wait:\n%s", standbyState(t, c))
			for _, n := range c.Nodes {
				n.DumpGoroutines()
			}
			for _, n := range c.Nodes {
				t.Logf("log of node %d:\n%s", n.Index, n.LogTail(20000))
			}
			t.Fatal("the standbys were not streaming 6 minutes after the restart of the leader")
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

// dropCopiedData deletes the data directory of every unfinished copy (the directory that carries the mark of one) of the node, as pg_basebackup does itself when it ends on SIGTERM ("removing the data
// directory"): what is left is the directory of the instance with its marks and no data directory.
func dropCopiedData(t *testing.T, n *clustertest.Node) {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(n.DataDir, "instances"))
	dropped := 0
	for _, e := range entries {
		if id, err := strconv.Atoi(e.Name()); err != nil || id < 100 {
			continue
		}
		if _, err := os.Stat(filepath.Join(n.DataDir, "instances", e.Name(), "kingres-copy-unfinished")); err != nil {
			continue // a finished standby
		}
		if err := os.RemoveAll(filepath.Join(n.DataDir, "instances", e.Name(), "pgdata")); err != nil {
			t.Fatal(err)
		}
		dropped++
	}
	if dropped == 0 {
		t.Fatalf("node %d has no copy in progress", n.Index)
	}
}
