// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// The requests that replace a whole setting list their members as required in the contract. A member that was not sent decodes to the zero value, which for these
// requests is a valid and destructive answer (no memberships, no cluster roles, no retention, no libraries, the checks of upgrades off), so the request is refused
// with the member named, before the service sees it.
func TestReplacingRequestsNeedTheirMembers(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) {
		d.Backup = fake
		d.Ops = &ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}
		d.Upgrade = &upgradesvc.Service{}
	})
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	cases := []struct {
		name, method, path string
		body               any
		fields             []string
	}{
		{"retention without three numbers", "PUT", "/api/v1/backup/repositories/1/retention", map[string]any{"fullCount": 4, "fullDays": 30}, []string{"/incrementalPerFull", "/archiveDays", "/keepRestorePoints"}},
		{"retention with null", "PUT", "/api/v1/backup/repositories/1/retention", `{"fullCount":4,"fullDays":30,"incrementalPerFull":null,"archiveDays":0,"keepRestorePoints":0}`, []string{"/incrementalPerFull"}},
		{"memberships", "PUT", "/api/v1/roles/app/memberships", map[string]any{}, []string{"/memberOf"}},
		{"memberships null", "PUT", "/api/v1/roles/app/memberships", `{"memberOf":null}`, []string{"/memberOf"}},
		{"cluster roles", "PUT", "/api/v1/roles/app/cluster-roles", map[string]any{}, []string{"/clusterRoles"}},
		{"network access", "PUT", "/api/v1/settings/network-access", map[string]any{"tlsRequired": true}, []string{"/revision", "/rules"}},
		{"upgrade settings", "PUT", "/api/v1/upgrade/settings", map[string]any{"checkIntervalSeconds": 86400}, []string{"/checkEnabled", "/fetchEnabled"}},
		{"preload", "PUT", "/api/v1/cluster/preload", map[string]any{"restart": false}, []string{"/libraries"}},
		{"preload plan", "POST", "/api/v1/cluster/preload/plan", map[string]any{}, []string{"/libraries"}},
	}
	for _, c := range cases {
		m := wantProblem(t, e.do(req{method: c.method, path: c.path, bearer: admin, body: c.body}), http.StatusBadRequest, "validation_failed")
		errs, _ := m["errors"].([]any)
		var got []string
		for _, x := range errs {
			got = append(got, x.(map[string]any)["field"].(string))
		}
		if len(got) != len(c.fields) {
			t.Errorf("%s: fields %v, want %v", c.name, got, c.fields)
			continue
		}
		for i := range got {
			if got[i] != c.fields[i] {
				t.Errorf("%s: fields %v, want %v", c.name, got, c.fields)
			}
		}
	}
	if fake.policy != (service.RetentionRequest{}) {
		t.Errorf("a refused retention changed the policy: %+v", fake.policy)
	}
	// An empty list that is sent is an answer, not a missing member.
	w := e.do(req{method: "PUT", path: "/api/v1/backup/repositories/1/retention", bearer: admin,
		body: map[string]any{"fullCount": 4, "fullDays": 30, "incrementalPerFull": 0, "archiveDays": 0, "keepRestorePoints": 0}})
	if w.Code != http.StatusOK {
		t.Errorf("zeros that are sent: %d %s", w.Code, w.Body.String())
	}
}
