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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The stored LDAP bind password is held out of 0.3.0: the write, the activation and the delete answer 422 unsupported_operation with the sentence of the release.
func TestStoredBindPasswordOperationsAreHeldOut(t *testing.T) {
	restore := secretstore.SetStoredPasswordAvailable(false)
	defer restore()
	e := newEnv(t, withOps(&ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}))
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"PUT", "/api/v1/settings/ldap-bind-secrets/dir", map[string]any{"password": "fine-password", "servers": []string{"ldap.example.org"}, "bindDn": "cn=svc", "acknowledgeClearPassword": true}},
		{"POST", "/api/v1/settings/ldap-bind-secrets/dir/activation", map[string]any{"generation": 1}},
		{"DELETE", "/api/v1/settings/ldap-bind-secrets/dir", nil},
	} {
		w := e.do(req{method: c.method, path: c.path, bearer: admin, body: c.body})
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "unsupported-operation") || !strings.Contains(w.Body.String(), secretstore.HeldOutMessage) {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body.String())
		}
	}
}
