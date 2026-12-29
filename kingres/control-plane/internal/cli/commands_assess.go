// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"fmt"
	"io"
	"strings"
)

// The command of the migration assessment (issue 115, ADR 0087, operation assessDistribution).

func init() {
	specs = append(specs,
		Spec{Name: "distribution assess", Short: "assess a migration to distributed tables: the blockers of each proposed table, what each fix gives up, and the planned statements (exit status 7 unless the verdict is ready)", Op: "assessDistribution",
			Args: []ArgSpec{dbArg}, SendBody: true, NeedBody: true, Detail: renderAssessment, Verdict: assessmentVerdict,
			Long: "Reads only: no table is distributed and no statement is run. --tables is a JSON list of proposals, or @file:\n" +
				"  [{\"schema\":\"public\",\"table\":\"payments\",\"distributionColumn\":\"customer_id\"},{\"schema\":\"public\",\"table\":\"regions\",\"method\":\"reference\"}]\n" +
				"--statements is a JSON list of the statements the migration will run later, or @file: [{\"id\":\"m1\",\"sql\":\"CREATE INDEX CONCURRENTLY ...\"}].\n" +
				"A statement is judged against the tables as they would be after the migration. It is checked by static rules: 'unknown' means the statement needs a rehearsal.\n" +
				"With --json the report is printed as the server sends it (reportVersion 1, a fixed order, no times), so a pipeline can store it and compare it.\n" +
				"The exit status is 7 when the verdict is needsChanges (a table has a blocker or does not exist, or a statement is refused) or needsReview (nothing is refused, but a statement is unknown or a finding could not be decided: read it and rehearse), and 0 only when it is ready.",
			Flags: []FlagSpec{{Name: "tables", Body: "tables", Kind: "json", Help: "the proposals, as JSON or @file", Required: true},
				{Name: "statements", Body: "statements", Kind: "json", Help: "the planned statements, as JSON or @file"},
				{Name: "default-schema", Body: "defaultSchema", Kind: "string", Help: "the schema of a table that a statement names without one (default public)"}}},
	)
}

// assessmentVerdict makes the command fail with the conflict code unless the verdict is ready, so that a pipeline can branch on it: needsReview (something was
// left undecided) never passes as ready.
func assessmentVerdict(obj map[string]any) error {
	switch v, _ := obj["verdict"].(string); v {
	case "ready", "":
		return nil // no verdict at all is not an answer of this operation (a test double); any other word fails below
	case "needsReview":
		return exitf(ExitConflict, "the migration needs a review: a statement or a finding could not be decided")
	}
	return exitf(ExitConflict, "the migration needs changes")
}

func strOf(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// renderAssessment prints the report: the verdict and the counts, each table with its findings grouped by object and its alternatives, then the statements.
func renderAssessment(w io.Writer, obj map[string]any) {
	fmt.Fprintf(w, "verdict: %s\n", strOf(obj, "verdict"))
	if s, _ := obj["summary"].(map[string]any); s != nil {
		fmt.Fprintf(w, "tables: %v (ready %v, blocked %v, with warnings %v); blockers: %v; changes that weaken a guarantee: %v; findings to review: %v\n",
			s["tables"], s["tablesReady"], s["tablesBlocked"], s["tablesWithWarnings"], s["blockers"], s["weakeningChanges"], s["findingsToReview"])
		if n, _ := s["statements"].(float64); n > 0 {
			fmt.Fprintf(w, "statements: %v (refused %v, to rehearse %v)\n", s["statements"], s["statementsRefused"], s["statementsToRehearse"])
		}
	}
	ts, _ := obj["tables"].([]any)
	for _, x := range ts {
		t, _ := x.(map[string]any)
		if t == nil {
			continue
		}
		how := strOf(t, "method")
		if c := strOf(t, "distributionColumn"); c != "" {
			how += " on " + c
		}
		fmt.Fprintf(w, "\n%s.%s (%s): %s\n", strOf(t, "schema"), strOf(t, "table"), how, strOf(t, "status"))
		gs, _ := t["groups"].([]any)
		for _, gx := range gs {
			g, _ := gx.(map[string]any)
			fs, _ := g["findings"].([]any)
			for _, fx := range fs {
				f, _ := fx.(map[string]any)
				fmt.Fprintf(w, "  %-7s %-36s %s (%s): %s\n", strOf(f, "severity"), strOf(f, "code"), strOf(g, "object"), strOf(g, "objectKind"), strOf(f, "message"))
				if n := strOf(f, "nextStep"); n != "" && strOf(f, "severity") == "blocker" {
					fmt.Fprintf(w, "          next: %s\n", n)
				}
			}
		}
		as, _ := t["alternatives"].([]any)
		for _, ax := range as {
			a, _ := ax.(map[string]any)
			mark := "keeps every guarantee"
			if p, _ := a["preservesGuarantees"].(bool); !p {
				var ws []string
				ws0, _ := a["weakens"].([]any)
				for _, v := range ws0 {
					ws = append(ws, fmt.Sprint(v))
				}
				mark = "needs a manual review" // nothing is known to be weakened, and nothing is promised
				if len(ws) > 0 {
					mark = "WEAKENS " + strings.Join(ws, ", ") + "; " + mark
				}
			}
			fmt.Fprintf(w, "  option  %s (%s): %s\n", strOf(a, "kind"), mark, strOf(a, "description"))
		}
	}
	ss, _ := obj["statements"].([]any)
	if len(ss) > 0 {
		fmt.Fprintln(w)
		renderList(w, ss, []Col{{Head: "#", Path: "index"}, {Head: "id", Path: "id"}, {Head: "verdict", Path: "verdict"}, {Head: "code", Path: "code"}, {Head: "table", Path: "table"}, {Head: "message", Path: "message"}})
	}
}
