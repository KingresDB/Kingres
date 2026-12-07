// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// T3, T13 and T29 on the closure of phase 23, with the fault points of the closure (fault.Spec ClosureHoldPoint and ClosureExitPoint; design section 26). WRITTEN, NOT RUN:
// the points are the names of the closure steps ("closure:door:after", "closure:quiet:after", "closure:copy:before", "closure:copy:after",
// "closure:open:before"); the first run settles the message that a refused client gets and how long the startup scan takes after a restart.

var closurePoints = []string{"closure:door:after", "closure:quiet:after", "closure:copy:before", "closure:copy:after", "closure:open:before"}

// T3: while the closure is held at a point, a role that is not the service role cannot connect to the database (the limit is 0 from the door on), the service role can until the
// copy, the closure record exists, and when the hold ends the task finishes and the database accepts clients again with the limit it had.
func TestClosureHeldAtEachPointRefusesClientsAndReleases(t *testing.T) {
	for _, point := range closurePoints {
		t.Run(point, func(t *testing.T) {
			c, leader := csReady(t)
			_ = c
			mkRole(t, leader, "cs_client", "Client-Passw0rd-1", "kingres_readonly")
			leader.SetFaults(fault.Spec{ClosureHoldPoint: point, ClosureHoldMaxSeconds: 300})
			name := "cs_held_" + fmt.Sprint(time.Now().UnixNano()%100000)
			out := leader.Expect(202, "POST", "/databases/"+csDB+"/clone", csCloneBody(name))
			until(t, 5*time.Minute, "the closure record while the task is held at "+point, func() bool { return csClosures(t, leader) > 0 })
			// Give the task a moment to reach the hold (the record exists from its first step).
			time.Sleep(5 * time.Second)
			ctx := context.Background()
			if cn, err := leader.PG(ctx, "cs_client", "Client-Passw0rd-1", csDB); err == nil {
				_ = cn.Close(ctx)
				t.Errorf("a client could connect to the database held at %s", point)
			} else {
				t.Logf("the client's message at %s: %v", point, err)
			}
			leader.Heal() // the file changes: the hold ends
			res := leader.WaitTask(out["id"], 20*time.Minute)
			if res["state"] != "done" {
				t.Fatalf("the clone ended %v: %v", res["state"], res["error"])
			}
			until(t, 2*time.Minute, "no closure record after the clone", func() bool { return csClosures(t, leader) == 0 })
			csInvariant(t, leader, csDB)
			csInvariant(t, leader, name)
			if cn, err := leader.PG(ctx, "cs_client", "Client-Passw0rd-1", csDB); err != nil {
				t.Errorf("the source did not take clients again after the clone: %v", err)
			} else {
				_ = cn.Close(ctx)
			}
		})
	}
}

// T13 for the closure: the process of the leader ends at each point of the closure of a clone, and when it is back the startup scan (or the resume of the task) puts the
// database back: it takes clients, no closure record stays, no private database stays when the clone did not finish, and the invariant of the accounts holds.
func TestClosureCutByTheLeaderEndingAtEachPoint(t *testing.T) {
	for _, point := range closurePoints {
		t.Run(point, func(t *testing.T) {
			c, leader := csReady(t)
			leader.SetFaults(fault.Spec{ClosureExitPoint: point})
			name := "cs_cut_" + fmt.Sprint(time.Now().UnixNano()%100000)
			st, out := leader.Do("POST", "/databases/"+csDB+"/clone", csCloneBody(name), nil)
			until(t, 5*time.Minute, "the leader's kingresd to end at "+point, func() bool {
				s, _ := leader.Do("GET", "/healthz", nil, nil)
				return s != 200
			})
			leader.Kill()
			leader.Heal()
			leader.Start()
			leader.Login(clustertest.AdminUser, clustertest.AdminPass)
			t.Logf("the request answered %d %v before the process ended", st, out)
			until(t, 10*time.Minute, "the source open after the restart", func() bool {
				s, _ := leader.Do("POST", "/query", map[string]any{"database": csDB, "sql": "SELECT 1"}, nil)
				return s == 200
			})
			until(t, 10*time.Minute, "no closure record after the restart", func() bool { return csClosures(t, leader) == 0 })
			csInvariant(t, leader, csDB)
			// A clone that was cut and did not finish leaves no private database; one that finished is whole.
			made := false
			for _, d := range items(t, leader.Expect(200, "GET", "/databases", nil)) {
				if n, _ := d["name"].(string); n == name {
					made = true
				}
			}
			if made {
				csInvariant(t, leader, name)
			} else {
				until(t, 5*time.Minute, "no private database left", func() bool { return len(csPrivateDatabases(t, c)) == 0 })
			}
		})
	}
}
