// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
)

type repositoryDeleteFake struct{ removed int64 }

// DeleteRepository: 9 is no repository, 7 is one that something still needs, any other is removed.
func (f *fakeBackup) DeleteRepository(_ context.Context, id int64, actor string) error {
	f.removed, f.actor = id, actor
	switch id {
	case 9:
		return service.ErrNotFound
	case 7:
		return &catalog.InUseError{Reasons: []string{"a schedule names it", "it holds 3 backup(s) that retention still keeps"}}
	}
	return nil
}

func TestDeletingARepositoryMatchesTheContract(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	opsTok, admin := e.token(auth.RoleOps), e.token(auth.RoleAdmin)

	if w := e.do(req{method: "DELETE", path: "/api/v1/backup/repositories/3", bearer: admin}); w.Code != 204 {
		t.Fatalf("removing: %d %s", w.Code, w.Body.String())
	}
	if fake.removed != 3 || fake.actor == "" {
		t.Fatalf("what the handler passed on: %d by %q", fake.removed, fake.actor)
	}
	if !forwardsToLeader(operationOf(t, "deleteBackupRepository")) {
		t.Error("a repository is removed on the leader")
	}
	// the audit event names the repository
	var audited bool
	for _, ev := range e.audit.Events() {
		if ev.Action == "deleteBackupRepository" && ev.Details["repositoryId"] != nil {
			audited = true
		}
	}
	if !audited {
		t.Errorf("no audit event of the removal: %+v", e.audit.Events())
	}
	// only an administrator
	if w := e.do(req{method: "DELETE", path: "/api/v1/backup/repositories/3", bearer: opsTok}); w.Code != 403 {
		t.Errorf("operator: %d", w.Code)
	}

	for _, c := range []struct {
		name, path string
		code       int
		problem    string
		detail     string
	}{
		{"no such repository", "/api/v1/backup/repositories/9", 404, "not_found", ""},
		{"a repository that is still needed", "/api/v1/backup/repositories/7", 409, "repository_in_use", "a schedule names it; it holds 3 backup(s)"},
	} {
		w := e.do(req{method: "DELETE", path: c.path, bearer: admin})
		var p struct{ Code, Detail string }
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if w.Code != c.code || p.Code != c.problem || !strings.Contains(p.Detail, c.detail) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
			continue
		}
		if err := chk.validateSchema("Problem", w.Body.Bytes()); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
