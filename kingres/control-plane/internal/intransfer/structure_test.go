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

// a CHECK whose text names FOREIGN KEY or PRIMARY KEY is not filed as one of those (review M7).
func TestSplitStructureFilesAConstraintByItsKindNotItsWords(t *testing.T) {
	out := dumpnorm.Output{
		Pre: "CREATE TABLE public.a (id integer NOT NULL, note text);\nCREATE TABLE public.b (id integer NOT NULL, a_id integer);\n",
		Post: "ALTER TABLE ONLY public.a ADD CONSTRAINT a_pkey PRIMARY KEY (id);\n" +
			"ALTER TABLE ONLY public.a ADD CONSTRAINT \"note FOREIGN KEY unique\" CHECK ((note <> 'FOREIGN KEY PRIMARY KEY'::text));\n" +
			"ALTER TABLE ONLY public.b ADD CONSTRAINT \"b fk\" FOREIGN KEY (a_id) REFERENCES public.a(id);\n" +
			"ALTER TABLE ONLY public.b ADD CONSTRAINT b_u UNIQUE (a_id);\n" +
			"ALTER TABLE public.b OWNER TO someone;\n",
	}
	st, err := SplitStructure(out, []string{"public.a", "public.b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.ForeignKeys) != 1 || !strings.Contains(st.ForeignKeys[0], "b fk") {
		t.Errorf("only the foreign key is a foreign key: %q", st.ForeignKeys)
	}
	if got := strings.Join(st.Pre, "\n"); !strings.Contains(got, "note FOREIGN KEY unique") || !strings.Contains(got, "a_pkey") || !strings.Contains(got, "b_u") {
		t.Errorf("the CHECK, the primary key and the unique key are made with the tables: %q", st.Pre)
	}
	if len(st.Refused) != 0 {
		t.Errorf("refused: %v", st.Refused)
	}
}
