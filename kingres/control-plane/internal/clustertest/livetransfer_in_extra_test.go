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
		t.Fatalf("the cutover does not name the key: %v", d)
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
