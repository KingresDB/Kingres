// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
)

// dropDatabase declares the type-the-name confirmation as a required query parameter; a drop without it, or with another
// name, is refused before anything is looked at.
func TestDropDatabaseNeedsItsConfirmation(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	for _, path := range []string{
		"/api/v1/databases/shop",
		"/api/v1/databases/shop?confirm=",
		"/api/v1/databases/shop?confirm=other",
	} {
		m := wantProblem(t, e.do(req{method: "DELETE", path: path, bearer: admin}), http.StatusBadRequest, "validation_failed")
		errs, _ := m["errors"].([]any)
		if len(errs) != 1 || errs[0].(map[string]any)["field"] != "confirm" {
			t.Errorf("DELETE %s: errors = %v, want one error on confirm", path, m["errors"])
		}
	}
	// With the confirmation the request goes on (this environment has no operations service: 422).
	wantProblem(t, e.do(req{method: "DELETE", path: "/api/v1/databases/shop?confirm=shop", bearer: admin}), http.StatusUnprocessableEntity, "unsupported_operation")
}
