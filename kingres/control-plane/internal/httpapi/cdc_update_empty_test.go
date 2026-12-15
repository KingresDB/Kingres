// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
)

// The contract gives CdcSourceUpdate minProperties 1: a body with no member changes nothing and is refused.
func TestUpdateCdcSourceRefusesAnEmptyBody(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	setTransfer(e, true)
	wantProblem(t, e.do(req{method: "PUT", path: "/api/v1/cdc/sources/1", bearer: admin, tls: true, body: `{}`}), http.StatusBadRequest, "validation_failed")
}
