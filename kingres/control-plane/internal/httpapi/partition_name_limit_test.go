// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// The parameter partitionName of an operation on an existing partition has maxLength 63, the limit of a PostgreSQL name (a partition made with SQL may have 58 to 63 bytes); 64 bytes is refused as a path parameter. The names that the API creates stay at 57 bytes (ops.checkPartitionName).
func TestPartitionNameParameterStopsAt63(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Ops = &ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)} })
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	long := strings.Repeat("p", 64)
	base := "/api/v1/databases/d/schemas/s/tables/t/partitions/"
	for _, c := range []struct{ method, path string }{
		{"DELETE", base + long},
		{"POST", base + long + "/detach"},
		{"PUT", base + long + "/storage"},
	} {
		m := wantProblem(t, e.do(req{method: c.method, path: c.path, bearer: admin, body: `{}`}), http.StatusBadRequest, "validation_failed")
		errs, _ := m["errors"].([]any)
		if len(errs) == 0 || errs[0].(map[string]any)["field"] != "partitionName" {
			t.Errorf("%s %s: errors %v", c.method, c.path, m["errors"])
		}
	}
}

// A partition that SQL made with a name of 58 to 63 bytes can be detached, dropped and given a storage: the parameter is not what refuses it.
func TestPartitionNameOfAnExistingPartitionMayHave63Bytes(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Ops = &ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)} })
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	base := "/api/v1/databases/d/schemas/s/tables/t/partitions/"
	for _, n := range []int{58, 63} {
		long := strings.Repeat("p", n)
		for _, c := range []struct{ method, path string }{
			{"DELETE", base + long},
			{"POST", base + long + "/detach"},
			{"PUT", base + long + "/storage"},
		} {
			func() {
				defer func() { _ = recover() }() // the service of the test has no backend: reaching it is the point
				w := e.do(req{method: c.method, path: c.path, bearer: admin, body: `{}`})
				if strings.Contains(w.Body.String(), `"partitionName"`) {
					t.Errorf("%s %s (%d bytes): the parameter refused it: %s", c.method, c.path, n, w.Body.String())
				}
			}()
		}
	}
}
