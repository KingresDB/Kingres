// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"testing"
)

// The header of a query result carries the column names as the statement made
// them; upper-casing them made "MixedCase" and "mixedcase" look the same.
func TestQueryResultKeepsTheCaseOfColumnNames(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"columns":[{"name":"MixedCase","type":"int4"},{"name":"mixedcase","type":"int4"}],"rows":[[1,2]],"rowCount":1,"truncated":false,"commandTag":"SELECT 1","durationMs":1}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("query", "--database", "d", `select 1 as "MixedCase", 2 as mixedcase`)
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	first := strings.SplitN(out, "\n", 2)[0]
	if strings.Fields(first)[0] != "MixedCase" || strings.Fields(first)[1] != "mixedcase" {
		t.Fatalf("header %q", first)
	}
}
