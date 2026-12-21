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
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	backupsettings "github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// fakeBackup answers like internal/backup/service with fixed data.
type fakeBackup struct {
	disabled bool
	// waiting is the restart card while instances wait for the archive restart (issue 114): the overview says so and a run is refused.
	waiting *restartcard.Card
	patch    string
	created  service.CreateRepositoryRequest
	filter   catalog.BackupFilter
	taskFake
	scheduleFake
	tooShort bool
	pointsFake
	switchFake
	restoreFake
	credFake
	retentionFake
	serverSettingsFake
	repositoryDeleteFake
}

func (f *fakeBackup) off() error {
	if f.disabled {
		return service.ErrDisabled
	}
	return nil
}

func (f *fakeBackup) Overview(context.Context) (map[string]any, error) {
	if f.disabled {
		return map[string]any{"enabled": false, "paused": false}, nil
	}
	out := map[string]any{"enabled": true, "paused": false, "repositories": []map[string]any{{"id": 1, "name": "main", "state": "ready"}}}
	if f.waiting != nil {
		out["archiving"] = map[string]any{"state": "waitingForRestart", "restart": *f.waiting}
		out["runReadiness"] = service.RunReadiness(*f.waiting)
	} else {
		out["runReadiness"] = service.RunReadiness(restartcard.Card{})
	}
	if f.archiving != nil {
		out["archiving"] = f.archiving
	}
	return out, nil
}
func (f *fakeBackup) Settings(context.Context) (backupsettings.Settings, error) {
	return backupsettings.Defaults(), nil
}
func (f *fakeBackup) UpdateSettings(_ context.Context, patch []byte) (backupsettings.Settings, error) {
	f.patch = string(patch)
	if strings.Contains(f.patch, "bogus") {
		return backupsettings.Settings{}, &service.ValidationError{Field: "settings", Message: "unknown setting"}
	}
	return backupsettings.Defaults(), nil
}
func (f *fakeBackup) Repositories(context.Context, int, string) (service.Page[map[string]any], error) {
	return service.Page[map[string]any]{Items: []map[string]any{{"id": 1, "name": "main", "kind": "directory", "state": "ready", "directory": "/var/lib/kingres/repo"}}}, f.off()
}
func (f *fakeBackup) Repository(_ context.Context, id int64) (map[string]any, error) {
	if id != 1 {
		return nil, service.ErrNotFound
	}
	return map[string]any{"id": 1, "name": "main", "kind": "directory", "state": "ready", "encryption": "none"}, f.off()
}
func (f *fakeBackup) CreateRepository(_ context.Context, req service.CreateRepositoryRequest, _ string) (map[string]any, error) {
	f.created = req
	if req.Name == "foreign" {
		return nil, repo.ErrBelongsToAnotherCluster
	}
	out := map[string]any{"id": 2, "name": req.Name, "kind": req.Kind, "state": "new", "encryption": "none"}
	if req.Encryption != "" {
		out["encryption"] = req.Encryption
	}
	if req.Encryption == "shared-key" {
		out["recoverySheet"] = map[string]any{"key": "kingres-shared-key-v1:AAAAA", "clusterId": "c1", "repositoryId": 2, "repository": req.Name, "mode": "shared-key"}
	}
	return out, f.off()
}
func (f *fakeBackup) Archive(context.Context) (map[string]any, error) {
	return map[string]any{"lineages": []map[string]any{{"lineageId": 1, "groupId": 0, "hasGap": false, "lastArchived": "000000010000000000000004",
		"timelines": []map[string]any{{"timeline": 1, "first": "000000010000000000000001", "last": "000000010000000000000004", "count": 4}}}}}, f.off()
}
func (f *fakeBackup) Lineages(context.Context, int, string) (service.Page[map[string]any], error) {
	return service.Page[map[string]any]{Items: []map[string]any{{"id": 1, "repositoryId": 1, "groupId": 0, "systemIdentifier": "7714", "state": "archiving"}}}, f.off()
}
func (f *fakeBackup) Backups(_ context.Context, fl catalog.BackupFilter, _ int, _ string) (service.Page[map[string]any], error) {
	f.filter = fl
	n := "20261201T121852Z-F"
	return service.Page[map[string]any]{Items: []map[string]any{{"id": 1, "lineageId": 1, "label": n, "kind": "full", "state": "complete", "pgMajor": 18, "sizeBytes": 10, "storedBytes": 10, "files": 3}}}, f.off()
}
func (f *fakeBackup) Backup(_ context.Context, id int64) (map[string]any, error) {
	if id != 1 {
		return nil, service.ErrNotFound
	}
	return map[string]any{"id": 1, "lineageId": 1, "label": "20261201T121852Z-F", "kind": "full", "state": "complete", "pgMajor": 18}, f.off()
}

func TestBackupOperationsMatchTheContract(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, admin, opsTok := e.token(auth.RoleReadonly), e.token(auth.RoleAdmin), e.token(auth.RoleOps)
	for _, c := range []struct {
		op, method, path, tok, status string
		code                          int
		body                          any
		leader                        bool
	}{
		{"getBackupOverview", "GET", "/api/v1/backup", ro, "200", 200, nil, false},
		{"getBackupSettings", "GET", "/api/v1/backup/settings", ro, "200", 200, nil, false},
		{"updateBackupSettings", "PATCH", "/api/v1/backup/settings", admin, "200", 200, map[string]any{"archive": map[string]any{"timeoutSeconds": 600}}, true},
		{"listBackupRepositories", "GET", "/api/v1/backup/repositories", ro, "200", 200, nil, false},
		{"createBackupRepository", "POST", "/api/v1/backup/repositories", admin, "201", 201, map[string]any{"name": "second", "kind": "directory", "directory": "/var/lib/kingres/r2"}, true},
		{"getBackupRepository", "GET", "/api/v1/backup/repositories/1", ro, "200", 200, nil, false},
		{"getBackupArchive", "GET", "/api/v1/backup/archive", ro, "200", 200, nil, false},
		{"listBackupLineages", "GET", "/api/v1/backup/lineages", ro, "200", 200, nil, false},
		{"listBackups", "GET", "/api/v1/backup/backups?kind=full&state=complete&lineageId=1", ro, "200", 200, nil, false},
		{"getBackup", "GET", "/api/v1/backup/backups/1", ro, "200", 200, nil, false},
	} {
		w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: c.body})
		if w.Code != c.code {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if err := chk.validateResponse(c.op, c.status, w.Body.Bytes()); err != nil {
			t.Errorf("%s does not match the contract: %v\n%s", c.op, err, w.Body.String())
		}
		if got := forwardsToLeader(operationOf(t, c.op)); got != c.leader {
			t.Errorf("%s: forwarded to the leader is %v, want %v", c.op, got, c.leader)
		}
	}
	if !strings.Contains(fake.patch, "timeoutSeconds") || fake.created.Name != "second" || fake.filter.Kind != "full" || fake.filter.State != "complete" || fake.filter.LineageID == nil || *fake.filter.LineageID != 1 {
		t.Fatalf("what the handlers passed on: %q %+v %+v", fake.patch, fake.created, fake.filter)
	}

	// roles: the settings and the repositories are the administrator's
	for _, c := range []struct{ method, path, tok string }{
		{"PATCH", "/api/v1/backup/settings", opsTok}, {"POST", "/api/v1/backup/repositories", opsTok}, {"PATCH", "/api/v1/backup/settings", ro},
	} {
		if w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: map[string]any{}}); w.Code != 403 {
			t.Errorf("%s %s with a lower role: %d", c.method, c.path, w.Code)
		}
	}

	t.Run("problems", func(t *testing.T) {
		cases := []struct {
			name, method, path, tok string
			body                    any
			code                    int
			problem                 string
		}{
			{"unknown setting", "PATCH", "/api/v1/backup/settings", admin, map[string]any{"bogus": 1}, 400, "validation_failed"},
			{"no such repository", "GET", "/api/v1/backup/repositories/9", ro, nil, 404, "not_found"},
			{"no such backup", "GET", "/api/v1/backup/backups/9", ro, nil, 404, "not_found"},
			{"a repository of another cluster", "POST", "/api/v1/backup/repositories", admin, map[string]any{"name": "foreign", "kind": "directory", "directory": "/var/lib/kingres/r3"}, 409, "repository_belongs_to_another_cluster"},
			{"bad filter", "GET", "/api/v1/backup/backups?kind=weekly", ro, nil, 400, "validation_failed"},
		}
		for _, c := range cases {
			w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: c.body})
			if w.Code != c.code {
				t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
				continue
			}
			var p struct{ Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &p)
			if p.Code != c.problem {
				t.Errorf("%s: code %q, want %q", c.name, p.Code, c.problem)
			}
			if err := chk.validateSchema("Problem", w.Body.Bytes()); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		}
	})

	t.Run("while the feature is off", func(t *testing.T) {
		fake.disabled = true
		defer func() { fake.disabled = false }()
		for _, path := range []string{"/api/v1/backup/repositories", "/api/v1/backup/repositories/1", "/api/v1/backup/archive", "/api/v1/backup/lineages", "/api/v1/backup/backups", "/api/v1/backup/backups/1"} {
			w := e.do(req{method: "GET", path: path, bearer: ro})
			var p struct{ Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &p)
			if w.Code != 409 || p.Code != "backup_disabled" {
				t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
			}
		}
		w := e.do(req{method: "GET", path: "/api/v1/backup", bearer: ro})
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":false`) {
			t.Errorf("the overview of a cluster that never switched it on: %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("a server with no backup service says so", func(t *testing.T) {
		e2 := newEnv(t)
		e2.initialize()
		w := e2.do(req{method: "GET", path: "/api/v1/backup", bearer: e2.token(auth.RoleReadonly)})
		if w.Code != 422 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
}
