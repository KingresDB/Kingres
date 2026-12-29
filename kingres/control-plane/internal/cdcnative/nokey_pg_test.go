// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The preflight refuses exactly the tables that the copy cannot read: for every shape of a key, the blocker tables_without_key is there when, and only when, the
// chunk reader answers ErrNoKey (0.6.0 let a keyless table through, and its mirror restarted for ever).
func TestPreflightRefusesExactlyTheTablesTheCopyCannotRead(t *testing.T) {
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	ctx := context.Background()
	c := pgtest.Start(t, nil).Connect(t, "postgres")
	cases := []struct {
		name, ddl string
		key       bool
	}{
		{"pk", "CREATE TABLE public.pk (id int PRIMARY KEY, v text)", true},
		{"composite", "CREATE TABLE public.composite (id int, b int DEFAULT 1, v text, PRIMARY KEY (id, b))", true},
		{"ri", "CREATE TABLE public.ri (id int NOT NULL, v text); CREATE UNIQUE INDEX ri_id ON public.ri (id); ALTER TABLE public.ri REPLICA IDENTITY USING INDEX ri_id", true},
		{"pkri", "CREATE TABLE public.pkri (id int PRIMARY KEY, u int NOT NULL DEFAULT 1, v text); CREATE UNIQUE INDEX pkri_u ON public.pkri (u); ALTER TABLE public.pkri REPLICA IDENTITY USING INDEX pkri_u", true},
		{"uniq", "CREATE TABLE public.uniq (id int NOT NULL UNIQUE, v text)", false},
		{"uniqnull", "CREATE TABLE public.uniqnull (id int UNIQUE, v text)", false},
		{"pknothing", "CREATE TABLE public.pknothing (id int PRIMARY KEY, v text); ALTER TABLE public.pknothing REPLICA IDENTITY NOTHING", false},
		{"nokey", "CREATE TABLE public.nokey (id int, v text)", false},
		{"deferrable", "CREATE TABLE public.deferrable (id int PRIMARY KEY DEFERRABLE, v text)", false},
		{"deferred", "CREATE TABLE public.deferred (id int PRIMARY KEY DEFERRABLE INITIALLY DEFERRED, v text)", false},
		{"deferri", "CREATE TABLE public.deferri (id int PRIMARY KEY DEFERRABLE, u int NOT NULL DEFAULT 1, v text); CREATE UNIQUE INDEX deferri_u ON public.deferri (u); ALTER TABLE public.deferri REPLICA IDENTITY USING INDEX deferri_u", true},
	}
	var names []string
	for _, k := range cases {
		for _, s := range []string{k.ddl, "INSERT INTO public." + k.name + " (id) VALUES (1)"} {
			if _, err := c.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", k.name, err)
			}
		}
		names = append(names, "public."+k.name)
	}
	_, facts, err := intransfer.ReadSourceFacts(ctx, c, intransfer.Selection{Tables: names})
	if err != nil {
		t.Fatal(err)
	}
	// ri has no primary key: declared insert-only, so that only the key of the reader decides
	refused := map[string]bool{}
	for _, r := range cdcnative.KeyRefusals(facts, map[string]bool{"public.ri": true}) {
		refused[r.Table] = true
		if want := cdcnative.ItemNoKey; strings.HasPrefix(r.Table, "public.defer") {
			want = cdcnative.ItemDeferrableKey
			if r.Code != want {
				t.Errorf("%s: %s, want %s", r.Table, r.Code, want)
			}
		}
	}
	if len(cdcnative.KeyRefusals(facts, nil)) != len(refused)+1 {
		t.Errorf("ri without insertOnly is refused too")
	}
	reader := &cdcnative.PGChunks{C: c, Facts: facts}
	for _, k := range cases {
		q := "public." + k.name
		ch, err := reader.ReadChunk(ctx, q, nil, 10)
		var nk *cdcnative.NoKeyError
		readable := !errors.As(err, &nk)
		if readable && (err != nil || len(ch.Rows) != 1) {
			t.Errorf("%s: %d rows, %v", q, len(ch.Rows), err)
		}
		if readable != k.key || refused[q] == k.key {
			t.Errorf("%s: a key is expected %v, the copy reads it %v, the preflight refuses it %v", q, k.key, readable, refused[q])
		}
		// the refusal of a deferrable key is what keeps the application working: in a publication that publishes updates its own UPDATE fails
		if strings.HasPrefix(k.name, "deferr") {
			for _, s := range []string{"CREATE PUBLICATION p_" + k.name + " FOR TABLE " + q} {
				if _, err := c.Exec(ctx, s); err != nil {
					t.Fatal(err)
				}
			}
			_, err := c.Exec(ctx, "UPDATE "+q+" SET v = 'x'")
			if (err != nil) == k.key {
				t.Errorf("%s: the application's update: %v", q, err)
			}
		}
	}
}
