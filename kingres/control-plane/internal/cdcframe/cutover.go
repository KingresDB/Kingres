// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcframe

import (
	"encoding/json"
	"fmt"
)

// The frames of the cutover (design section 4, `Verify`, `Count` and `Rows`, and section 6). All are answers to an Observe request of an observer session (read only):
// `catalog` and `writers` with the matching `what`, and `count` and `rows` to an Observe frame that carries a Verify. The shapes were agreed with the runner's writer in the
// notes of p25run4.

// The further things Observe can ask for.
const (
	ObserveCatalog = "catalog"
	ObserveWriters = "writers"
	ObserveVerify  = "verify"
)

// VerifySpec is the read of one table for the verification (Level counts: no row frames; keys: the key columns; checksums: every column).
type VerifySpec struct {
	Table   string   `json:"table"`
	Columns []string `json:"columns"`
	Level   string   `json:"level"`
	MaxMBps int      `json:"maxMBps,omitempty"`
}

// CatalogFK is a foreign key of the source. Child and referenced tables are written "schema.table".
type CatalogFK struct {
	Name       string   `json:"name"`
	Table      string   `json:"table"`
	Columns    []string `json:"columns"`
	RefTable   string   `json:"refTable"`
	RefColumns []string `json:"refColumns"`
	OnDelete   string   `json:"onDelete"`
	OnUpdate   string   `json:"onUpdate"`
	Enforced   bool     `json:"enforced"`
}

// CatalogSeq is a sequence, identity or auto-increment counter owned by a column of a mirrored table. The values are the text of an integer.
type CatalogSeq struct {
	Name       string  `json:"name"`
	Table      string  `json:"table"`
	Column     string  `json:"column"`
	Kind       string  `json:"kind"` // autoIncrement, identity, sequence
	LastValue  *string `json:"lastValue"`
	NextValue  *string `json:"nextValue"`
	Increment  int64   `json:"increment"`
	Cycle      bool    `json:"cycle"`
	ColumnType string  `json:"columnType"`
}

// Catalog is the answer to Observe "catalog".
type Catalog struct {
	ID          uint64           `json:"id"`
	ForeignKeys []CatalogFK      `json:"foreignKeys"`
	Sequences   []CatalogSeq     `json:"sequences"`
	Sizes       map[string]int64 `json:"sizes"`
	NotCarried  []string         `json:"notCarried"`
	// Defaults are the column defaults of the tables; nil (absent) is a runner that does not read them.
	Defaults []CatalogDefault `json:"defaults"`
}

// CatalogDefault is the default of one column as the source's catalog gives it. Expression is untrusted text of the source.
type CatalogDefault struct {
	Table      string `json:"table"`
	Column     string `json:"column"`
	Expression string `json:"expression"`
	// Literal says that Expression is the value itself (MySQL).
	Literal bool `json:"literal,omitempty"`
}

// Writers is the answer to Observe "writers": the sessions that hold an open write transaction, or Detail when the source cannot say.
type Writers struct {
	ID       uint64   `json:"id"`
	Sessions []string `json:"sessions"`
	Detail   string   `json:"detail"`
}

// ObserveHeartbeatTable asks about the heartbeat table of a Db2 source (P25-19); the table is named in the properties of the session.
const ObserveHeartbeatTable = "heartbeatTable"

// HeartbeatTable is the answer to Observe "heartbeatTable": the facts about the table that the connector writes a row to, as the runner read them. The control plane judges them
// (cdcruntime) and says what the administrator of the source must run.
type HeartbeatTable struct {
	ID          uint64 `json:"id"`
	Table       string `json:"table"`
	Exists      bool   `json:"exists"`
	ColumnsOK   bool   `json:"columnsOk"`   // ID INTEGER and TS TIMESTAMP
	DataCapture bool   `json:"dataCapture"` // DATA CAPTURE CHANGES is on for the table
	Captured    bool   `json:"captured"`    // the capture of Db2 (ASNCDC) has registered it
	Seeded      bool   `json:"seeded"`      // the row with ID 1 is there
	Writable    bool   `json:"writable"`    // the connector user may update it
	Detail      string `json:"detail"`
}

// Count is the number of rows the source counted in a table (the answer to a Verify of any level).
type Count struct {
	ID    uint64 `json:"id"`
	Table string `json:"table"`
	Rows  int64  `json:"rows"`
	// Isolation is the runner's own text of what the read got. OneSnapshot is the machine-readable form (M10): true when the count and the rows were read
	// in one read transaction that sees one snapshot (MySQL, MariaDB, Oracle, SQL Server with snapshot isolation); false when they are two statements of a
	// read that other commits can slip between (SQL Server without snapshot isolation, Db2). A runner that does not send the field is read as false.
	// A verification with OneSnapshot false proves nothing unless the cluster side has proved a quiet window around it (no writer, level reached).
	Isolation   string `json:"isolation"`
	OneSnapshot bool   `json:"oneSnapshot"`
}

// Rows are rows of a table in the canonical text of their family, in the order of the Verify's columns; Last ends the table.
type Rows struct {
	ID    uint64      `json:"id"`
	Table string      `json:"table"`
	Rows  [][]*string `json:"rows"`
	Last  bool        `json:"last"`
}

// NewObserveVerify returns the Observe frame of a verification read inside a streaming session; for an observer session set Verify on the frame of NewObserveSession.
func NewObserveVerify(id uint64, v VerifySpec) ObserveFrame {
	f := NewObserve(id, []string{ObserveVerify}, []string{v.Table})
	f.Verify = &v
	return f
}

func decodeCutoverFrame(t string, payload []byte) (Frame, bool, error) {
	var out Frame
	var err error
	switch t {
	case "catalog":
		var x Catalog
		err = json.Unmarshal(payload, &x)
		out = &x
	case "writers":
		var x Writers
		err = json.Unmarshal(payload, &x)
		out = &x
	case "heartbeatTable":
		var x HeartbeatTable
		err = json.Unmarshal(payload, &x)
		out = &x
	case "count":
		var x Count
		err = json.Unmarshal(payload, &x)
		out = &x
	case "rows":
		var x Rows
		err = json.Unmarshal(payload, &x)
		out = &x
	default:
		return nil, false, nil
	}
	if err != nil {
		return nil, true, fmt.Errorf("cdcframe: a %s frame: %w", t, err)
	}
	return out, true, nil
}
