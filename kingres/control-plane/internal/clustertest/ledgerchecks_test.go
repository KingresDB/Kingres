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

// Phase 18 task 1 on real servers: the check anchors of a verification and the scheduled audit of the publication (design ledger-phase7.md,
// step 20). Two servers are two shard groups of one database with a published ledger, anchored at a WORM store (the fake store of the tests).

// publishedAndAnchored forms the cluster, publishes the database and anchors its newest aggregate checkpoint at a WORM target on the fake store.
func publishedAndAnchored(t *testing.T, db string, s3 *fakeS3) *pubCluster {
	t.Helper()
	p := formPublishing(t, db)
	leader, follower := p.c.Nodes[0], p.c.Nodes[1]
	until(t, 90*time.Second, "both servers to be listed", func() bool { return len(leader.Servers()) == 2 })
	ledgerTable(t, leader, db, "t0", 4)
	ledgerTable(t, follower, db, "t1", 4)
	p.startPublishing(t)
	leader.Expect(201, "POST", "/databases/"+db+"/ledger/digests", nil)
	until(t, 3*time.Minute, "the chain logs and the aggregate to be published", func() bool {
		n, agg := 0, 0
		for _, l := range publicationLogs(t, leader) {
			if l.Kind == "chain" && l.Size > 0 {
				n++
			}
			if l.Kind == "aggregate" && l.Size > 0 {
				agg++
			}
		}
		return n == 2 && agg == 1
	})
	if s3 != nil {
		anchorOne(t, p, db, s3, 1)
	}
	return p
}

// tamperTile changes one byte of a level-0 tile of a log of the database behind the system database's guard and returns the function that puts it back.
func tamperTile(t *testing.T, n *clustertest.Node, db string) (restore func()) {
	t.Helper()
	ctx := context.Background()
	c := n.ServicePG("kingres_system")
	defer func() { _ = c.Close(ctx) }()
	var logID, idx int64
	var width int
	var orig []byte
	if err := c.QueryRow(ctx, `SELECT log_id, idx, width, data FROM kingres_cp.ledger_tile WHERE level = 0
		AND log_id IN (SELECT log_id FROM kingres_cp.ledger_log WHERE database_name = $1 AND kind = 'chain') ORDER BY log_id, idx LIMIT 1`, db).Scan(&logID, &idx, &width, &orig); err != nil {
		t.Fatal(err)
	}
	set := func(data []byte) {
		cc := n.ServicePG("kingres_system")
		defer func() { _ = cc.Close(ctx) }()
		for _, q := range []string{`ALTER TABLE kingres_cp.ledger_tile DISABLE TRIGGER USER`} {
			if _, err := cc.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		if _, err := cc.Exec(ctx, `UPDATE kingres_cp.ledger_tile SET data = $1 WHERE log_id = $2 AND level = 0 AND idx = $3 AND width = $4`, data, logID, idx, width); err != nil {
			t.Fatal(err)
		}
		if _, err := cc.Exec(ctx, `ALTER TABLE kingres_cp.ledger_tile ENABLE TRIGGER USER`); err != nil {
			t.Fatal(err)
		}
	}
	bad := append([]byte(nil), orig...)
	bad[0] ^= 1
	set(bad)
	return func() { set(orig) }
}

func anchorsReportOf(t *testing.T, n *clustertest.Node, db string, task map[string]any) map[string]any {
	t.Helper()
	page := n.Expect(200, "GET", fmt.Sprintf("/databases/%s/ledger/check-reports?kind=anchors&taskId=%v", db, int64(clustertest.TaskID(task).(float64))), nil)
	rs := items(t, page)
	if len(rs) != 1 {
		t.Fatalf("the reports of the task: %v", page)
	}
	// the single report answers the same
	one := n.Expect(200, "GET", fmt.Sprintf("/databases/%s/ledger/check-reports/%v", db, int64(rs[0]["id"].(float64))), nil)
	if one["result"] != rs[0]["result"] || one["kind"] != "anchors" || one["source"] != "task" {
		t.Fatalf("the report by id: %v", one)
	}
	return one
}

func itemProblems(it map[string]any) string {
	var cs []string
	for _, p := range anyList(it["problems"]) {
		cs = append(cs, fmt.Sprint(asMap(p)["code"]))
	}
	return strings.Join(cs, ",")
}

func TestLedgerAnchorsCheckAnswersWithEvidenceAndFindsWhatWasAltered(t *testing.T) {
	s3 := newFakeS3()
	defer s3.close()
	p := publishedAndAnchored(t, "anch_db", s3)
	leader := p.c.Nodes[0]
	base := "/databases/anch_db/ledger/verifications"
	check := func() (map[string]any, map[string]any) {
		task := leader.Expect(202, "POST", base, map[string]any{"scope": "full", "checks": []string{"chain", "anchors"}})
		done := leader.WaitTask(clustertest.TaskID(task), 4*time.Minute)
		return done, anchorsReportOf(t, leader, "anch_db", task)
	}

	// an intact anchor: the task is done, and the answer is evidence (which checkpoint, which anchor, what was compared), not unsupported_operation
	done, rep := check()
	if done["state"] != "done" {
		t.Fatalf("the check of an intact anchor: %v", done)
	}
	doc := asMap(rep["anchors"])
	its := anyList(doc["items"])
	if rep["result"] != "ok" || len(its) != 1 || len(anyList(doc["notProved"])) == 0 {
		t.Fatalf("the report: %v", rep)
	}
	it := asMap(its[0])
	checked := fmt.Sprint(it["checked"])
	if it["kind"] != "worm" || it["result"] != "ok" || it["anchorId"] == nil || it["aggregateSize"].(float64) < 1 || it["digest"] == "" ||
		!strings.Contains(checked, "read back from the store") || !strings.Contains(checked, "now stored in the publication") {
		t.Fatalf("the evidence of the anchor: %v", it)
	}

	// the object at the store is changed: a difference, the task fails and the report names it
	var key string
	s3.mu.Lock()
	for k := range s3.objects {
		if strings.HasSuffix(k, ".note") {
			key = k
		}
	}
	v := s3.objects[key][0]
	good := append([]byte(nil), v.body...)
	v.body = append([]byte("X"), v.body[1:]...)
	s3.mu.Unlock()
	done, rep = check()
	e, _ := done["error"].(map[string]any)
	if done["state"] != "failed" || !strings.Contains(fmt.Sprint(e["message"]), "check of the anchors found") || rep["result"] != "failed" ||
		!strings.Contains(itemProblems(asMap(anyList(asMap(rep["anchors"])["items"])[0])), "worm_object_changed") {
		t.Fatalf("an object that was changed: %v / %v", done, rep)
	}
	s3.mu.Lock()
	v.body = good
	s3.mu.Unlock()

	// the checkpoint of the publication was altered after it was anchored
	ctx := context.Background()
	c := leader.ServicePG("kingres_system")
	defer func() { _ = c.Close(ctx) }()
	var aggLog, size int64
	var note []byte
	if err := c.QueryRow(ctx, `SELECT l.log_id, k.size, k.note FROM kingres_cp.ledger_log l JOIN kingres_cp.ledger_anchor a ON a.log_id = l.log_id
		JOIN kingres_cp.ledger_checkpoint k ON k.log_id = l.log_id AND k.size = a.size WHERE l.database_name = 'anch_db' AND l.kind = 'aggregate' ORDER BY k.size DESC LIMIT 1`).Scan(&aggLog, &size, &note); err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitN(string(note), "\n", 4)
	root := []byte(lines[2])
	if root[0] == 'A' {
		root[0] = 'B'
	} else {
		root[0] = 'A'
	}
	lines[2] = string(root)
	altered := []byte(strings.Join(lines, "\n"))
	for _, q := range []string{`ALTER TABLE kingres_cp.ledger_checkpoint DISABLE TRIGGER USER`} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	set := func(n []byte) {
		if _, err := c.Exec(ctx, `UPDATE kingres_cp.ledger_checkpoint SET note = $1 WHERE log_id = $2 AND size = $3`, n, aggLog, size); err != nil {
			t.Fatal(err)
		}
	}
	set(altered)
	done, rep = check()
	if done["state"] != "failed" || rep["result"] != "failed" ||
		!strings.Contains(itemProblems(asMap(anyList(asMap(rep["anchors"])["items"])[0])), "checkpoint_mismatch") {
		t.Fatalf("a checkpoint that was altered: %v / %v", done, rep)
	}
	set(note)
	if _, err := c.Exec(ctx, `ALTER TABLE kingres_cp.ledger_checkpoint ENABLE TRIGGER USER`); err != nil {
		t.Fatal(err)
	}
	if done, rep = check(); done["state"] != "done" || rep["result"] != "ok" {
		t.Fatalf("after the checkpoint was put back: %v / %v", done, rep)
	}

	// the store cannot be reached: the offline part is checked, the read-back is not, and the answer is incomplete, never ok
	s3.close()
	done, rep = check()
	its = anyList(asMap(rep["anchors"])["items"])
	if done["state"] != "done" || rep["result"] != "incomplete" || len(its) != 1 || asMap(its[0])["result"] != "incomplete" ||
		!strings.Contains(itemProblems(asMap(its[0])), "worm_not_fetched") || len(anyList(asMap(its[0])["checked"])) == 0 {
		t.Fatalf("a store that cannot be reached: %v / %v", done, rep)
	}
}

func TestLedgerPublicationAuditRaisesTheAlertWhenThePublicationIsAltered(t *testing.T) {
	p := publishedAndAnchored(t, "aud_db", nil)
	leader := p.c.Nodes[0]
	openAlert := func(kind string) map[string]any {
		for _, a := range items(t, leader.Expect(200, "GET", "/alerts?state=open&limit=200", nil)) {
			if a["kind"] == kind {
				return a
			}
		}
		return nil
	}
	state := func() map[string]any {
		a := leader.Expect(200, "GET", "/ledger/publication/audit", nil)
		for _, d := range anyList(a["databases"]) {
			if m := asMap(d); m["databaseName"] == "aud_db" {
				return m
			}
		}
		return nil
	}
	// the first cycle starts by itself and ends with an intact publication
	until(t, 4*time.Minute, "the first audit to end", func() bool { s := state(); return s != nil && s["lastResult"] == "ok" })
	rep := leader.Expect(200, "GET", fmt.Sprintf("/databases/aud_db/ledger/check-reports/%v", int64(state()["lastReportId"].(float64))), nil)
	logs := anyList(asMap(rep["publication"])["logs"])
	if rep["kind"] != "publication" || rep["source"] != "scheduled" || len(logs) != 3 || asMap(logs[0])["blocksCompared"].(float64) < 1 {
		t.Fatalf("the report of the first audit: %v", rep)
	}
	if openAlert("ledgerPublicationAltered") != nil {
		t.Fatal("an alert on an intact publication")
	}

	// a tile is changed behind the guard; "audit now" finds it, raises a critical alert and the report names the log
	restore := tamperTile(t, leader, "aud_db")
	run := leader.Expect(200, "POST", "/ledger/publication/audit/runs", map[string]any{})
	if run["runRequestedAt"] == nil {
		t.Errorf("the request is not recorded: %v", run)
	}
	until(t, 4*time.Minute, "the audit to find the changed tile", func() bool { s := state(); return s != nil && s["lastResult"] == "failed" })
	a := openAlert("ledgerPublicationAltered")
	if a == nil || a["severity"] != "critical" || asMap(a["subject"])["databaseName"] != "aud_db" {
		t.Fatalf("the alert: %v", a)
	}
	rep = leader.Expect(200, "GET", fmt.Sprintf("/databases/aud_db/ledger/check-reports/%v", int64(state()["lastReportId"].(float64))), nil)
	found := false
	for _, l := range anyList(asMap(rep["publication"])["logs"]) {
		if m := asMap(l); m["finding"] == "altered" && strings.Contains(fmt.Sprint(m["problems"]), "tiles_altered") {
			found = true
		}
	}
	if rep["source"] != "requested" || rep["result"] != "failed" || !found {
		t.Fatalf("the report of the audit that found it: %v", rep)
	}
	if s := state(); s["altered"].(float64) != 1 {
		t.Errorf("the state: %v", s)
	}

	// put back: the audit finds the log intact, and the finding stays (it is sticky), with its critical alert, until an administrator acknowledges it
	restore()
	prevStart := fmt.Sprint(state()["lastStartedAt"])
	leader.Expect(200, "POST", "/ledger/publication/audit/runs", map[string]any{})
	until(t, 4*time.Minute, "the audit after the restore to end", func() bool {
		s := state()
		return s != nil && fmt.Sprint(s["lastStartedAt"]) != prevStart && s["state"] == "idle"
	})
	if s := state(); s["lastResult"] != "failed" || s["altered"].(float64) != 1 || openAlert("ledgerPublicationAltered") == nil {
		t.Fatalf("a clean audit cleared an altered finding: %v", s)
	}
	rep = leader.Expect(200, "GET", fmt.Sprintf("/databases/aud_db/ledger/check-reports/%v", int64(state()["lastReportId"].(float64))), nil)
	if !strings.Contains(fmt.Sprint(rep["publication"]), "altered_unacknowledged") {
		t.Errorf("the report does not say why it is still failed: %v", rep)
	}
	if st, _ := leader.Do("POST", "/databases/aud_db/ledger/publication/audit/acknowledge", map[string]any{"reason": ""}, nil); st != 400 {
		t.Errorf("an acknowledgement without a reason: %d", st)
	}
	leader.Expect(200, "POST", "/databases/aud_db/ledger/publication/audit/acknowledge", map[string]any{"reason": "the tile was put back from the backup"})
	until(t, 4*time.Minute, "the audit after the acknowledgement to find the log intact", func() bool {
		s := state()
		return s != nil && s["lastResult"] == "ok" && s["altered"].(float64) == 0 && s["state"] == "idle"
	})
	until(t, time.Minute, "the alert to be resolved", func() bool { return openAlert("ledgerPublicationAltered") == nil })
	if st, _ := leader.Do("POST", "/databases/aud_db/ledger/publication/audit/acknowledge", map[string]any{"reason": "again"}, nil); st != 409 {
		t.Errorf("an acknowledgement with nothing to acknowledge: %d", st)
	}

	// the checkpoints of a chain log are deleted behind the guard (a wiped publication): an earlier audit verified them, so this is altered, not "empty"
	ctx := context.Background()
	c := leader.ServicePG("kingres_system")
	defer func() { _ = c.Close(ctx) }()
	for _, q := range []string{`ALTER TABLE kingres_cp.ledger_checkpoint DISABLE TRIGGER USER`,
		`DELETE FROM kingres_cp.ledger_checkpoint WHERE log_id = (SELECT min(log_id) FROM kingres_cp.ledger_log WHERE database_name = 'aud_db' AND kind = 'chain')`,
		`ALTER TABLE kingres_cp.ledger_checkpoint ENABLE TRIGGER USER`} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	prevStart = fmt.Sprint(state()["lastStartedAt"])
	leader.Expect(200, "POST", "/ledger/publication/audit/runs", map[string]any{})
	until(t, 4*time.Minute, "the audit to find the wiped checkpoints", func() bool {
		s := state()
		return s != nil && fmt.Sprint(s["lastStartedAt"]) != prevStart && s["state"] == "idle"
	})
	if s := state(); s["lastResult"] != "failed" || s["altered"].(float64) != 1 || openAlert("ledgerPublicationAltered") == nil {
		t.Fatalf("a wiped publication is not altered: %v", s)
	}
	rep = leader.Expect(200, "GET", fmt.Sprintf("/databases/aud_db/ledger/check-reports/%v", int64(state()["lastReportId"].(float64))), nil)
	if !strings.Contains(fmt.Sprint(rep["publication"]), "checkpoint_missing") {
		t.Errorf("the report: %v", rep)
	}

	// the settings and the audit of the requests
	if st, _ := leader.Do("PATCH", "/ledger/publication/audit", map[string]any{"intervalSeconds": 10}, nil); st != 400 {
		t.Errorf("an interval out of range: %d", st)
	}
	au := leader.Expect(200, "PATCH", "/ledger/publication/audit", map[string]any{"intervalSeconds": 600, "enabled": false})
	if au["intervalSeconds"].(float64) != 600 || au["enabled"] != false {
		t.Errorf("the settings: %v", au)
	}
	ev := leader.Expect(200, "GET", "/audit?action=acknowledgeLedgerPublicationAlteration&limit=10", nil)
	if len(items(t, ev)) < 1 {
		t.Errorf("the requests of an audit are not in the audit log: %v", ev)
	}
}
