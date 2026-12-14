// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

func TestHeartbeatSpecIsOnlyForADb2MirrorThatNamesATable(t *testing.T) {
	opts := json.RawMessage(`{"heartbeatTable":"SRC.KINGRES_HB","heartbeatTableSeconds":3,"acknowledge":["connector_writes:db2"]}`)
	want := map[string]any{"heartbeatTable": "SRC.KINGRES_HB", "heartbeatTableSeconds": 3}
	if got := HeartbeatSpec("db2", opts); !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if got := HeartbeatSpec("db2", json.RawMessage(`{"heartbeatTable":"SRC.KINGRES_HB"}`)); got["heartbeatTableSeconds"] != 5 {
		t.Fatalf("the default interval is five seconds: %v", got)
	}
	for _, k := range []string{"mysql", "mariadb", "sqlserver", "oracle", "postgres"} {
		if HeartbeatSpec(k, opts) != nil {
			t.Errorf("%s has no heartbeat table", k)
		}
	}
	if HeartbeatSpec("db2", json.RawMessage(`{}`)) != nil || HeartbeatSpec("db2", nil) != nil {
		t.Error("no table named, nothing to send")
	}
}

func TestMirrorAcksCarryTheDb2Acknowledgement(t *testing.T) {
	m := cdcstore.Mirror{Options: []byte(`{"acknowledge":["connector_writes:db2","type:SRC.ITEMS.LABEL:codepage"]}`)}
	if got, want := MirrorAcks(m), []string{"connector_writes:db2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

func hbOK() *cdcframe.HeartbeatTable {
	return &cdcframe.HeartbeatTable{Table: "SRC.KINGRES_HB", Exists: true, ColumnsOK: true, DataCapture: true, Captured: true, Seeded: true, Writable: true}
}

func ids(items []cdcnative.Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID+"/"+it.Severity)
	}
	return out
}

func TestHeartbeatItems(t *testing.T) {
	hb := cdcstore.Heartbeat{Table: "SRC.KINGRES_HB", Seconds: 5}
	mirrored := map[string]bool{"SRC.ORDERS": true}
	// no table: a note that says what a Db2 mirror without one cannot do
	none := heartbeatItems(cdcstore.Heartbeat{Seconds: 5}, mirrored, nil)
	if len(none) != 1 || none[0].ID != "heartbeat_not_set" || none[0].Severity != cdcnative.SevNote || !strings.Contains(none[0].Text, "newest transaction") {
		t.Fatalf("%+v", none)
	}
	// a good table: only the acknowledgement of the connector's write, with the code the runner asks for
	good := heartbeatItems(hb, mirrored, hbOK())
	if len(good) != 1 || good[0].Severity != cdcnative.SevAcknowledge || cdcnative.AckCode(good[0].ID, good[0].Subject) != "connector_writes:db2" {
		t.Fatalf("%+v", good)
	}
	for _, c := range []struct {
		name  string
		got   func() *cdcframe.HeartbeatTable
		code  string
		inTxt []string
	}{
		{"unread", func() *cdcframe.HeartbeatTable { return nil }, itemHeartbeatUnread, nil},
		{"missing", func() *cdcframe.HeartbeatTable { return &cdcframe.HeartbeatTable{} }, itemHeartbeatMissing,
			[]string{"CREATE TABLE SRC.KINGRES_HB (ID INTEGER NOT NULL PRIMARY KEY, TS TIMESTAMP NOT NULL);", "ASNCDC.ADDTABLE('SRC', 'KINGRES_HB')", "GRANT SELECT, UPDATE ON SRC.KINGRES_HB"}},
		{"columns", func() *cdcframe.HeartbeatTable { h := hbOK(); h.ColumnsOK = false; return h }, itemHeartbeatColumns, []string{"ID INTEGER and TS TIMESTAMP", "CREATE TABLE"}},
		{"not captured", func() *cdcframe.HeartbeatTable { h := hbOK(); h.Captured = false; return h }, itemHeartbeatCapture, []string{"CALL ASNCDC.ADDTABLE('SRC', 'KINGRES_HB')", "'reinit'"}},
		{"no data capture", func() *cdcframe.HeartbeatTable { h := hbOK(); h.DataCapture = false; return h }, itemHeartbeatCapture, []string{"ASNCDC.ADDTABLE"}},
		{"no row", func() *cdcframe.HeartbeatTable { h := hbOK(); h.Seeded = false; return h }, itemHeartbeatRow, []string{"INSERT INTO SRC.KINGRES_HB (ID, TS) VALUES (1, CURRENT TIMESTAMP);"}},
		{"not writable", func() *cdcframe.HeartbeatTable { h := hbOK(); h.Writable = false; h.Detail = "SQL0551N"; return h }, itemHeartbeatWritable, []string{"SQL0551N", "GRANT SELECT, UPDATE ON SRC.KINGRES_HB TO USER"}},
	} {
		items := heartbeatItems(hb, mirrored, c.got())
		var blocker *cdcnative.Item
		for i := range items {
			if items[i].Severity == cdcnative.SevBlocker {
				blocker = &items[i]
			}
		}
		if blocker == nil || blocker.ID != c.code || blocker.Subject != "SRC.KINGRES_HB" {
			t.Errorf("%s: %v", c.name, ids(items))
			continue
		}
		for _, s := range c.inTxt {
			if !strings.Contains(blocker.Text, s) {
				t.Errorf("%s: the refusal does not say %q: %s", c.name, s, blocker.Text)
			}
		}
	}
	// the heartbeat table is never one of the mirror's tables (it would be compared and counted)
	mir := heartbeatItems(hb, map[string]bool{"SRC.KINGRES_HB": true}, hbOK())
	if len(mir) != 2 || mir[1].ID != itemHeartbeatMirrored || mir[1].Severity != cdcnative.SevBlocker {
		t.Fatalf("%v", ids(mir))
	}
	// a report with a refusal is a report with a blocker, so the mirror cannot start
	var r cdcnative.Report
	r.Items = heartbeatItems(hb, mirrored, &cdcframe.HeartbeatTable{})
	r.Finish()
	if b, _ := r.Blockers(); b != 1 {
		t.Fatalf("blockers %d", b)
	}
}
