// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package intransfer

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/dumpnorm"
)

func TestSplitStructureSortsByWhenItIsMade(t *testing.T) {
	out := dumpnorm.Output{
		Pre: "CREATE TYPE public.mood AS ENUM ('a', 'b');\nCREATE TABLE public.a (id integer NOT NULL, m public.mood);\nCREATE TABLE public.b (id integer NOT NULL, a_id integer);\nCREATE TABLE public.skip (id integer);\n",
		Post: "ALTER TABLE ONLY public.a ADD CONSTRAINT a_pkey PRIMARY KEY (id);\nALTER TABLE ONLY public.b ADD CONSTRAINT b_pkey PRIMARY KEY (id);\n" +
			"CREATE INDEX b_a ON public.b USING btree (a_id);\nCREATE INDEX s_i ON public.skip USING btree (id);\n" +
			"ALTER TABLE ONLY public.b ADD CONSTRAINT b_fk FOREIGN KEY (a_id) REFERENCES public.a(id);\n",
	}
	st, err := SplitStructure(out, []string{"public.a", "public.b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Pre) != 5 || !strings.Contains(st.Pre[0], "CREATE TYPE") || strings.Contains(strings.Join(st.Pre, "\n"), "skip") {
		t.Errorf("pre: %q", st.Pre)
	}
	if len(st.Indexes) != 1 || !strings.Contains(st.Indexes[0], "b_a") {
		t.Errorf("indexes: %q", st.Indexes)
	}
	if len(st.ForeignKeys) != 1 || !strings.Contains(st.ForeignKeys[0], "b_fk") {
		t.Errorf("fks: %q", st.ForeignKeys)
	}
	if len(st.Refused) != 0 {
		t.Errorf("refused: %v", st.Refused)
	}
}
