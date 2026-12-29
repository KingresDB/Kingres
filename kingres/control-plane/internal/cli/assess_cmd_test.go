// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const assessAnswer = `{"reportVersion":1,"database":"shop","verdict":"needsChanges","summary":{"tables":1,"tablesReady":0,"tablesBlocked":1,"tablesWithWarnings":0,"blockers":1,"weakeningChanges":1,"statements":1,"statementsRefused":1,"statementsToRehearse":0},
"tables":[{"schema":"public","table":"payments","method":"hash","distributionColumn":"customer_id","status":"blocked","estimatedRows":10,"sizeBytes":8192,
"groups":[{"object":"payments_ref_key","objectKind":"uniqueKey","findings":[{"severity":"blocker","code":"unique_without_distribution_column","object":"payments_ref_key","message":"the key lacks the column","nextStep":"choose another column","protects":["uniqueness"]}]}],
"alternatives":[{"kind":"extendUniqueKey","description":"add the column","resolves":["payments_ref_key"],"preservesGuarantees":false,"weakens":["uniqueness"],"needsReview":true,"distributionColumn":null}]}],
"statements":[{"index":0,"id":"m1","verdict":"refused","code":"create_index_concurrently","table":"public.wallets","message":"no","nextStep":"x"}]}`

// distribution assess sends the proposals and the statements, shows the report and ends with the conflict code when changes are needed.
func TestDistributionAssess(t *testing.T) {
	dir := t.TempDir()
	tables := filepath.Join(dir, "tables.json")
	if err := os.WriteFile(tables, []byte(`[{"schema":"public","table":"payments","distributionColumn":"customer_id"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, js := range []bool{false, true} {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) { writeJSONBody(w, 200, assessAnswer) })
		e := newEnv(t, f)
		args := []string{"distribution", "assess", "shop", "--tables", "@" + tables, "--statements", `[{"id":"m1","sql":"CREATE INDEX CONCURRENTLY w ON wallets(b)"}]`, "--default-schema", "app"}
		if js {
			args = append([]string{"--json"}, args...)
		}
		code, out, errs := e.run(args...)
		if code != ExitConflict {
			t.Fatalf("json=%v exit %d, want %d\n%s%s", js, code, ExitConflict, out, errs)
		}
		l := f.last()
		if l.Method != "POST" || l.Path != "/api/v1/databases/shop/distribution/assessment" {
			t.Fatalf("%s %s", l.Method, l.Path)
		}
		var sent map[string]any
		if err := json.Unmarshal(l.Body, &sent); err != nil {
			t.Fatal(err)
		}
		if ts, _ := sent["tables"].([]any); len(ts) != 1 {
			t.Fatalf("tables: %v", sent)
		}
		if ss, _ := sent["statements"].([]any); len(ss) != 1 || sent["defaultSchema"] != "app" {
			t.Fatalf("statements: %v", sent)
		}
		if js {
			if !strings.Contains(out, `"reportVersion"`) {
				t.Fatalf("json:\n%s", out)
			}
			continue
		}
		for _, want := range []string{"verdict: needsChanges", "payments_ref_key", "unique_without_distribution_column", "WEAKENS uniqueness", "create_index_concurrently", "next: choose another column"} {
			if !strings.Contains(out, want) {
				t.Errorf("the output lacks %q:\n%s", want, out)
			}
		}
	}
}

func TestDistributionAssessNeedsReview(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"reportVersion":1,"database":"shop","defaultSchema":"public","verdict":"needsReview","summary":{"tables":0,"tablesReady":0,"tablesBlocked":0,"tablesWithWarnings":0,"blockers":0,"weakeningChanges":0,"statements":1,"statementsRefused":0,"statementsToRehearse":1,"findingsToReview":0},"tables":[],"statements":[]}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("distribution", "assess", "shop", "--tables", `[{"schema":"public","table":"t","method":"reference"}]`)
	if code != ExitConflict {
		t.Fatalf("an assessment that needs a review must not exit 0: exit %d\n%s%s", code, out, errs)
	}
}

func TestDistributionAssessReady(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"reportVersion":1,"database":"shop","verdict":"ready","summary":{"tables":0,"tablesReady":0,"tablesBlocked":0,"tablesWithWarnings":0,"blockers":0,"weakeningChanges":0,"statements":0,"statementsRefused":0,"statementsToRehearse":0},"tables":[],"statements":[]}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("distribution", "assess", "shop", "--tables", `[{"schema":"public","table":"t","method":"reference"}]`)
	if code != ExitOK {
		t.Fatalf("exit %d\n%s%s", code, out, errs)
	}
	// without --tables the command is a usage error
	if code, _, _ := e.run("distribution", "assess", "shop"); code != ExitUsage {
		t.Fatalf("exit %d, want usage", code)
	}
}
