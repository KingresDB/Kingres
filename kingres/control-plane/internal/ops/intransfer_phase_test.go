// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import "testing"

// The steps that run statements of the source in a service session accept their own kind of statement and nothing else, whatever stands beside it.
func TestIncomingPhasesAcceptTheirOwnKindOnly(t *testing.T) {
	const index = "CREATE INDEX i ON public.t USING btree (v);\n"
	const unique = "CREATE UNIQUE INDEX u ON public.t USING btree (lower(v)) WHERE (v IS NOT NULL);\n"
	const key = "ALTER TABLE ONLY public.t\n    ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id) ON DELETE CASCADE\n NOT VALID;\n"
	if err := incomingPhase("indexes", index+unique); err != nil {
		t.Errorf("indexes: %v", err)
	}
	if err := incomingPhase("foreign keys", key); err != nil {
		t.Errorf("foreign keys: %v", err)
	}
	if err := incomingPhase("indexes", "CREATE INDEX i ON public.t (v) WITH (fillfactor = 70);\n"); err != nil {
		t.Errorf("an index with a storage parameter: %v", err)
	}
	hostile := []string{
		"SET role = 'x';", "RESET ROLE;", "SET SESSION AUTHORIZATION x;", "DO $$BEGIN END$$;",
		"CREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS 'SELECT 1';",
		"CREATE TRIGGER g BEFORE INSERT ON public.t FOR EACH ROW EXECUTE FUNCTION public.f();",
		"CREATE RULE r AS ON INSERT TO public.t DO ALSO SELECT 1;",
		"CREATE TABLE public.x (id int);",
		"ALTER TABLE public.t ADD COLUMN c int DEFAULT 1;",
		"ALTER TABLE public.t ADD CONSTRAINT c CHECK (v > 0);",
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id), ADD CONSTRAINT c CHECK (true);",
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id), OWNER TO x;",
		"CREATE INDEX i ON public.t (v); RESET ROLE;",
		"CREATE INDEX i ON public.t (v) -- x\n; RESET ROLE;",
		"CREATE INDEX i ON public.t (v) /* ; */ ; SET role = 'x';",
		"CREATE INDEX \"i;\" ON public.t (v); DO 'x';",
		`CREATE INDEX i ON public.t (v) WHERE (v <> E'\\'); RESET ROLE; --');`,
		"CREATE INDEX i ON public.t (v) WHERE (v <> $q$;$q$); RESET ROLE;",
		"CREATE INDEX i ON public.t (v); CREATE INDEX CONCURRENTLY j ON public.t (v);",
		"BEGIN;", "COMMIT;", "COPY public.t TO PROGRAM 'x';", "\\! x\nRESET ROLE;",
		// dollar quotes, nested comments, the string forms, a string that ends in a backslash (read as standard_conforming_strings on, which the step sets)
		`CREATE INDEX i ON public.t (v) WHERE (v <> $$'$$); RESET ROLE; --');`,
		`CREATE INDEX i ON public.t (v) WHERE (v <> $a$ $b$ $a$); RESET ROLE;`,
		"CREATE INDEX i ON public.t (v) /* /* */ ; */ ; RESET ROLE;",
		"/* /* x */ */ RESET ROLE;",
		`CREATE INDEX i ON public.t (v) WHERE (v <> E'\''); RESET ROLE; --');`,
		`CREATE INDEX i ON public.t (v) WHERE (v <> U&'d!0061' UESCAPE '!'); RESET ROLE;`,
		`CREATE INDEX i ON public.t (v) WHERE (v <> U&'\'); RESET ROLE; --');`,
		`CREATE INDEX U&"i" ON public.t (v); RESET ROLE;`,
		`CREATE INDEX i ON public.t (v) WHERE (v <> 'a\'); RESET ROLE; --');`,
		"SET standard_conforming_strings = off;",
		"CREATE INDEX i ON public.t (v)\x00; RESET ROLE;",
		"CREATE INDEX i ON public.t (v) WHERE (v <> '\x00'); RESET ROLE;",
		"CREATE INDEX i ON public.t (v) \xff; RESET ROLE;",
		"CREATE INDEX i ON public.t (v) WHERE (v <> '\xc3'); RESET ROLE;",
		"CREATE INDEX CONCURRENTLY j ON public.t (v);",
		"CREATE UNIQUE INDEX CONCURRENTLY j ON public.t (v);",
		"CREATE INDEX i ON public.t (v) TABLESPACE pg_global;",
		"CREATE INDEX i ON public.t (v) WITH (fillfactor = 70) TABLESPACE ts;",
		"CREATE INDEX i ON public.t (v) WITH (fillfactor = 70); RESET ROLE;",
		// several subcommands in one ALTER TABLE
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id), ADD COLUMN c int DEFAULT public.f();",
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id), ADD CONSTRAINT g FOREIGN KEY (v) REFERENCES public.r(id);",
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id) ON DELETE CASCADE, OWNER TO x;",
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id) NOT VALID, OWNER TO x;",
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id) DEFERRABLE INITIALLY DEFERRED, DISABLE ROW LEVEL SECURITY;",
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id) MATCH FULL, ENABLE TRIGGER ALL;",
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id) USING INDEX i;",
		"ALTER TABLE public.t ADD CONSTRAINT f FOREIGN KEY USING INDEX i;",
		"ALTER TABLE public.t OWNER TO x, ADD CONSTRAINT f FOREIGN KEY (v) REFERENCES public.r(id);",
	}
	for _, step := range []string{"indexes", "foreign keys"} {
		own := index
		if step == "foreign keys" {
			own = key
		}
		for _, h := range hostile {
			// the legal statement first: nothing may run when a later one is not accepted
			if err := incomingPhase(step, own+h+"\n"); err == nil {
				t.Errorf("%s accepts %q", step, h)
			}
		}
	}
	if incomingPhase("indexes", key) == nil || incomingPhase("foreign keys", index) == nil {
		t.Error("a step accepts the statements of the other")
	}
}
