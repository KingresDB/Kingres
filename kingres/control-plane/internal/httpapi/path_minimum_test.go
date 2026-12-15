// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// The operations whose handler needs no service before it reads the path (the others need a service that these tests do not build and are covered through
// TestPathIntegersHaveTheirMinimum). A path parameter that the contract gives a minimum is refused at the parameter, 400 with the parameter named, and is not looked up as an id that cannot exist.
func TestPathParametersWithAMinimum(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Ops = &ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)} })
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	db := "/api/v1/databases/d"
	for _, c := range []struct{ method, path, field string }{
		{"GET", db + "/ledger/check-reports/0", "reportId"},
		{"GET", db + "/ledger/bundles/0", "bundleId"},
	} {
		w := e.do(req{method: c.method, path: c.path, bearer: admin, tls: true})
		if w.Code == http.StatusNotFound || w.Code == http.StatusMethodNotAllowed {
			t.Errorf("%s %s: no such route (%d)", c.method, c.path, w.Code)
			continue
		}
		m := wantProblem(t, w, http.StatusBadRequest, "validation_failed")
		errs, _ := m["errors"].([]any)
		if len(errs) == 0 || errs[0].(map[string]any)["field"] != c.field {
			t.Errorf("%s %s: errors %v, want %s", c.method, c.path, m["errors"], c.field)
		}
	}
}

// The helpers that every other call site uses: a value below the minimum is a 400 naming the parameter, a value that is not an integer is the type error and not a second one.
func TestPathIntegersHaveTheirMinimum(t *testing.T) {
	for _, c := range []struct {
		value string
		min   int64
		want  int
	}{{"0", 1, 1}, {"-1", 1, 1}, {"1", 1, 0}, {"abc", 1, 1}, {"0", 0, 0}, {"-1", 0, 1}} {
		r := httptest.NewRequest("GET", "/x", nil)
		r.SetPathValue("id", c.value)
		pp := newParams(r)
		pp.pathInt64Min("id", c.min)
		pp32 := newParams(r)
		pp32.pathInt32Min("id", int32(c.min))
		if len(pp.errs) != c.want || len(pp32.errs) != c.want {
			t.Errorf("value %q min %d: %d and %d errors, want %d", c.value, c.min, len(pp.errs), len(pp32.errs), c.want)
		}
	}
}
