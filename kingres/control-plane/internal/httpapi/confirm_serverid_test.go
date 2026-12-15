// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// The two confirmations of a reminder take an optional serverId: absent means every server, and a member that is present is a ServerId of the contract (1 to 255
// characters). An empty serverId is a mistake that is refused, not "every server" answered with 200.
func TestConfirmationsRefuseAnEmptyServerID(t *testing.T) {
	e := newEnv(t, withOps(&ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}))
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	for _, path := range []string{
		"/api/v1/settings/ldap-bind-secrets/dir/directory-confirmation",
		"/api/v1/secrets/s-1/rotation-confirmation",
	} {
		for name, body := range map[string]any{"empty": map[string]any{"serverId": ""}, "too long": map[string]any{"serverId": strings.Repeat("h", 256)}} {
			m := wantProblem(t, e.do(req{method: "POST", path: path, bearer: admin, body: body}), 400, "validation_failed")
			errs, _ := m["errors"].([]any)
			if len(errs) != 1 || errs[0].(map[string]any)["field"] != "/serverId" {
				t.Errorf("POST %s with a serverId that is %s: errors = %v, want one error on /serverId", path, name, m["errors"])
			}
		}
		// A body without the member, and no body at all, are not refused here: they mean every server and reach the service.
		for _, r := range []req{{method: "POST", path: path, bearer: admin, body: map[string]any{}}, {method: "POST", path: path, bearer: admin}} {
			if w := e.do(r); w.Code == 400 {
				t.Errorf("POST %s without a serverId: %d %s", path, w.Code, w.Body.String())
			}
		}
	}
}
