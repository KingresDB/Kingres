// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
)

// A NUL byte or bytes that are not UTF-8 in a path parameter or a query value are 400 validation_failed, after authentication (an anonymous caller still gets 401).
func TestPathAndQueryTextWithNULIsRefused(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	tok := e.token(auth.RoleAdmin)
	for _, path := range []string{
		"/api/v1/databases/a%00b",
		"/api/v1/servers/%ff%fe",
		"/api/v1/alerts?severity=%00",
		"/api/v1/databases?cursor=a%00",
	} {
		m := wantProblem(t, e.do(req{method: "GET", path: path, bearer: tok}), 400, "validation_failed")
		if errs, _ := m["errors"].([]any); len(errs) == 0 {
			t.Errorf("%s: no field named: %v", path, m)
		}
		wantProblem(t, e.do(req{method: "GET", path: path}), 401, "unauthenticated")
	}
	// A name with text is not touched.
	if w := e.do(req{method: "GET", path: "/api/v1/databases/shop", bearer: tok}); w.Code == 400 {
		t.Errorf("a plain name: %d %s", w.Code, w.Body.String())
	}
}
