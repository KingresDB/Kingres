// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
)

// An operation whose body is optional treats a chunked request (length -1, unknown) with nothing in it as no body, and reads one that has something in it.
func TestAChunkedEmptyBodyIsNoBody(t *testing.T) {
	f := &primariesFake{}
	e := newEnv(t, func(d *Deps) { d.Failover = f })
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	send := func(body string) *httptest.ResponseRecorder {
		hr := httptest.NewRequest("POST", "/api/v1/replication/restore-preferred-primaries", io.NopCloser(strings.NewReader(body)))
		hr.ContentLength = -1
		hr.Header.Set("Content-Type", "application/json")
		hr.Header.Set("Authorization", "Bearer "+admin)
		hr.RemoteAddr = "127.0.0.1:4000"
		w := httptest.NewRecorder()
		e.srv.ServeHTTP(w, hr)
		return w
	}
	if w := send(""); w.Code != http.StatusAccepted {
		t.Fatalf("empty chunked body: %d %s", w.Code, w.Body.String())
	}
	if f.started != 1 || f.last.ShardGroupIDs != nil {
		t.Fatalf("empty chunked body: started %d, groups %v", f.started, f.last.ShardGroupIDs)
	}
	if w := send(`{"shardGroupIds":[3]}`); w.Code != http.StatusAccepted || len(f.last.ShardGroupIDs) != 1 || f.last.ShardGroupIDs[0] != 3 {
		t.Fatalf("chunked body with a member: %d %s, groups %v", w.Code, w.Body.String(), f.last.ShardGroupIDs)
	}
	wantProblem(t, send(`{"shardGroupIds":[]}`), http.StatusBadRequest, "validation_failed")
}
