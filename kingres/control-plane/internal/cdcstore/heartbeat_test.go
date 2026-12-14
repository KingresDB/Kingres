// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHeartbeatOfReadsTheOptions(t *testing.T) {
	for _, c := range []struct {
		opts  string
		table string
		secs  int
	}{
		{``, "", 5},
		{`{}`, "", 5},
		{`{"acknowledge":["no_gtid"]}`, "", 5},
		{`{"heartbeatTable":"SRC.KINGRES_HB"}`, "SRC.KINGRES_HB", 5},
		{`{"heartbeatTable":"SRC.KINGRES_HB","heartbeatTableSeconds":2}`, "SRC.KINGRES_HB", 2},
		{`{"heartbeatTable":"src.hb"}`, "", 5}, // a name of a wrong shape is read as not set (the request refuses it)
		{`{"heartbeatTable":"SRC.HB","heartbeatTableSeconds":0}`, "SRC.HB", 5},
		{`{"heartbeatTable":"SRC.HB","heartbeatTableSeconds":301}`, "SRC.HB", 5},
		{`{"heartbeatTable":"SRC.HB","heartbeatTableSeconds":2.5}`, "SRC.HB", 5},
		{`{"heartbeatTable":"SRC.HB","heartbeatTableSeconds":"3"}`, "SRC.HB", 5},
	} {
		h := HeartbeatOf(json.RawMessage(c.opts))
		if h.Table != c.table || h.Seconds != c.secs {
			t.Errorf("%s: %+v, want %s/%d", c.opts, h, c.table, c.secs)
		}
	}
}

func TestCheckHeartbeatOptions(t *testing.T) {
	ok := func(kind, js string) {
		t.Helper()
		var o map[string]any
		_ = json.Unmarshal([]byte(js), &o)
		if m, r := CheckHeartbeatOptions(kind, o); m != "" {
			t.Errorf("%s %s: refused %s: %s", kind, js, m, r)
		}
	}
	bad := func(kind, js, member, in string) {
		t.Helper()
		var o map[string]any
		_ = json.Unmarshal([]byte(js), &o)
		m, r := CheckHeartbeatOptions(kind, o)
		if m != member || !strings.Contains(r, in) {
			t.Errorf("%s %s: got %q %q, want %s ... %s", kind, js, m, r, member, in)
		}
	}
	ok("db2", `{}`)
	ok("db2", `{"heartbeatTable":null}`)
	ok("db2", `{"heartbeatTable":"SRC.KINGRES_HB"}`)
	ok("db2", `{"heartbeatTable":"S1.H$_2#","heartbeatTableSeconds":300}`)
	ok("mysql", `{"acknowledge":["no_gtid"]}`)
	bad("oracle", `{"heartbeatTable":"SRC.HB"}`, OptHeartbeatTable, "only a Db2 source")
	bad("postgres", `{"heartbeatTableSeconds":3}`, OptHeartbeatSeconds, "only a Db2 source")
	bad("db2", `{"heartbeatTable":"src.hb"}`, OptHeartbeatTable, "SCHEMA.TABLE in upper case")
	bad("db2", `{"heartbeatTable":"HB"}`, OptHeartbeatTable, "SCHEMA.TABLE")
	bad("db2", `{"heartbeatTable":"A.B.C"}`, OptHeartbeatTable, "SCHEMA.TABLE")
	bad("db2", `{"heartbeatTable":"SRC.\"HB\""}`, OptHeartbeatTable, "SCHEMA.TABLE")
	bad("db2", `{"heartbeatTable":5}`, OptHeartbeatTable, "SCHEMA.TABLE")
	bad("db2", `{"heartbeatTable":"SRC.HB","heartbeatTableSeconds":0}`, OptHeartbeatSeconds, "from 1 to 300")
	bad("db2", `{"heartbeatTable":"SRC.HB","heartbeatTableSeconds":1.5}`, OptHeartbeatSeconds, "whole number")
	bad("db2", `{"heartbeatTableSeconds":4}`, OptHeartbeatSeconds, "no heartbeat table")
}

func TestHeartbeatDDLNamesTheTableAndTheCapture(t *testing.T) {
	d := HeartbeatDDL("SRC.KINGRES_HB")
	if len(d) != 4 || !strings.Contains(d[0], "CREATE TABLE SRC.KINGRES_HB (ID INTEGER NOT NULL PRIMARY KEY, TS TIMESTAMP NOT NULL)") || !strings.Contains(d[1], "VALUES (1,") ||
		!strings.Contains(d[2], "ASNCDC.ADDTABLE('SRC', 'KINGRES_HB')") || !strings.Contains(d[2], "'reinit'") || !strings.Contains(d[3], "GRANT SELECT, UPDATE ON SRC.KINGRES_HB") {
		t.Fatal(d)
	}
}
