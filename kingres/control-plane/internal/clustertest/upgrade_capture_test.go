// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// standbyRow is a row of kingres_cp.standby, and standbyTask a task of a kind standby.*, as the capture of a run that does not end shows them.
type standbyRow struct {
	ID, Group, Generation int64
	Server, Primary       string
	State                 string
	NeedsRebuild          bool
	Diverged              bool
	Updated               string
}

type standbyTask struct {
	ID                                 int64
	Kind, State, Step, Detail, Subject string
}

// formatStandbyCapture writes the rows and the tasks as lines, the groups in order, so that a log of a failed run says what each standby was doing.
func formatStandbyCapture(rows []standbyRow, tasks []standbyTask) string {
	var b strings.Builder
	fmt.Fprintf(&b, "standby rows (%d):\n", len(rows))
	for _, r := range rows {
		fmt.Fprintf(&b, "  group %d standby %d on %s (primary %s): state %s, needs_rebuild %v, diverged %v, generation %d, updated %s\n", r.Group, r.ID, r.Server, r.Primary, r.State, r.NeedsRebuild, r.Diverged, r.Generation, r.Updated)
	}
	fmt.Fprintf(&b, "standby tasks (%d):\n", len(tasks))
	for _, t := range tasks {
		fmt.Fprintf(&b, "  task %d %s on %s: %s, step %q, detail %q\n", t.ID, t.Kind, t.Subject, t.State, t.Step, t.Detail)
	}
	return b.String()
}

// captureStandbys reads the rows and the tasks from the system database of the leader.
func captureStandbys(c *clustertest.Cluster) (out string) {
	defer func() {
		if r := recover(); r != nil {
			out = fmt.Sprintf("the standby rows could not be read: %v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db := c.Leader().ServicePG("kingres_system")
	var rows []standbyRow
	rs, err := db.Query(ctx, `SELECT standby_id, group_id, generation, server_id, coalesce(primary_server, ''), state, needs_rebuild, coalesce(diverged, false), updated_at::text FROM kingres_cp.standby ORDER BY group_id, standby_id`)
	if err != nil {
		return "the standby rows could not be read: " + err.Error()
	}
	for rs.Next() {
		var r standbyRow
		if err := rs.Scan(&r.ID, &r.Group, &r.Generation, &r.Server, &r.Primary, &r.State, &r.NeedsRebuild, &r.Diverged, &r.Updated); err != nil {
			rs.Close()
			return "the standby rows could not be read: " + err.Error()
		}
		rows = append(rows, r)
	}
	rs.Close()
	var tasks []standbyTask
	ts, err := db.Query(ctx, `SELECT id, kind, state, subject_id, coalesce(progress->>'currentStep', ''), coalesce(to_jsonb(t)->>'detail', '') FROM kingres_cp.task t WHERE kind LIKE 'standby.%' ORDER BY id DESC LIMIT 20`)
	if err != nil {
		return formatStandbyCapture(rows, nil) + "the standby tasks could not be read: " + err.Error()
	}
	for ts.Next() {
		var k standbyTask
		if err := ts.Scan(&k.ID, &k.Kind, &k.State, &k.Subject, &k.Step, &k.Detail); err != nil {
			ts.Close()
			return formatStandbyCapture(rows, tasks) + "the standby tasks could not be read: " + err.Error()
		}
		tasks = append(tasks, k)
	}
	ts.Close()
	return formatStandbyCapture(rows, tasks)
}

func TestTheStandbyCaptureSaysWhatEachStandbyWasDoing(t *testing.T) {
	got := formatStandbyCapture(
		[]standbyRow{{ID: 4, Group: 0, Generation: 2, Server: "127.0.0.3", Primary: "127.0.0.2", State: "creating", NeedsRebuild: true, Updated: "2026-12-01 07:00:00+00"}},
		[]standbyTask{{ID: 9, Kind: "standby.create", State: "running", Step: "Copy", Detail: "Copying the primary of shard group 0", Subject: "0:127.0.0.3"}})
	for _, want := range []string{"standby rows (1)", "group 0 standby 4 on 127.0.0.3 (primary 127.0.0.2): state creating, needs_rebuild true, diverged false, generation 2", "standby tasks (1)", `task 9 standby.create on 0:127.0.0.3: running, step "Copy"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if empty := formatStandbyCapture(nil, nil); !strings.Contains(empty, "standby rows (0)") || !strings.Contains(empty, "standby tasks (0)") {
		t.Errorf("an empty capture: %q", empty)
	}
}
