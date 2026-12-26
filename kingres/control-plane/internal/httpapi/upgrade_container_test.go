// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// A container that has no upgrade service (no internal API) still answers the status, with what it runs and how it is upgraded, and every other operation
// of the upgrade says that the image is replaced.
func TestUpgradeOfAContainerDeployment(t *testing.T) {
	e := newEnv(t, func(d *Deps) {
		d.ImageServer = &upgradesvc.ServerState{ServerID: "host1", Name: "host1", Version: "0.6.0", Platform: "deb13-amd64", Packages: []string{}, FromImage: true, Orchestrator: "none"}
	})
	e.initialize()
	tok := e.token(auth.RoleAdmin)
	w := e.do(req{method: "GET", path: "/api/v1/upgrade", bearer: tok})
	if w.Code != 200 {
		t.Fatalf("status: %d %s", w.Code, w.Body.String())
	}
	if err := newSchemaChecker(t).validateResponse("getUpgradeStatus", "200", w.Body.Bytes()); err != nil {
		t.Error(err)
	}
	got := decode(t, w)
	srv := got["servers"].([]any)[0].(map[string]any)
	if got["method"] != "containerImage" || got["state"] != "none" || srv["version"] != "0.6.0" || srv["fromImage"] != true {
		t.Errorf("status %v", got)
	}
	for _, path := range []string{"/api/v1/upgrade/releases", "/api/v1/upgrade/settings", "/api/v1/upgrade/keys"} {
		w = e.do(req{method: "GET", path: path, bearer: tok})
		p := wantProblem(t, w, 422, "unsupported_operation")
		if d, _ := p["detail"].(string); !strings.Contains(d, "container deployment") || !strings.Contains(d, "same data volume") || !strings.Contains(d, "upgrade.md") {
			t.Errorf("%s: %q", path, d)
		}
	}

	plain := newEnv(t)
	plain.initialize()
	w = plain.do(req{method: "GET", path: "/api/v1/upgrade", bearer: plain.token(auth.RoleAdmin)})
	if p := wantProblem(t, w, 422, "unsupported_operation"); strings.Contains(p["detail"].(string), "container") {
		t.Errorf("a server that is no container: %v", p["detail"])
	}
}

func TestImageMethod(t *testing.T) {
	img := func(o string) upgradesvc.ServerState { return upgradesvc.ServerState{FromImage: true, Orchestrator: o} }
	for _, c := range []struct {
		in   []upgradesvc.ServerState
		want string
	}{
		{nil, ""},
		{[]upgradesvc.ServerState{img("none")}, "containerImage"},
		{[]upgradesvc.ServerState{img("kubernetes"), img("kubernetes")}, "kubernetesOperator"},
		{[]upgradesvc.ServerState{img("kubernetes"), img("none")}, "containerImage"},
		{[]upgradesvc.ServerState{img("none"), {}}, ""},
	} {
		if got := upgradesvc.ImageMethod(c.in); got != c.want {
			t.Errorf("%+v: %q, want %q", c.in, got, c.want)
		}
	}
}
