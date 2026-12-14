// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcstore

import (
	"encoding/json"
	"fmt"
	"regexp"
)

// The heartbeat table of a Db2 mirror (design decision P25-19, owner 2026-12-14). The Db2 connector ends a transaction only when the next one starts, so the newest transaction
// of a quiet source is not delivered until another transaction of a captured table commits (and a quiet snapshot ends only after a first change). The administrator of the
// source makes a small table with capture on and names it in the options of the mirror; the connector writes one row to it every few seconds. The table is never mirrored,
// never counted as a writer of the cutover and never compared. The acknowledgement connector_writes:db2 says that the administrator knows the connector writes to the source.
const (
	// OptHeartbeatTable is the option that names the table, SCHEMA.TABLE in upper case (the names of an unquoted identifier of Db2).
	OptHeartbeatTable = "heartbeatTable"
	// OptHeartbeatSeconds is the option that names the interval of the row, in seconds.
	OptHeartbeatSeconds = "heartbeatTableSeconds"
	// DefaultHeartbeatSeconds is the interval when the mirror names none; it is also the time a last transaction waits for the row that delivers it.
	DefaultHeartbeatSeconds = 5
	MinHeartbeatSeconds     = 1
	MaxHeartbeatSeconds     = 300
)

var heartbeatTableShape = regexp.MustCompile(`^[A-Z][A-Z0-9_$#]{0,127}\.[A-Z][A-Z0-9_$#]{0,127}$`)

// Heartbeat is what the options of a mirror say about its heartbeat table; Table is empty when it has none.
type Heartbeat struct {
	Table   string
	Seconds int
}

// HeartbeatOf reads the heartbeat settings out of the options of a mirror (a value of a wrong shape is read as not set: CheckHeartbeatOptions refuses it at the request).
func HeartbeatOf(opts json.RawMessage) Heartbeat {
	var o map[string]any
	_ = json.Unmarshal(opts, &o)
	h := Heartbeat{Seconds: DefaultHeartbeatSeconds}
	if t, ok := o[OptHeartbeatTable].(string); ok && heartbeatTableShape.MatchString(t) {
		h.Table = t
	}
	if f, ok := o[OptHeartbeatSeconds].(float64); ok && f >= MinHeartbeatSeconds && f <= MaxHeartbeatSeconds && f == float64(int(f)) {
		h.Seconds = int(f)
	}
	return h
}

// CheckHeartbeatOptions says what is wrong with the heartbeat options of a request for a source of the given kind: the name of the member and the reason, or "" when all is well.
// Only a Db2 source has a heartbeat table; null (or no member) is "not set".
func CheckHeartbeatOptions(kind string, opts map[string]any) (member, reason string) {
	t, has := opts[OptHeartbeatTable]
	if has && t != nil {
		s, ok := t.(string)
		switch {
		case kind != "db2":
			return OptHeartbeatTable, "only a Db2 source has a heartbeat table"
		case !ok || !heartbeatTableShape.MatchString(s):
			return OptHeartbeatTable, "must be SCHEMA.TABLE in upper case (letters, digits, _, $ and #, each part starting with a letter)"
		}
	}
	if v, has := opts[OptHeartbeatSeconds]; has && v != nil {
		f, ok := v.(float64)
		if kind != "db2" {
			return OptHeartbeatSeconds, "only a Db2 source has a heartbeat table"
		}
		if !ok || f != float64(int(f)) || f < MinHeartbeatSeconds || f > MaxHeartbeatSeconds {
			return OptHeartbeatSeconds, fmt.Sprintf("must be a whole number of seconds from %d to %d", MinHeartbeatSeconds, MaxHeartbeatSeconds)
		}
		if t, _ := opts[OptHeartbeatTable].(string); t == "" {
			return OptHeartbeatSeconds, "names an interval but the mirror has no heartbeat table"
		}
	}
	return "", ""
}

// The statements the administrator of a Db2 source runs for the heartbeat table of the given name (SCHEMA.TABLE): make it, seed its one row, register capture for it, and let the
// connector's user update it. The statements are shown in the report of the preflight and in the guide.
func HeartbeatCreateDDL(table string) string {
	return "CREATE TABLE " + table + " (ID INTEGER NOT NULL PRIMARY KEY, TS TIMESTAMP NOT NULL);"
}

func HeartbeatSeedDDL(table string) string {
	return "INSERT INTO " + table + " (ID, TS) VALUES (1, CURRENT TIMESTAMP);"
}

// HeartbeatCaptureDDL registers capture for the table and has the capture program read the registration.
func HeartbeatCaptureDDL(table string) string {
	schema, name := SplitHeartbeat(table)
	return "CALL ASNCDC.ADDTABLE('" + schema + "', '" + name + "'); VALUES ASNCDC.ASNCDCSERVICES('reinit', 'asncdc');"
}

func HeartbeatGrantDDL(table string) string {
	return "GRANT SELECT, UPDATE ON " + table + " TO USER <the connector user>;"
}

// HeartbeatDDL is all of them, in the order they are run.
func HeartbeatDDL(table string) []string {
	return []string{HeartbeatCreateDDL(table), HeartbeatSeedDDL(table), HeartbeatCaptureDDL(table), HeartbeatGrantDDL(table)}
}

// SplitHeartbeat splits SCHEMA.TABLE.
func SplitHeartbeat(table string) (schema, name string) {
	for i := 0; i < len(table); i++ {
		if table[i] == '.' {
			return table[:i], table[i+1:]
		}
	}
	return table, ""
}
