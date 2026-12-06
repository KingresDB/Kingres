// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
)

// Issue 64: the join of a server to an existing server whose internal API cannot be reached is refused before a task starts, with the
// setting to change (503 service_unavailable with Retry-After, the answer of the add-server side for the same failure), and a server that has
// no internal API of its own says so before it asks anyone (409 internal_api_disabled, the code the member operations already use).
func TestJoinSaysWhenTheInternalAPIOfTheExistingServerIsUnreachable(t *testing.T) {
	fs := &fakeSetup{joinErr: &cluster.UnreachableError{Address: "10.0.0.1:8092", Message: "nothing listens on 10.0.0.1:8092: set internal-listen (environment KINGRES_INTERNAL_LISTEN)"}}
	dir := t.TempDir()
	e := newEnv(t, func(d *Deps) { d.SetupService, d.DataDir = fs, dir })
	tok := readToken(t, e)
	body := map[string]any{"existingNodeAddress": "10.0.0.1:8091", "admin": map[string]any{"username": "admin", "password": "secret-pass-word"},
		"dataPaths": map[string]any{"dataDirectory": dir}, "allowUnpinned": true}
	w := e.do(req{method: "POST", path: "/api/v1/setup/join-cluster", header: map[string]string{"X-Setup-Token": tok}, body: body})
	m := wantProblem(t, w, 503, "service_unavailable")
	d, _ := m["detail"].(string)
	if !strings.Contains(d, "nothing listens on 10.0.0.1:8092") || !strings.Contains(d, "KINGRES_INTERNAL_LISTEN") {
		t.Errorf("detail %q", d)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	if strings.Contains(w.Body.String(), "secret-pass-word") || strings.Contains(e.logs.String(), "secret-pass-word") {
		t.Error("the password is in a response or a log")
	}
}

func TestJoinOfAServerWithoutItsOwnInternalAPIIsRefusedAtOnce(t *testing.T) {
	fs := &fakeSetup{}
	dir := t.TempDir()
	e := newEnv(t, func(d *Deps) { d.SetupService, d.DataDir, d.InternalAPIDisabled = fs, dir, true })
	tok := readToken(t, e)
	body := map[string]any{"existingNodeAddress": "10.0.0.1:8091", "admin": map[string]any{"username": "admin", "password": "x"},
		"dataPaths": map[string]any{"dataDirectory": dir}, "allowUnpinned": true}
	m := wantProblem(t, e.do(req{method: "POST", path: "/api/v1/setup/join-cluster", header: map[string]string{"X-Setup-Token": tok}, body: body}), 409, "internal_api_disabled")
	if d, _ := m["detail"].(string); !strings.Contains(d, "KINGRES_INTERNAL_LISTEN") || !strings.Contains(d, "internal-listen") {
		t.Errorf("detail %q", d)
	}
	if len(fs.joins) != 0 {
		t.Error("a join was started")
	}
}
