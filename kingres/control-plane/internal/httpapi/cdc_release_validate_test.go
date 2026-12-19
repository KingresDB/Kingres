// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
)

// The request of releaseCdcMirrorTables states what the contract limits (databaseName 1 to 63, tables at least one of at most 130): a request that cannot name a table is a
// 400 validation_failed, before any task is made and also by a build that has no runner.
func TestReleaseCdcMirrorTablesChecksItsMembers(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	const ok = `"confirm":"release the tables"`
	for name, body := range map[string]string{
		"no tables":       `{"databaseName":"shop","tables":[],` + ok + `}`,
		"tables left out": `{"databaseName":"shop",` + ok + `}`,
		"no database":     `{"tables":["public.t"],` + ok + `}`,
		"long database":   `{"databaseName":"` + strings.Repeat("d", 64) + `","tables":["public.t"],` + ok + `}`,
		"long table":      `{"databaseName":"shop","tables":["public.` + strings.Repeat("t", 130) + `"],` + ok + `}`,
		"not schema.tbl":  `{"databaseName":"shop","tables":["t"],` + ok + `}`,
	} {
		t.Log("case:", name)
		w := e.do(req{method: "POST", path: "/api/v1/cdc/release", bearer: admin, tls: true, body: body})
		wantProblem(t, w, 400, "validation_failed")
	}
	// A valid request goes on to the runner, which this build does not have.
	w := e.do(req{method: "POST", path: "/api/v1/cdc/release", bearer: admin, tls: true, body: `{"databaseName":"shop","tables":["public.t"],` + ok + `}`})
	wantProblem(t, w, 503, "runner_unavailable")
}
