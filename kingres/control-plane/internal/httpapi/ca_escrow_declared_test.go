// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contracttest"
)

// setCaEscrow goes through needMembers, which answers 409 internal_api_disabled when the internal API is off, so the contract declares 409.
func TestSetCaEscrowDeclaresItsConflict(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.InternalAPIDisabled = true })
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	w := e.do(req{method: "PUT", path: "/api/v1/certificate-authority/escrow", bearer: admin, body: `{"enabled":true}`})
	wantProblem(t, w, http.StatusConflict, "internal_api_disabled")
	for _, op := range contracttest.Load(t).Operations {
		if op.ID != "setCaEscrow" {
			continue
		}
		for _, st := range op.Responses {
			if st == "409" {
				return
			}
		}
		t.Fatalf("setCaEscrow answers 409 and does not declare it: %v", op.Responses)
	}
	t.Fatal("setCaEscrow is not in the contract")
}
