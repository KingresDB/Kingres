// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fault"
)

// halfMadeStandbyDirs lists the standby instance directories of the node that have no marker file: what a creation that was cut off at "dir-made" leaves.
func halfMadeStandbyDirs(n *clustertest.Node) []string {
	var out []string
	entries, _ := os.ReadDir(filepath.Join(n.DataDir, "instances"))
	for _, e := range entries {
		if id, err := strconv.Atoi(e.Name()); err != nil || id < 100 {
			continue
		}
		if _, err := os.Stat(filepath.Join(n.DataDir, "instances", e.Name(), "kingresd-instance.json")); err != nil {
			out = append(out, e.Name())
		}
	}
	return out
}

// The process of a server ends in the middle of the creation of a standby on it, at each point the creation passes (the fault standbyCopyExitPoint of the
// tests), and starts again: the reconcile of the standbys makes the standby again and every group ends with all of its standbys streaming. "dir-made" is the
// point at which the directory exists and has no marker: before the fix every retry was refused with "instance already exists" and the standby stayed
// creating for good (the hang of TestUpgradeUnderAWriteLoad on PostgreSQL 19 in the 0.3.0 gate).
func TestAStandbyCreationCutOffAtEachPointIsMadeAgain(t *testing.T) {
	for _, point := range []string{"dir-made", "marked", "copying"} {
		t.Run(point, func(t *testing.T) {
			c := formStandbys(t, 3, 1)
			for _, n := range c.Nodes {
				n.SetFaults(fault.Spec{StandbyCopyExitPoint: point})
			}
			c.Leader().Expect(200, "PATCH", "/settings/cluster", map[string]any{"defaultReplicaCount": 2})
			var victims []*clustertest.Node
			deadline := time.Now().Add(5 * time.Minute)
			for len(victims) == 0 {
				for _, n := range c.Nodes {
					if n.WaitExit(500 * time.Millisecond) {
						victims = append(victims, n)
					}
				}
				if time.Now().After(deadline) {
					t.Fatal("no server ended at the fault point within 5 minutes")
				}
			}
			for _, n := range c.Nodes {
				n.Heal()
			}
			if point == "dir-made" {
				found := false
				for _, v := range victims {
					found = found || len(halfMadeStandbyDirs(v)) > 0
				}
				if !found {
					t.Fatal("the cut-off left no directory without a marker; the case of the defect was not produced")
				}
			}
			for _, v := range victims {
				v.Start()
				v.Login(clustertest.AdminUser, clustertest.AdminPass)
			}
			leader := c.Leader()
			until(t, 8*time.Minute, "every group to have two streaming standbys", func() bool {
				top := topology(t, leader)
				if len(top) != len(c.Nodes) {
					return false
				}
				for _, v := range top {
					if len(v) != 2 || streamingCount(v) != 2 {
						return false
					}
				}
				return true
			})
			for _, v := range victims {
				if d := halfMadeStandbyDirs(v); len(d) > 0 {
					t.Errorf("node %d still has standby directories without a marker: %v", v.Index, d)
				}
			}
		})
	}
}
