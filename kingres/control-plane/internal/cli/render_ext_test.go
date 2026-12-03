// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const showEntry = `{"name":"timescaledb","summary":"Time-series extension.","status":"refused","placement":"everywhere","bundled":false,"testedVersion":null,
"description":"TimescaleDB: a time-series extension. It turns a table into a hypertable that is cut into time chunks automatically, with compression and retention policies. KingresDB refuses it: it duplicates the time partitioning of kingres_timepart. It cannot be switched on.",
"extensionConflicts":[{"name":"citus","text":"Both take over the planner hooks and both ask to be first in shared_preload_libraries."},{"name":"pg_partman","text":"Both create and drop the time partitions of a table."}]}`

func showEnv(t *testing.T, body string) *env {
	t.Helper()
	return newEnv(t, newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.URL.Path == "/api/v1/extensions/timescaledb" {
			writeJSONBody(w, 200, body)
			return
		}
		problem(w, 404, "not_found", "no such extension")
	}))
}

// extension show prints the description as wrapped text and every conflict with another extension as one line, after the fields.
func TestExtensionShowPrintsTheDescriptionAndTheConflicts(t *testing.T) {
	code, out, errs := showEnv(t, showEntry).run("extension", "show", "timescaledb")
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	for _, want := range []string{
		"name",
		"timescaledb",
		"\ndescription\n  TimescaleDB: a time-series extension.",
		"\nconflicts with other extensions\n",
		"  conflicts with citus: Both take over the planner hooks and both ask to be first in shared_preload_libraries.\n",
		"  conflicts with pg_partman: Both create and drop the time partitions of a table.\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	// The description is wrapped, never one long line, and is not repeated as a cell of the field list.
	after := out[strings.Index(out, "\ndescription\n"):]
	for _, l := range strings.Split(strings.SplitN(after, "\nconflicts with other extensions", 2)[0], "\n") {
		if len(l) > 80 {
			t.Errorf("a line of the description is %d characters: %q", len(l), l)
		}
	}
	if strings.Count(out, "TimescaleDB: a time-series extension.") != 1 {
		t.Errorf("the description must appear once:\n%s", out)
	}
	if strings.Contains(out, "extensionConflicts") {
		t.Errorf("the conflicts are lines, not a field:\n%s", out)
	}
}

// --json carries both fields exactly as the server sent them.
func TestExtensionShowJSONCarriesBothFields(t *testing.T) {
	code, out, errs := showEnv(t, showEntry).run("extension", "show", "timescaledb", "--json")
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	var v struct {
		Description        string `json:"description"`
		ExtensionConflicts []struct {
			Name string `json:"name"`
			Text string `json:"text"`
		} `json:"extensionConflicts"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err, out)
	}
	if !strings.HasPrefix(v.Description, "TimescaleDB:") || len(v.ExtensionConflicts) != 2 || v.ExtensionConflicts[0].Name != "citus" {
		t.Errorf("--json lost a field: %+v", v)
	}
}

// An entry without conflicts prints no conflicts heading, and one without a description prints no description heading; control characters of the texts are removed.
func TestExtensionShowOmitsWhatIsEmpty(t *testing.T) {
	body := `{"name":"timescaledb","summary":"s","status":"supported","description":"","extensionConflicts":[]}`
	_, out, _ := showEnv(t, body).run("extension", "show", "timescaledb")
	if strings.Contains(out, "description") || strings.Contains(out, "conflicts with") {
		t.Errorf("empty fields are not printed:\n%s", out)
	}
	body = `{"name":"timescaledb","summary":"s","status":"supported","description":"a\u001b[31mred text","extensionConflicts":[{"name":"x","text":"b\u0007ell"}]}`
	_, out, _ = showEnv(t, body).run("extension", "show", "timescaledb")
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("a control character reached the terminal: %q", out)
	}
}

func TestWrapWords(t *testing.T) {
	got := wrapWords("aaa bbb ccc ddd", 7)
	if len(got) != 2 || got[0] != "aaa bbb" || got[1] != "ccc ddd" {
		t.Errorf("%q", got)
	}
	if got := wrapWords("averyveryverylongword x", 5); len(got) != 2 || got[0] != "averyveryverylongword" {
		t.Errorf("%q", got)
	}
	if got := wrapWords("   ", 10); len(got) != 0 {
		t.Errorf("%q", got)
	}
}
