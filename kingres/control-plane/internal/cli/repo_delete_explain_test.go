// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"testing"
)

// The question of "backup repository delete" names everything that the delete removes, and on a terminal a repository whose key the cluster keeps gets its own warning
// before the question: the key is released and the sealed files then need the recovery sheet.
func TestRepositoryDeleteSaysWhatItRemovesAndWarnsAboutAReleasedKey(t *testing.T) {
	for _, c := range []struct {
		name, encryption string
		warns            bool
	}{
		{"key kept by the cluster", "shared-key", true},
		{"key kept by the owner", "public-key", false},
		{"not encrypted", "none", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
				if r.Method == "GET" {
					writeJSONBody(w, 200, `{"id":4,"encryption":"`+c.encryption+`"}`)
					return
				}
				w.WriteHeader(204)
			})
			e := newEnv(t, f)
			e.tty, e.stdin = true, "n\n"
			code, _, errs := e.run("backup", "repository", "delete", "4")
			if code != ExitCanceled || f.count() != 1 {
				t.Fatalf("declined: exit %d, %d requests, %q", code, f.count(), errs)
			}
			for _, want := range []string{"backup lineages", "retention policy", "released from the credential store", "recovery sheet"} {
				if !strings.Contains(errs, want) {
					t.Errorf("the question does not say %q: %q", want, errs)
				}
			}
			if got := strings.Contains(errs, "The cluster keeps the key of this repository"); got != c.warns {
				t.Errorf("warning shown %v, want %v: %q", got, c.warns, errs)
			}
		})
	}
	// without a terminal it still needs --yes, and with --yes it asks nothing else
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) { w.WriteHeader(204) })
	e := newEnv(t, f)
	if code, _, _ := e.run("backup", "repository", "delete", "4"); code != ExitUsage || f.count() != 0 {
		t.Fatalf("no terminal, no --yes: exit %d, %d requests", code, f.count())
	}
	if code, _, errs := e.run("backup", "repository", "delete", "4", "--yes"); code != ExitOK || f.count() != 1 {
		t.Fatalf("--yes: exit %d, %d requests, %q", code, f.count(), errs)
	}
}
