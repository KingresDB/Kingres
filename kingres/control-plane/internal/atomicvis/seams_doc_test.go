// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func seamsDoc() ([]byte, bool) {
	var paths []string
	if p := os.Getenv("KINGRES_SEAMS_DOC"); p != "" {
		paths = append(paths, p)
	}
	if _, self, _, ok := runtime.Caller(0); ok {
		paths = append(paths, filepath.Join(filepath.Dir(self), "..", "..", "..", "docs", "design", "phase8-av-seams.md"))
	}
	paths = append(paths, filepath.Join("..", "..", "..", "docs", "design", "phase8-av-seams.md"))
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil {
			return b, true
		}
	}
	return nil, false
}

// The SQL that the control plane sends is the SQL that the seams document gives to the extension: every statement of the table in section 1 is one of Statements(), and every statement of
// Statements() is in the table, so the later increment of kingres_shard implements what kingresd calls.
func TestSeamsDocumentStatesTheStatementsThatAreSent(t *testing.T) {
	b, ok := seamsDoc()
	if !ok {
		t.Skip("the seams document is not next to the source (a staged test binary): set KINGRES_SEAMS_DOC")
	}
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	doc := map[string]bool{}
	for _, m := range regexp.MustCompile("`(SELECT [^`]+)`").FindAllStringSubmatch(string(b), -1) {
		doc[norm(m[1])] = true
	}
	for name, sql := range Statements() {
		if !doc[norm(sql)] {
			t.Errorf("the seams document does not state the statement of %s:\n%s", name, norm(sql))
		}
	}
	want := map[string]bool{}
	for _, sql := range Statements() {
		want[norm(sql)] = true
	}
	for sql := range doc {
		// Statements of section 1 call kingres.av_*; the test vector in section 3 is a shell line and is not one.
		if strings.Contains(sql, "kingres.av_") && !want[sql] {
			t.Errorf("the seams document states a statement that kingresd does not send:\n%s", sql)
		}
	}
	// The rules that the extension must have and that kingresd relies on are in the document (section 4, rule 7).
	for _, must := range []string{"Promotion marks the group not ready", "only `kingres.av_set_ready(true)` clears it", "of **every** database that has the extension", "An update or a downgrade of the extension is a gap", "no longer holds the version"} {
		if !strings.Contains(string(b), must) {
			t.Errorf("the seams document lacks the rule: %s", must)
		}
	}
	if !strings.Contains(string(b), SettingsHash(true, 1000_000_000, 500_000_000, 60_000_000_000, ActionRollback)) {
		t.Errorf("the test vector of the settings hash in the seams document is not the one that SettingsHash gives")
	}
}
