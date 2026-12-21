// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
)

// Issue 114: a backup run asked for while an instance still waits for the archive restart is refused with 409 backup_archive_waiting that names the instances, and the
// overview says the same thing beforehand as runReadiness; both answers match the contract.
func TestARunWhileArchivingWaitsForARestartIsRefused(t *testing.T) {
	card := restartcard.Build([]restartcard.Item{
		{ServerID: "s1", Instance: 1, Group: 0, Role: "primary", ArchivePending: true, Pending: []string{"archive_mode"}},
		{ServerID: "s1", Instance: 2, Group: 1, Role: "standby", ArchivePending: true, Pending: []string{"archive_mode"}},
	})
	fake := &fakeBackup{waiting: &card}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ops := e.token(auth.RoleOps)

	w := e.do(req{method: "POST", path: "/api/v1/backup/runs", bearer: ops, body: map[string]any{"kind": "full"}})
	if w.Code != 409 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var p struct {
		Code      string           `json:"code"`
		Detail    string           `json:"detail"`
		Instances []map[string]any `json:"instances"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p.Code != "backup_archive_waiting" || len(p.Instances) != 2 || !strings.Contains(p.Detail, "restart") {
		t.Fatalf("%v %s", err, w.Body.String())
	}

	w = e.do(req{method: "GET", path: "/api/v1/backup", bearer: e.token(auth.RoleReadonly)})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"reason":"archiveWaitingForRestart"`) || !strings.Contains(w.Body.String(), `"ready":false`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("getBackupOverview", "200", w.Body.Bytes()); err != nil {
		t.Fatalf("%v\n%s", err, w.Body.String())
	}

	// nothing waits: the run starts and the overview says it is ready
	fake.waiting = nil
	if w = e.do(req{method: "POST", path: "/api/v1/backup/runs", bearer: ops, body: map[string]any{"kind": "full"}}); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "GET", path: "/api/v1/backup", bearer: e.token(auth.RoleReadonly)})
	if !strings.Contains(w.Body.String(), `"ready":true`) {
		t.Fatalf("%s", w.Body.String())
	}
	if err := chk.validateResponse("getBackupOverview", "200", w.Body.Bytes()); err != nil {
		t.Fatalf("%v\n%s", err, w.Body.String())
	}
}
