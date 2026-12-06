// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package sysdb_test

import (
	"context"
	"testing"
)

// The exclusions of migrations 0048 and 0049 name the kind of the package run. The image run (cluster.upgrade.image) takes part in them exactly as the package run does: KX011 (a
// run for another target while the cluster is mixed) and KX012 (a wal.move, a staged memory.apply or a warmup.install against an unfinished upgrade, and the upgrade against a wal.move).
func TestTheImageRunTakesPartInTheExclusionsOfTheUpgrade(t *testing.T) {
	c := migratedDB(t)
	ctx := context.Background()
	const image = "cluster.upgrade.image"
	cases := []struct {
		name string
		have [][5]string // kind, state, subject type, subject id, input
		add  [5]string
		want string
	}{
		{"a wal.move against an unfinished image run", [][5]string{{image, "paused", "cluster", "upgrade", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, "KX012"},
		{"a staged memory.apply against an unfinished image run", [][5]string{{image, "running", "cluster", "upgrade", ""}}, [5]string{"memory.apply", "pending", "memory", "apply", `{"mode":"stage"}`}, "KX012"},
		{"a revert of a memory.apply against an image run", [][5]string{{image, "running", "cluster", "upgrade", ""}}, [5]string{"memory.apply", "pending", "memory", "apply", `{"mode":"revert"}`}, ""},
		{"a warmup.install against an unfinished image run", [][5]string{{image, "pending", "cluster", "upgrade", ""}}, [5]string{"warmup.install", "pending", "warmup", "database:shop", ""}, "KX012"},
		{"an image run against a running wal.move", [][5]string{{"wal.move", "running", "walmove", "s1", ""}}, [5]string{image, "pending", "cluster", "upgrade", ""}, "KX012"},
		{"an image run against a paused wal.move", [][5]string{{"wal.move", "paused", "walmove", "s1", ""}}, [5]string{image, "pending", "cluster", "upgrade", ""}, ""},
		{"a wal.move against a finished image run", [][5]string{{image, "done", "cluster", "upgrade", ""}}, [5]string{"wal.move", "pending", "walmove", "s1"}, ""},
		// one run of either kind at a time: the subject is the same
		{"a package run against an unfinished image run", [][5]string{{image, "paused", "cluster", "upgrade", ""}}, [5]string{"cluster.upgrade", "pending", "cluster", "upgrade", ""}, "23505"},
		{"an image run against an unfinished package run", [][5]string{{"cluster.upgrade", "paused", "cluster", "upgrade", ""}}, [5]string{image, "pending", "cluster", "upgrade", ""}, "23505"},
	}
	for _, tc := range cases {
		clearTasks(t, c)
		for _, h := range tc.have {
			in := h[4]
			if in == "" {
				in = "{}"
			}
			if err := addTask(c, h[0], h[1], h[2], h[3], in); err != nil {
				t.Fatalf("%s: setting up %v: %v", tc.name, h, err)
			}
		}
		in := tc.add[4]
		if in == "" {
			in = "{}"
		}
		if got := sqlstate(addTask(c, tc.add[0], tc.add[1], tc.add[2], tc.add[3], in)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	// KX011: while the cluster is mixed after an upgrade to 0.4.0, a run for another target is refused and a run for the same target is not, whatever its kind
	clearTasks(t, c)
	if _, err := c.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'mixed', target = '0.4.0', started_at = now()`); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"cluster.upgrade", image} {
		clearTasks(t, c)
		if got := sqlstate(addTask(c, kind, "pending", "cluster", "upgrade", `{"version":"0.4.1"}`)); got != "KX011" {
			t.Errorf("%s for another target while mixed: %q, want KX011", kind, got)
		}
		if got := sqlstate(addTask(c, kind, "pending", "cluster", "upgrade", `{"version":"0.4.0"}`)); got != "" {
			t.Errorf("%s for the same target while mixed: %q", kind, got)
		}
	}
	// the state does not depend on the kind: the other kinds that the state refuses are still refused
	clearTasks(t, c)
	if got := sqlstate(addTask(c, "config.restart", "pending", "config", "restart", "{}")); got != "KX010" {
		t.Errorf("config.restart while mixed: %q, want KX010", got)
	}
}
