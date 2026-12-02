// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgoutput_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgoutput"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The decoder reads what a real server writes: the bytes of pgoutput version 1 that PostgreSQL itself produces for a transaction of every
// kind (an insert, an update that leaves a TOAST value alone, an update of the key, a delete, a truncate and a message of the user), on
// the major that the tests run on. The changes are read with pg_logical_slot_get_binary_changes, which returns the messages that a
// walsender would put into WAL data messages.
func TestDecodesWhatTheServerWrites(t *testing.T) {
	in := pgtest.Start(t, nil)
	ctx := context.Background()
	if _, err := in.Connect(t, "postgres").Exec(ctx, "ALTER SYSTEM SET wal_level = logical"); err != nil {
		t.Fatal(err)
	}
	if err := in.Manager.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := in.Manager.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
	c := in.Connect(t, "postgres")
	// The text of a value is written with the formats of the session that decodes (a walsender, in the product), so the test fixes them
	// as the receiver of the transfer will (R17).
	if _, err := c.Exec(ctx, "SET TimeZone = 'UTC'; SET DateStyle = 'ISO'; SET extra_float_digits = 3; SET bytea_output = 'hex'"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE orders (id int PRIMARY KEY, note text, amount numeric(10,2), big text, born timestamptz)`,
		`CREATE PUBLICATION p FOR TABLE orders`,
		`SELECT pg_create_logical_replication_slot('s', 'pgoutput')`,
		`INSERT INTO orders VALUES (1, 'first', 12.50, (SELECT string_agg(md5(i::text), '') FROM generate_series(1, 20000) i), '2026-12-02 10:00:00+00'), (2, NULL, 0.05, 'small', NULL)`,
		`UPDATE orders SET note = 'changed' WHERE id = 1`,
		`UPDATE orders SET id = 3 WHERE id = 2`,
		`DELETE FROM orders WHERE id = 3`,
		`SELECT pg_logical_emit_message(true, 'app', 'hello')`,
		`TRUNCATE orders`,
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	rows, err := c.Query(ctx, `SELECT data FROM pg_logical_slot_get_binary_changes('s', NULL, NULL, 'proto_version', '1', 'publication_names', 'p', 'messages', 'true')`)
	if err != nil {
		t.Fatal(err)
	}
	var raw [][]byte
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		raw = append(raw, b)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	d := pgoutput.NewDecoder()
	var kinds []string
	var ins []pgoutput.Insert
	var ups []pgoutput.Update
	var dels []pgoutput.Delete
	var trunc []pgoutput.Truncate
	var msgs []pgoutput.LogicalMessage
	var rel *pgoutput.Relation
	var commits int
	for _, b := range raw {
		m, err := d.Decode(b)
		if err != nil {
			t.Fatalf("message %q: %v", b[:min(len(b), 12)], err)
		}
		kinds = append(kinds, fmt.Sprintf("%T", m)[len("pgoutput."):])
		switch v := m.(type) {
		case *pgoutput.Relation:
			rel = v
		case pgoutput.Insert:
			ins = append(ins, v)
		case pgoutput.Update:
			ups = append(ups, v)
		case pgoutput.Delete:
			dels = append(dels, v)
		case pgoutput.Truncate:
			trunc = append(trunc, v)
		case pgoutput.LogicalMessage:
			msgs = append(msgs, v)
		case pgoutput.Commit:
			commits++
		}
	}
	if rel == nil || rel.Namespace != "public" || rel.Name != "orders" || rel.Identity != pgoutput.IdentityDefault || len(rel.Columns) != 5 || !rel.Columns[0].Key || rel.Columns[1].Key {
		t.Fatalf("relation: %+v (messages %v)", rel, kinds)
	}
	if rel.Columns[2].Name != "amount" || rel.Columns[2].TypeOID != 1700 || rel.Columns[2].TypeMod == -1 {
		t.Errorf("the type modifier of numeric(10,2) is lost: %+v", rel.Columns[2])
	}
	if len(ins) != 2 || string(ins[0].New[0].Data) != "1" || string(ins[0].New[1].Data) != "first" || string(ins[0].New[2].Data) != "12.50" ||
		!strings.HasPrefix(string(ins[0].New[3].Data), "c4ca4238a0b923820dcc509a6f75849b") || len(ins[0].New[3].Data) != 20000*32 ||
		string(ins[0].New[4].Data) != "2026-12-02 10:00:00+00" {
		t.Errorf("first insert: id %q note %q amount %q born %q, big %d bytes", ins[0].New[0].Data, ins[0].New[1].Data, ins[0].New[2].Data, ins[0].New[4].Data, len(ins[0].New[3].Data))
	}
	if ins[1].New[1].Kind != pgoutput.KindNull || ins[1].New[4].Kind != pgoutput.KindNull {
		t.Errorf("nulls: %+v", ins[1].New)
	}
	if len(ups) != 2 {
		t.Fatalf("%d updates in %v", len(ups), kinds)
	}
	// The update of the note does not send the TOAST value that did not change.
	if ups[0].OldKind != 0 || string(ups[0].New[1].Data) != "changed" || ups[0].New[3].Kind != pgoutput.KindUnchanged {
		t.Errorf("update of the note: %+v", ups[0])
	}
	// The update of the key sends the old key.
	if ups[1].OldKind != 'K' || string(ups[1].Old[0].Data) != "2" || string(ups[1].New[0].Data) != "3" {
		t.Errorf("update of the key: %+v", ups[1])
	}
	if len(dels) != 1 || dels[0].OldKind != 'K' || string(dels[0].Old[0].Data) != "3" || dels[0].Old[1].Kind != pgoutput.KindNull {
		t.Errorf("delete: %+v", dels)
	}
	if len(trunc) != 1 || len(trunc[0].Relations) != 1 || trunc[0].Relations[0] != rel.ID {
		t.Errorf("truncate: %+v", trunc)
	}
	if len(msgs) != 1 || !msgs[0].Transactional || msgs[0].Prefix != "app" || string(msgs[0].Content) != "hello" {
		t.Errorf("message: %+v", msgs)
	}
	if commits < 6 {
		t.Errorf("%d commits in %v", commits, kinds)
	}
	if kinds[0] != "Begin" || kinds[len(kinds)-1] != "Commit" {
		t.Errorf("the stream does not start with a begin and end with a commit: %v", kinds)
	}
}
