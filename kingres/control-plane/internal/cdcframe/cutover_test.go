// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcframe

import (
	"context"
	"fmt"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

func TestObserverSessionCatalogWritersAndVerify(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("mysql", "observe")
		_ = fr.wr.Write(map[string]any{"t": "catalog", "id": 4,
			"foreignKeys": []any{map[string]any{"name": "fk1", "table": "a.child", "columns": []string{"p"}, "refTable": "a.parent", "refColumns": []string{"id"}, "onDelete": "CASCADE", "onUpdate": "NO ACTION", "enforced": true}},
			"sequences":   []any{map[string]any{"name": "a.parent.id", "table": "a.parent", "column": "id", "kind": "autoIncrement", "lastValue": nil, "nextValue": "42", "increment": 1, "cycle": false, "columnType": "int"}},
			"sizes":       map[string]any{"a.parent": 16384}, "notCarried": []string{"a.parent: index ix"}})
		_ = fr.wr.Write(map[string]any{"t": "writers", "id": 4, "sessions": []string{"app (java)"}})
		_ = fr.wr.Write(map[string]any{"t": "count", "id": 4, "table": "a.parent", "rows": 3})
		for i := 0; i < 600; i++ { // more frames than the waiter's buffer: none may be dropped
			_ = fr.wr.Write(map[string]any{"t": "rows", "id": 4, "table": "a.parent", "rows": []any{[]any{fmt.Sprint(i), nil}}, "last": i == 599})
		}
		_ = fr.wr.Write(map[string]any{"t": "observed", "id": 4})
		_, _ = fr.rd.Payload()
	}()
	ob := NewObserveSession(4, cce.KindMySQL, "m1", map[string]any{"host": "h"}, []string{ObserveCatalog, ObserveWriters, ObserveVerify}, []string{"a.parent"})
	ob.Verify = &VerifySpec{Table: "a.parent", Columns: []string{"id", "n"}, Level: "keys"}
	var rows, last int
	r, err := RunObserver(context.Background(), conn, Options{Observe: &ob, OnRows: func(x *Rows) error {
		rows += len(x.Rows)
		if x.Last {
			last++
		}
		if x.Rows[0][1] != nil {
			t.Errorf("null must stay null")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Catalog == nil || len(r.Catalog.ForeignKeys) != 1 || r.Catalog.ForeignKeys[0].OnDelete != "CASCADE" || r.Catalog.Sequences[0].NextValue == nil || *r.Catalog.Sequences[0].NextValue != "42" || r.Catalog.Sizes["a.parent"] != 16384 {
		t.Fatalf("%+v", r.Catalog)
	}
	if r.Writers == nil || len(r.Writers.Sessions) != 1 || r.Count == nil || r.Count.Rows != 3 || rows != 600 || last != 1 {
		t.Fatalf("%+v %+v rows %d last %d", r.Writers, r.Count, rows, last)
	}
}

func TestCountCarriesTheIsolationOfTheRead(t *testing.T) {
	f, ok, err := decodeCutoverFrame("count", []byte(`{"t":"count","id":1,"table":"a.b","rows":3,"isolation":"cursor stability","oneSnapshot":false}`))
	if err != nil || !ok {
		t.Fatal(err)
	}
	c := f.(*Count)
	if c.OneSnapshot || c.Isolation != "cursor stability" || c.Rows != 3 {
		t.Fatalf("%+v", c)
	}
	f, _, _ = decodeCutoverFrame("count", []byte(`{"t":"count","id":1,"table":"a.b","rows":3,"isolation":"snapshot","oneSnapshot":true}`))
	if !f.(*Count).OneSnapshot {
		t.Fatal("oneSnapshot true was lost")
	}
	f, _, _ = decodeCutoverFrame("count", []byte(`{"t":"count","id":1,"table":"a.b","rows":3}`))
	if f.(*Count).OneSnapshot {
		t.Fatal("a runner that does not say is read as not one snapshot")
	}
}

func TestObserverSessionHeartbeatTable(t *testing.T) {
	fr, conn := newPair(t)
	go func() {
		fr.handshake("db2", "observe")
		_ = fr.wr.Write(map[string]any{"t": "heartbeatTable", "id": 2, "table": "SRC.KINGRES_HB", "exists": true, "columnsOk": true, "dataCapture": true, "captured": true, "seeded": true, "writable": false,
			"detail": "the connector's user cannot update the table: SQL0551N"})
		_ = fr.wr.Write(map[string]any{"t": "observed", "id": 2})
		_, _ = fr.rd.Payload()
	}()
	ob := NewObserveSession(2, cce.KindDB2, "m1", map[string]any{"host": "h", "heartbeatTable": "SRC.KINGRES_HB"}, []string{ObserveHeartbeatTable}, nil)
	r, err := RunObserver(context.Background(), conn, Options{Observe: &ob})
	if err != nil {
		t.Fatal(err)
	}
	h := r.Heartbeat
	if h == nil || h.Table != "SRC.KINGRES_HB" || !h.Exists || !h.ColumnsOK || !h.DataCapture || !h.Captured || !h.Seeded || h.Writable || h.Detail == "" {
		t.Fatalf("%+v", h)
	}
}
