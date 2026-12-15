// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"testing"
)

// The storage column of "table list" shows the access method, not the JSON
// object of the answer.
func TestTableListShowsTheAccessMethod(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"items":[{"schema":"public","name":"t","estimatedRows":3,"sizeBytes":8192,"storage":{"accessMethod":"columnar"}}]}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("table", "list", "d")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	if !strings.Contains(out, "columnar") || strings.Contains(out, "{") {
		t.Fatalf("output %q", out)
	}
}

// A partitioned table has no access method of its own (the contract answers null): the column says "partitioned", with the partitions of each format when the answer counts them.
func TestTableListShowsAPartitionedTable(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"items":[{"schema":"public","name":"p","storage":{"accessMethod":null,"partitionFormats":{"heap":3,"columnar":1,"other":0}}},{"schema":"public","name":"q","storage":{"accessMethod":null}}]}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("table", "list", "d")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	if !strings.Contains(out, "partitioned (heap 3, columnar 1)") || strings.Contains(out, "other") {
		t.Errorf("output %q", out)
	}
	if strings.Count(out, "partitioned") != 2 {
		t.Errorf("a partitioned table without counts is not named: %q", out)
	}
}
