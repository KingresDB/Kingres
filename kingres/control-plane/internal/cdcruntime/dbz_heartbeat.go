// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"encoding/json"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// The heartbeat table of a Db2 mirror (decision P25-19, owner 2026-12-14). What a start frame and an observer session carry is HeartbeatSpec; what the preflight says about the
// table is heartbeatItems. The table is the administrator's own and nothing is made at the source by the product.

// ItemConnectorWritesDb2 names the acknowledgement of the heartbeat row: the connector updates one row of the administrator's table every few seconds. The runner refuses a start
// that names a heartbeat table without it.
const ItemConnectorWritesDb2 = "connector_writes:db2"

// Item codes of the heartbeat table of a Db2 mirror.
const (
	itemHeartbeatNotSet   = "heartbeat_not_set"
	itemHeartbeatMirrored = "source_not_ready:heartbeat_table_mirrored"
	itemHeartbeatUnread   = "source_not_ready:heartbeat_table_unread"
	itemHeartbeatMissing  = "source_not_ready:heartbeat_table_missing"
	itemHeartbeatColumns  = "source_not_ready:heartbeat_table_columns"
	itemHeartbeatCapture  = "source_not_ready:heartbeat_table_not_captured"
	itemHeartbeatRow      = "source_not_ready:heartbeat_row_missing"
	itemHeartbeatWritable = "source_not_ready:heartbeat_table_not_writable"
	heartbeatWritesText   = "The Db2 connector updates one row of the heartbeat table every few seconds, in a transaction of its own, so that the newest transaction of the source is delivered when the source is quiet; nothing else is written to the source."
	heartbeatNotSetText   = "This Db2 mirror has no heartbeat table. The Db2 connector ends a transaction only when the next one starts, so the newest transaction of a quiet source is not delivered, a snapshot of a quiet source does not end until a first change, and a cutover cannot verify the last transaction. Name a heartbeat table in the options of the mirror (heartbeatTable, with the acknowledgement connector_writes:db2)."
	heartbeatDDLIntroText = " The administrator of the source runs, as a user that may create tables and register capture: "
)

// HeartbeatSpec is the part of the properties of the runner (start frame and observer session) that the heartbeat table of a mirror adds: nil for a source that has none. The
// interval of the heartbeat of the connector becomes the interval of the mirror's own (a heartbeat row is also what moves the stream's position on a quiet source).
func HeartbeatSpec(kind string, opts json.RawMessage) map[string]any {
	if kind != "db2" {
		return nil
	}
	hb := cdcstore.HeartbeatOf(opts)
	if hb.Table == "" {
		return nil
	}
	return map[string]any{"heartbeatTable": hb.Table, "heartbeatSeconds": hb.Seconds}
}

// heartbeatWritesItem is the acknowledgement item of the heartbeat row (nil when the mirror names no heartbeat table).
func heartbeatWritesItem(hb cdcstore.Heartbeat) (cdcnative.Item, bool) {
	if hb.Table == "" {
		return cdcnative.Item{}, false
	}
	return cdcnative.Item{ID: ItemConnectorWritesDb2, Severity: cdcnative.SevAcknowledge, Text: heartbeatWritesText}, true
}

// heartbeatItems judges the facts that the runner read about the heartbeat table: the items of the report, with the statements the administrator of the source must run for
// each refusal. mirrored is the set of the mirror's tables (SCHEMA.TABLE as the source names them).
func heartbeatItems(hb cdcstore.Heartbeat, mirrored map[string]bool, got *cdcframe.HeartbeatTable) []cdcnative.Item {
	if hb.Table == "" {
		return []cdcnative.Item{{ID: itemHeartbeatNotSet, Severity: cdcnative.SevNote, Text: heartbeatNotSetText}}
	}
	items := []cdcnative.Item{}
	if it, ok := heartbeatWritesItem(hb); ok {
		items = append(items, it)
	}
	block := func(id, text string) {
		items = append(items, cdcnative.Item{ID: id, Severity: cdcnative.SevBlocker, Subject: hb.Table, Text: text})
	}
	ddl := heartbeatDDLIntroText + strings.Join(cdcstore.HeartbeatDDL(hb.Table), " ")
	switch {
	case mirrored[hb.Table]:
		block(itemHeartbeatMirrored, "The heartbeat table "+hb.Table+" is one of the tables of the mirror. The heartbeat table is never mirrored: name another table for it.")
	case got == nil:
		block(itemHeartbeatUnread, "The runner did not report on the heartbeat table "+hb.Table+".")
	case !got.Exists:
		block(itemHeartbeatMissing, "The heartbeat table "+hb.Table+" does not exist at the source (or is not a table)."+ddl)
	case !got.ColumnsOK:
		block(itemHeartbeatColumns, "The heartbeat table "+hb.Table+" must have the columns ID INTEGER and TS TIMESTAMP."+ddl)
	case !got.Captured || !got.DataCapture:
		block(itemHeartbeatCapture, "Capture is not on for the heartbeat table "+hb.Table+"."+heartbeatDDLIntroText+cdcstore.HeartbeatCaptureDDL(hb.Table))
	case !got.Seeded:
		block(itemHeartbeatRow, "The heartbeat table "+hb.Table+" has no row with ID 1, which the connector updates. "+heartbeatDDLIntroText+cdcstore.HeartbeatSeedDDL(hb.Table))
	case !got.Writable:
		why := ""
		if got.Detail != "" {
			why = " (" + got.Detail + ")"
		}
		block(itemHeartbeatWritable, "The connector's user cannot update the heartbeat table "+hb.Table+why+"."+heartbeatDDLIntroText+cdcstore.HeartbeatGrantDDL(hb.Table))
	}
	return items
}
