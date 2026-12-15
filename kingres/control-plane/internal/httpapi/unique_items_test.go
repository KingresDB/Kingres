// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// RoleMembershipsRequest.memberOf and RoleClusterRolesRequest.clusterRoles declare uniqueItems: a value sent twice is refused, and the field names the second one.
func TestRoleListsRefuseARepeatedValue(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Ops = &ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)} })
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	for _, c := range []struct{ path, body, field string }{
		{"/api/v1/roles/app/memberships", `{"memberOf":["a","b","a"]}`, "/memberOf/2"},
		{"/api/v1/roles/app/cluster-roles", `{"clusterRoles":["kingres_ops","kingres_ops"]}`, "/clusterRoles/1"},
	} {
		m := wantProblem(t, e.do(req{method: "PUT", path: c.path, bearer: admin, body: c.body}), http.StatusBadRequest, "validation_failed")
		errs, _ := m["errors"].([]any)
		if len(errs) != 1 || errs[0].(map[string]any)["field"] != c.field {
			t.Errorf("%s: errors %v, want one at %s", c.path, m["errors"], c.field)
		}
	}
}
