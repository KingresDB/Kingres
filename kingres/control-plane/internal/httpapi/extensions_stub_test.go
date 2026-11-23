// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

// TestExtensionOperationsAreInTheContractBeforeTheirCode: every operation of contract 0.30.0 is routed, needs its role and, while its code does not exist,
// has no handler and so answers 422 unsupported_operation to a caller that has the role.
// extensionOperationIDs are the operations of contract 0.30.0 (tag Extensions).
var extensionOperationIDs = []string{
	"listExtensionCatalog", "getExtensionCatalogEntry", "getExtensionPackages", "listDatabaseExtensions", "installDatabaseExtension",
	"updateDatabaseExtension", "removeDatabaseExtension", "getDatabaseExtensionCatalogue", "planDatabaseExtensionSwitch",
	"getDatabaseFeatureSet", "getPreloadLibraries", "setPreloadLibraries", "checkPreloadLibraries",
}

func TestExtensionOperationsAreInTheContractBeforeTheirCode(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	byID := map[string]contract.Operation{}
	for _, op := range contract.Operations() {
		byID[op.ID] = op
	}
	for _, id := range extensionOperationIDs {
		op, ok := byID[id]
		if !ok {
			t.Fatalf("handler %s is not an operation of the contract", id)
		}
		path := concretePath(op.Path)
		if w := e.do(req{method: op.Method, path: path, body: bodyFor0(op.Method)}); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: status %d, want 401", id, w.Code)
		}
		if op.Role == "kingres_admin" {
			if w := e.do(req{method: op.Method, path: path, bearer: e.token(auth.RoleReadonly), body: bodyFor0(op.Method)}); w.Code != http.StatusForbidden {
				t.Errorf("%s as readonly: status %d, want 403", id, w.Code)
			}
		}
		wantProblem(t, e.do(req{method: op.Method, path: path, bearer: e.token(auth.RoleAdmin), body: bodyFor0(op.Method)}), 422, "unsupported_operation")
	}
}
