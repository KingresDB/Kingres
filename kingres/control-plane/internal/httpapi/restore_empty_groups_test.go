// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

type primariesFake struct {
	Failoverer
	started int
	last    failover.RestoreRequest
}

func (f *primariesFake) StartRestore(_ context.Context, _ string, req failover.RestoreRequest) (*task.Task, *failover.Plan, error) {
	f.started++
	f.last = req
	return &task.Task{ID: 1}, nil, nil
}

// The contract gives shardGroupIds at least one item. An empty list used to mean every group; the member is left out for that.
func TestRestoreRefusesAnEmptyGroupList(t *testing.T) {
	f := &primariesFake{}
	e := newEnv(t, func(d *Deps) { d.Failover = f })
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/replication/restore-preferred-primaries", bearer: admin, body: `{"shardGroupIds":[]}`}), http.StatusBadRequest, "validation_failed")
	if f.started != 0 {
		t.Fatalf("a refused request started a restore")
	}
	if w := e.do(req{method: "POST", path: "/api/v1/replication/restore-preferred-primaries", bearer: admin, body: `{"shardGroupIds":[1]}`}); w.Code != http.StatusAccepted {
		t.Fatalf("one group: %d %s", w.Code, w.Body.String())
	}
}
