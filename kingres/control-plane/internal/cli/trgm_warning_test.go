// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"testing"
)

// Installing pg_trgm in a database of the C character type warns that non-ASCII text gets no trigrams, and installs all the same.
func TestInstallingTrigramsInACDatabaseWarns(t *testing.T) {
	for _, c := range []struct {
		ctype, extension string
		warn             bool
	}{{"C", "pg_trgm", true}, {"C.utf8", "pg_trgm", false}, {"C", "citext", false}} {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			if r.Method == http.MethodGet {
				writeJSONBody(w, 200, `{"name":"shop","general":{"lcCtype":"`+c.ctype+`"}}`)
				return
			}
			writeJSONBody(w, 202, `{"id":8,"kind":"extension.install","state":"pending"}`)
		})
		code, _, errs := newEnv(t, f).run("database", "extension", "install", "shop", c.extension)
		if code != 0 || strings.Contains(errs, "pg_trgm finds no trigrams") != c.warn {
			t.Errorf("%s in %s: exit %d, %q", c.extension, c.ctype, code, errs)
		}
		if f.last().Method != http.MethodPost {
			t.Errorf("%s in %s: nothing was installed", c.extension, c.ctype)
		}
	}
}
