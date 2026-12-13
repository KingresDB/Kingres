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
)

// TestLiveTransferIncomingRefusesAFunctionOfTheDenyList: a CHECK of the source that calls set_config (it could leave the role that the applier switched to) is a
// blocker of the preview and refuses the start (review C1).
func TestLiveTransferIncomingRefusesAFunctionOfTheDenyList(t *testing.T) {
	f := newIncomingFixture(t)
	f.sx("CREATE TABLE public.evil (id int PRIMARY KEY, v text, CONSTRAINT leave_role CHECK (set_config('role', 'none', true) <> 'x'))")
	f.sx("ALTER TABLE public.evil OWNER TO puller")
	if !f.leader.Login("inuser", "IN-Passw0rd-user-1") {
		t.Fatal("login")
	}
	body := map[string]any{"databaseName": "landed", "connectionId": f.conn}
	pv := f.leader.Expect(200, "POST", "/live-transfers/incoming/preview", body)
	if !strings.Contains(fmt.Sprint(pv["report"]), "function_not_allowed:set_config") || strings.Contains(fmt.Sprint(pv["report"]), "canStart:true") {
		t.Fatalf("the preview does not name the function: %v", pv["report"])
	}
	out := f.leader.Expect(422, "POST", "/live-transfers/incoming", body)
	t.Logf("start refused: %v", out)
	f.leader.Login(clustertest.AdminUser, clustertest.AdminPass)
}

// TestLiveTransferIncomingLedgerPauseAndNotValidKey: a table is marked as a ledger table and becomes one at the finish; the transfer is paused and resumed in the
// stream; a foreign key whose rows the source violates stops the cutover and is accepted by name, so it stays NOT VALID.
func TestLiveTransferIncomingLedgerPauseAndNotValidKey(t *testing.T) {
	ctx := context.Background()
	f := newIncomingFixture(t)
	f.sx("CREATE TABLE public.lg (id int PRIMARY KEY, v text)")
	f.sx("INSERT INTO public.lg SELECT g, 'l' || g FROM generate_series(1, 40) g")
	f.sx("ALTER TABLE public.lg OWNER TO puller")
	// an orphan row that the foreign key of ib does not accept: written with the triggers off, as a restore does
	f.sx("SET session_replication_role = replica")
	f.sx("INSERT INTO public.ib VALUES (999, 99999, 'orphan')")
	f.sx("SET session_replication_role = origin")
	if !f.leader.Login("inuser", "IN-Passw0rd-user-1") {
		t.Fatal("login")
	}
	tables := []any{
		map[string]any{"schema": "public", "name": "ia", "kind": "local"}, map[string]any{"schema": "public", "name": "ib", "kind": "local"},
		map[string]any{"schema": "public", "name": "sq", "kind": "local"}, map[string]any{"schema": "public", "name": "lg", "kind": "local", "ledger": "append_only"}}
	body := map[string]any{"databaseName": "landed", "connectionId": f.conn, "tables": tables}
	f.leader.Expect(422, "POST", "/live-transfers/incoming", body) // the ledger table needs its acknowledgement
	body["acknowledge"] = []string{"ledger_restart"}
	out := f.leader.Expect(201, "POST", "/live-transfers/incoming", body)
	id := int64(out["transferId"].(float64))
	f.leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	f.leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	f.wait(id, 8*time.Minute, "streaming")

	// a member of the requesting role inherits CONNECT on the private database and is refused all the same (review M3)
	if _, err := f.c.Nodes[0].ServicePG("postgres").Exec(ctx, "CREATE ROLE inmember LOGIN PASSWORD 'Mem-Passw0rd-1' IN ROLE inuser"); err != nil {
		t.Fatal(err)
	}
	defer f.c.Nodes[0].ServicePG("postgres").Exec(context.Background(), "DROP ROLE IF EXISTS inmember")
	if mc, err := f.c.Nodes[0].PG(ctx, "inmember", "Mem-Passw0rd-1", privateNameOf(t, f.c, id)); err == nil {
		_ = mc.Close(ctx)
		t.Error("a member of the requesting role can log in to the private database")
	}
	// the member must go before the cutover: the cutover refuses a role that has a member that can log in and act as it
	if _, err := f.c.Nodes[0].ServicePG("postgres").Exec(ctx, "DROP ROLE inmember"); err != nil {
		t.Fatal(err)
	}

	// pause: the stream stops and the slot stays; changes made meanwhile are applied after the resume
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/pause", id), nil)
	f.wait(id, time.Minute, "paused")
	f.leader.Expect(409, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "the writers of the source are stopped", "verification": "counts", "acknowledgeLedgerRestart": true})
	f.sx("INSERT INTO public.lg SELECT g, 'late' || g FROM generate_series(41, 60) g")
	f.sx("UPDATE public.ia SET v = 'while_paused' WHERE id < 20")
	if f.sourceLeft() < 2 {
		t.Error("the slot and the publication must stay while the transfer is paused")
	}
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/resume", id), nil)
	f.wait(id, time.Minute, "streaming")
	f.leader.Expect(409, "POST", fmt.Sprintf("/live-transfers/%d/resume", id), nil) // not paused any more

	cut := func(extra map[string]any) {
		b := map[string]any{"confirm": "the writers of the source are stopped", "verification": "counts", "acknowledgeLedgerRestart": true}
		for k, v := range extra {
			b[k] = v
		}
		f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), b)
	}
	// without the ledger acknowledgement the cutover is refused
	f.leader.Expect(422, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "the writers of the source are stopped", "verification": "counts"})
	cut(nil)
	// the orphan row makes the foreign key fail: the transfer stays in the cutover and says which key
	deadline := time.Now().Add(5 * time.Minute)
	var d any
	for time.Now().Before(deadline) {
		d = f.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)["stateDetail"]
		if strings.Contains(fmt.Sprint(d), "foreign_key_violation") {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if !strings.Contains(fmt.Sprint(d), "foreign_key_violation: ib_a_id_fkey") {
		t.Fatalf("the cutover does not name the key: %v\nreport: %v\n%s", d, f.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d/report", id), nil), f.leader.LogTail(6000))
	}
	// the keys exist on the target now and the stream runs again: a parent deleted after its child must not break the key (review H4)
	f.sx("DELETE FROM public.ib WHERE id = 2")
	f.sx("DELETE FROM public.ia WHERE id = 2")
	cut(map[string]any{"acknowledge": []string{"not_valid_constraints:ib_a_id_fkey"}})
	done := f.wait(id, 10*time.Minute, "finished")
	if !strings.Contains(fmt.Sprint(done["stateDetail"]), "not_valid_constraints: ib_a_id_fkey") {
		t.Errorf("the end does not say which key stays NOT VALID: %v", done["stateDetail"])
	}
	n := f.c.Nodes[0].ServicePG("landed")
	var valid bool
	if err := n.QueryRow(ctx, "SELECT convalidated FROM pg_constraint WHERE conname = 'ib_a_id_fkey'").Scan(&valid); err != nil || valid {
		t.Errorf("the key must exist and be NOT VALID: %v %v", valid, err)
	}
	var ledger int
	if err := n.QueryRow(ctx, "SELECT count(*) FROM kingres.ledger_table WHERE relid = 'public.lg'::regclass").Scan(&ledger); err != nil || ledger != 1 {
		t.Errorf("lg is not a ledger table: %d %v", ledger, err)
	}
	var rows int
	if err := n.QueryRow(ctx, "SELECT count(*) FROM public.lg").Scan(&rows); err != nil || rows != 60 {
		t.Errorf("lg has %d rows: %v", rows, err)
	}
	var gone int
	if err := n.QueryRow(ctx, "SELECT count(*) FROM public.ia WHERE id = 2").Scan(&gone); err != nil || gone != 0 {
		t.Errorf("the parent that was deleted after its child is still there: %d %v", gone, err)
	}
	var v string
	if err := n.QueryRow(ctx, "SELECT v FROM public.ia WHERE id = 5").Scan(&v); err != nil || v != "while_paused" {
		t.Errorf("a change made while the transfer was paused did not arrive: %q %v", v, err)
	}
}

// TestLiveTransferIncomingLeaderRestartInTheStream: the process of the leader is killed in the middle of the stream, the source goes on writing, and the server is started
// again; the stream resumes from the progress row (a replay is dropped, nothing is skipped) and the cutover verifies by checksums that the cluster equals the source.
func TestLiveTransferIncomingLeaderRestartInTheStream(t *testing.T) {
	ctx := context.Background()
	f := newIncomingFixture(t)
	id := f.start()
	f.wait(id, 8*time.Minute, "streaming")
	f.sx("INSERT INTO public.ia SELECT g, g % 5, 'a' || g FROM generate_series(301, 600) g")
	f.sx("UPDATE public.ia SET v = 'u1' WHERE id BETWEEN 1 AND 100")
	f.leader.Kill()
	f.sx("INSERT INTO public.ia SELECT g, g % 5, 'b' || g FROM generate_series(601, 900) g")
	f.sx("DELETE FROM public.ib WHERE id > 40")
	f.sx("UPDATE public.ia SET v = 'u2' WHERE id BETWEEN 50 AND 150")
	f.leader.Start()
	until(t, 3*time.Minute, "the restarted server to take a sign-in", func() bool { return f.leader.Login(clustertest.AdminUser, clustertest.AdminPass) })
	// the sign-in of the requesting role is held in the memory of the server only: after a restart the cutover needs it again
	until(t, time.Minute, "the requesting role to sign in again", func() bool { return f.leader.Login("inuser", "IN-Passw0rd-user-1") })
	f.leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	f.sx("INSERT INTO public.ia SELECT g, g % 5, 'c' || g FROM generate_series(901, 1000) g")
	f.wait(id, 5*time.Minute, "streaming")
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "the writers of the source are stopped", "verification": "checksums"})
	f.wait(id, 10*time.Minute, "finished")
	var want, got string
	if err := f.sc.QueryRow(ctx, finishStateQ).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Nodes[0].ServicePG("landed").QueryRow(ctx, finishStateQ).Scan(&got); err != nil || got != want {
		t.Fatalf("the data differs after the restart:\nsource  %s\ncluster %s (%v)", want, got, err)
	}
}

// TestLiveTransferIncomingSequenceOfADistributedTable: a serial column of a distributed table: after the finish the sequence on every node is ahead of the source's and of
// the largest value of the column, so the next insert gets a new value.
func TestLiveTransferIncomingSequenceOfADistributedTable(t *testing.T) {
	ctx := context.Background()
	f := newIncomingFixture(t)
	f.sx("CREATE TABLE public.dq (id serial PRIMARY KEY, v text)")
	f.sx("INSERT INTO public.dq (v) SELECT 'd' || g FROM generate_series(1, 500) g")
	f.sx("SELECT nextval('public.dq_id_seq') FROM generate_series(1, 100)") // the sequence is ahead of the column
	f.sx("ALTER TABLE public.dq OWNER TO puller")
	f.sx("ALTER SEQUENCE public.dq_id_seq OWNER TO puller")
	if !f.leader.Login("inuser", "IN-Passw0rd-user-1") {
		t.Fatal("login")
	}
	tables := []any{
		map[string]any{"schema": "public", "name": "ia", "kind": "local"}, map[string]any{"schema": "public", "name": "ib", "kind": "local"},
		map[string]any{"schema": "public", "name": "sq", "kind": "local"},
		map[string]any{"schema": "public", "name": "dq", "kind": "distributed", "distribution": map[string]any{"column": "id", "bucketCount": 12}}}
	out := f.leader.Expect(201, "POST", "/live-transfers/incoming", map[string]any{"databaseName": "landed", "connectionId": f.conn, "tables": tables})
	id := int64(out["transferId"].(float64))
	f.leader.Login(clustertest.AdminUser, clustertest.AdminPass)
	f.wait(id, 8*time.Minute, "streaming")
	f.sx("INSERT INTO public.dq (v) SELECT 'late' || g FROM generate_series(1, 20) g")
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "the writers of the source are stopped", "verification": "counts"})
	f.wait(id, 10*time.Minute, "finished")
	var srcLast int64
	if err := f.sc.QueryRow(ctx, "SELECT last_value FROM public.dq_id_seq").Scan(&srcLast); err != nil {
		t.Fatal(err)
	}
	rc, err := f.c.Nodes[0].PG(ctx, "inuser", "IN-Passw0rd-user-1", "landed")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close(ctx)
	seen := map[int64]bool{}
	for i := 0; i < 30; i++ {
		var v int64
		if err := rc.QueryRow(ctx, "INSERT INTO public.dq (v) VALUES ('new') RETURNING id").Scan(&v); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
		if v <= srcLast || seen[v] {
			t.Fatalf("the new id %d is not past the source's last value %d, or repeats", v, srcLast)
		}
		seen[v] = true
	}
	var n int
	if err := rc.QueryRow(ctx, "SELECT count(*) FROM public.dq").Scan(&n); err != nil || n != 550 {
		t.Errorf("rows: %d %v", n, err)
	}
}

// TestLiveTransferIncomingThroughTheCLI: the operator's commands against a running server, as the requesting role: preview, start with the digest, report, pause, resume,
// cutover and the finish. The test only watches through the CLI; the cluster is checked with SQL at the end.
func TestLiveTransferIncomingThroughTheCLI(t *testing.T) {
	ctx := context.Background()
	f := newIncomingFixture(t)
	home := t.TempDir()
	r := &cliRun{t: t, home: home, vars: map[string]string{
		"KINGRES_CONFIG":  filepath.Join(home, "cli.json"),
		"KINGRES_URL":     "https://" + f.leader.RestAddr(),
		"KINGRES_CA_FILE": filepath.Join(f.leader.Dir, "public.crt"),
	}}
	r.vars["KINGRES_PASSWORD"] = "IN-Passw0rd-user-1"
	r.ok("login", "--user", "inuser")
	delete(r.vars, "KINGRES_PASSWORD")
	conn := fmt.Sprint(f.conn)

	prev := r.json("live-transfer", "preview-incoming", "landed", "--connection", conn)
	digest := fmt.Sprint(prev["report"].(map[string]any)["digest"])
	if digest == "" || digest == "<nil>" {
		t.Fatalf("the preview has no digest: %v", prev)
	}
	started := r.json("live-transfer", "start-incoming", "landed", "--connection", conn, "--preflight-digest", digest)
	id := fmt.Sprint(int64(started["transferId"].(float64)))

	state := func() string {
		return fmt.Sprint(r.json("live-transfer", "show", id)["state"])
	}
	until(t, 8*time.Minute, "the transfer to stream", func() bool { return state() == "streaming" })
	rep := r.json("live-transfer", "report", id)
	if tabs, ok := rep["tables"].([]any); !ok || len(tabs) != 3 {
		t.Errorf("the report names %v tables", rep["tables"])
	}
	r.ok("live-transfer", "pause", id)
	until(t, time.Minute, "the transfer to pause", func() bool { return state() == "paused" })
	r.ok("live-transfer", "resume", id)
	until(t, time.Minute, "the transfer to stream again", func() bool { return state() == "streaming" })
	f.sx("INSERT INTO public.ia VALUES (5001, 1, 'by_cli')")
	if code, _, _ := r.do("live-transfer", "cutover", id); code == 0 {
		t.Error("a cutover without the confirmation must be refused")
	}
	r.ok("live-transfer", "cutover", id, "--confirm", "the writers of the source are stopped")
	until(t, 10*time.Minute, "the transfer to finish", func() bool { return state() == "finished" })
	var v string
	if err := f.c.Nodes[0].ServicePG("landed").QueryRow(ctx, "SELECT v FROM public.ia WHERE id = 5001").Scan(&v); err != nil || v != "by_cli" {
		t.Errorf("the last change did not arrive: %q %v", v, err)
	}
}

// TestLiveTransferIncomingQuietRecheckBeforeTheFinish: the cutover proved the level, then a writer of the source was not stopped (review M5). The finish is held before its
// first step. A transaction that is open and wrote makes the finish refuse with writers_active and wait (the transfer stays finishing, nothing is final, the slot stays); when
// that transaction commits, the changes are above the level, the transfer goes back to the cutover, the stream applies them, and the cutover asked again ends with the data equal.
func TestLiveTransferIncomingQuietRecheckBeforeTheFinish(t *testing.T) {
	ctx := context.Background()
	hold := t.TempDir()
	t.Setenv("KINGRES_TEST_LIVE_STEP_DIR", hold)
	f := newIncomingFixture(t)
	id := f.start()
	f.wait(id, 8*time.Minute, "streaming")
	if err := os.WriteFile(filepath.Join(hold, "live.hold"), []byte("in.fin.quiet"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "the writers of the source are stopped", "verification": "counts"})
	until(t, 8*time.Minute, "the finish to reach its first step", func() bool {
		b, err := os.ReadFile(filepath.Join(hold, "live.at"))
		return err == nil && strings.TrimSpace(string(b)) == "in.fin.quiet"
	})
	// the writer that was not stopped: a transaction that wrote and is still open
	wc := f.src.admin("srcdb")
	defer wc.Close(ctx)
	if _, err := wc.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := wc.Exec(ctx, "INSERT INTO public.ia VALUES (9001, 1, 'late')"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(hold, "live.hold")); err != nil {
		t.Fatal(err)
	}
	until(t, 3*time.Minute, "the finish to refuse with writers_active", func() bool {
		cur := f.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)
		if cur["state"] == "finished" {
			t.Fatalf("the finish went through with an open writer: %v", cur)
		}
		return cur["state"] == "finishing" && fmt.Sprint(cur["stateDetail"]) == "writers_active"
	})
	if n := f.dbCount("landed"); n != 0 {
		t.Fatalf("the final database exists on %d servers although the finish was refused", n)
	}
	if n := f.sourceLeft(); n == 0 {
		t.Fatal("the slot of the source is gone although the finish was refused")
	}
	// the writer commits: its changes are above the level, so the transfer goes back to the cutover
	if _, err := wc.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	until(t, 3*time.Minute, "the transfer to go back to the cutover", func() bool {
		cur := f.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)
		if cur["state"] == "finished" {
			t.Fatalf("the finish went through with changes above the level: %v", cur)
		}
		return cur["state"] == "cutover" && fmt.Sprint(cur["stateDetail"]) == "writers_active"
	})
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/cutover", id), map[string]any{"confirm": "the writers of the source are stopped", "verification": "checksums"})
	f.wait(id, 10*time.Minute, "finished")
	var want, got string
	if err := f.sc.QueryRow(ctx, finishStateQ).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Nodes[0].ServicePG("landed").QueryRow(ctx, finishStateQ).Scan(&got); err != nil || got != want {
		t.Fatalf("the late change was lost:\nsource  %s\ncluster %s (%v)", want, got, err)
	}
}
