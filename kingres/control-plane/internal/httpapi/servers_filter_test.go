// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
)

// listServers declares the query parameters status and serverGroup; they must narrow the list, and a status that is not
// a ServerStatus is a 400 as for every other enum filter.
func TestListServersHonoursItsFilters(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	rack := func(s string) *string { return &s }
	mk := func(id string, group *string) api.Server {
		return api.Server{ID: id, Address: id + ":8091", Hostname: id, Status: "live", ServerGroup: group, Instances: []api.Instance{}}
	}
	e.mem.ServerList = []api.Server{mk("h1", rack("rack-a")), mk("h2", rack("rack-b")), mk("h3", nil)}
	tok := e.token(auth.RoleReadonly)

	ids := func(query string) []string {
		t.Helper()
		w := e.do(req{method: "GET", path: "/api/v1/servers" + query, bearer: tok})
		if w.Code != http.StatusOK {
			t.Fatalf("GET /servers%s = %d: %s", query, w.Code, w.Body.String())
		}
		out := []string{}
		for _, it := range decode(t, w)["items"].([]any) {
			out = append(out, it.(map[string]any)["id"].(string))
		}
		return out
	}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"h1", "h2", "h3"}},
		{"?serverGroup=rack-b", []string{"h2"}},
		{"?serverGroup=nowhere", []string{}},
		{"?status=live", []string{"h1", "h2", "h3"}},
		{"?status=dead", []string{}},
		{"?status=live&serverGroup=rack-a", []string{"h1"}},
	} {
		got := ids(tc.query)
		if len(got) != len(tc.want) {
			t.Errorf("GET /servers%s = %v, want %v", tc.query, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("GET /servers%s = %v, want %v", tc.query, got, tc.want)
				break
			}
		}
	}
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/servers?status=zzz", bearer: tok}), http.StatusBadRequest, "validation_failed")
}
