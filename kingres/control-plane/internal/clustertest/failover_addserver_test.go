// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// ks001: after the automatic failover of a group's primary, adding a fourth server failed at "Register the server in every sharded database"
// with SQLSTATE KS001 (the catalog of a node was older than the sender's term).  The tests form three servers, fail a group over (the
// primary's server is killed and the leader fails it over on its own), and add a fourth server.

// foClusterSpare forms the first three of four started servers (the fourth is the spare that is added later) with the sharded database fo.
func foClusterSpare(t *testing.T, lease ...string) (*clustertest.Cluster, int, string) {
	t.Helper()
	port := pgtest.FreePort(t)
	t.Cleanup(func() { pgtest.ReleasePorts(port) })
	c := clustertest.New(t, 4)
	for _, nd := range c.Nodes {
		nd.Extra = append(append([]string{"-client-listen", fmt.Sprintf("%s:%d", nd.Host, port)}, lease...), standbyArgs...)
		nd.Start()
	}
	tokens := make([]string, len(c.Nodes))
	for i, nd := range c.Nodes {
		tokens[i] = nd.SetupToken()
	}
	leader := c.Leader()
	leader.InitCluster("multi")
	for i := 1; i < 3; i++ {
		nd := c.Nodes[i]
		if i == 1 {
			if st, body := nd.JoinFrom(leader, ""); st != http.StatusAccepted {
				t.Fatalf("join-cluster: %d %v\n%s", st, body, c.Dump())
			}
			nd.WaitSetup(8 * time.Minute)
		} else {
			st, body := leader.AddServer(nd, tokens[i], "")
			if st != http.StatusAccepted {
				t.Fatalf("add server: %d %v\n%s", st, body, c.Dump())
			}
			leader.WaitTaskDone(clustertest.TaskID(body), 8*time.Minute)
		}
		if !nd.Login(clustertest.AdminUser, clustertest.AdminPass) {
			t.Fatalf("the administrator cannot sign in on node %d\n%s", i, c.Dump())
		}
	}
	foPrepare(t, c, 3, port)
	return c, port, tokens[3]
}

// addSpare adds the fourth server and returns the task's final state and error.
func addSpare(t *testing.T, c *clustertest.Cluster, token string) (string, any) {
	t.Helper()
	leader := c.Leader()
	st, body := leader.AddServer(c.Nodes[3], token, "")
	if st != http.StatusAccepted {
		t.Fatalf("add server: %d %v", st, body)
	}
	b := leader.WaitTask(clustertest.TaskID(body), 8*time.Minute)
	return fmt.Sprint(b["state"]), b["error"]
}

// The control: a fourth server is added to a cluster that has had no failover.
func TestAddServerWithoutAFailoverRegistersItInEveryDatabase(t *testing.T) {
	c, _, token := foClusterSpare(t)
	if state, e := addSpare(t, c, token); state != "done" {
		t.Fatalf("the add ended %s: %v\n%s", state, e, c.Leader().LogTail(3000))
	}
}

// A group's primary is lost with its server and the leader fails it over; the fourth server is then added and registered in the catalog of fo.
func TestAddServerAfterTheAutomaticFailoverOfAGroup(t *testing.T) {
	c, _, token := foClusterSpare(t, "-lease-duration", "6s", "-lease-renew", "1s", "-lease-margin", "2s")
	leader := c.Leader()
	g, old, _ := foVictim(t, c)
	waitFacts(t, leader, g)
	autoEnable(t, leader, 1)
	time.Sleep(6 * time.Second)
	foKillServer(old)
	until(t, 6*time.Minute, "the automatic failover to end", func() bool {
		r := autoReports(t, leader, "automatic")
		return len(r) > 0 && (r[0]["outcome"] == "completed" || r[0]["outcome"] == "completedWithWarnings")
	})
	// The old server comes back (as the node of the cluster test does), then a server is added.
	old.Start()
	until(t, 3*time.Minute, "the old server answers", func() bool { return old.Login(clustertest.AdminUser, clustertest.AdminPass) })
	if state, e := addSpare(t, c, token); state != "done" {
		t.Fatalf("the add ended %s: %v\n%s", state, e, termLines(c))
	}
}

// termLines are the lines of the PostgreSQL logs of every server that speak of a catalog term, for the message of a failed test.
func termLines(c *clustertest.Cluster) string {
	var sb strings.Builder
	for _, n := range c.Nodes {
		_ = filepath.Walk(n.Dir, func(p string, fi os.FileInfo, err error) error {
			if err != nil || fi.IsDir() || !(strings.HasSuffix(p, ".log") || strings.Contains(filepath.ToSlash(p), "/log/") || strings.Contains(p, "postgresql")) || strings.HasSuffix(p, "kingresd.log") {
				return nil
			}
			fmt.Fprintf(&sb, "file %s\n", strings.TrimPrefix(p, n.Dir))
			b, _ := os.ReadFile(p)
			for _, l := range strings.Split(string(b), "\n") {
				if strings.Contains(l, "term") || strings.Contains(l, "KS001") {
					fmt.Fprintf(&sb, "node %d %s: %s\n", n.Index, strings.TrimPrefix(p, n.Dir), l)
				}
			}
			return nil
		})
	}
	return sb.String()
}
