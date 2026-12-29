// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	backupsettings "github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// serverSettingsFake keeps the overrides of the servers "a" and "b" and merges a PUT as the service does.
type serverSettingsFake struct {
	over map[string]backupsettings.ServerOverride
}

func (f *fakeBackup) known(server string) error {
	if server != "a" && server != "b" {
		return service.ErrNotFound
	}
	return nil
}

func (f *fakeBackup) doc(server string) map[string]any {
	base := backupsettings.Defaults()
	o := f.serverSettingsFake.over[server]
	eff, _ := o.Apply(base)
	return map[string]any{"serverId": server, "overrides": o, "effective": map[string]int{"pushParallelism": eff.Archive.PushParallelism,
		"rateLimitMegabytesPerSecond": eff.Backup.RateLimitMegabytesPerSec, "scratchMemoryMegabytes": eff.Restore.ScratchMemoryMegabytes, "scratchReservePercent": eff.Restore.ScratchReservePercent}}
}

func (f *fakeBackup) SettingsDocument(context.Context) (map[string]any, error) {
	b, _ := backupsettings.Defaults().Marshal()
	out := map[string]any{}
	_ = json.Unmarshal(b, &out)
	servers := map[string]any{}
	for id, o := range f.serverSettingsFake.over {
		servers[id] = o
	}
	out["servers"] = servers
	return out, nil
}

func (f *fakeBackup) ServerSettings(_ context.Context, server string) (map[string]any, error) {
	if err := f.off(); err != nil {
		return nil, err
	}
	if err := f.known(server); err != nil {
		return nil, err
	}
	return f.doc(server), nil
}

func (f *fakeBackup) SetServerSettings(_ context.Context, server string, patch []byte) (map[string]any, error) {
	if err := f.known(server); err != nil {
		return nil, err
	}
	next, err := backupsettings.MergeServer(f.serverSettingsFake.over[server], patch, backupsettings.Defaults())
	var ve *backupsettings.ValidationError
	if errors.As(err, &ve) || errors.Is(err, backupsettings.ErrServerSetting) {
		return nil, &service.ValidationError{Field: "settings", Message: err.Error()}
	}
	if f.serverSettingsFake.over == nil {
		f.serverSettingsFake.over = map[string]backupsettings.ServerOverride{}
	}
	if next.Empty() {
		delete(f.serverSettingsFake.over, server)
	} else {
		f.serverSettingsFake.over[server] = next
	}
	return f.doc(server), nil
}

// The two operations of the settings of one server answer what the contract says, the administrator alone changes them, a change is audited by the names that it touched and is
// forwarded to the leader, a name that cannot be overridden and a value out of its range are 400, a server that is not in the cluster is 404, and getBackupSettings shows the
// overrides of the servers that have one.
func TestServerSettingsMatchTheContract(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, opsTok, admin := e.token(auth.RoleReadonly), e.token(auth.RoleOps), e.token(auth.RoleAdmin)

	w := e.do(req{method: "PUT", path: "/api/v1/backup/servers/a/settings", bearer: admin, body: map[string]any{"pushParallelism": 6, "rateLimitMegabytesPerSecond": 20}})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("setServerBackupSettings", "200", w.Body.Bytes()); err != nil {
		t.Errorf("setServerBackupSettings: %v\n%s", err, w.Body.String())
	}
	var got struct {
		Overrides map[string]int `json:"overrides"`
		Effective map[string]int `json:"effective"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Overrides["pushParallelism"] != 6 || got.Effective["rateLimitMegabytesPerSecond"] != 20 || got.Effective["scratchMemoryMegabytes"] != 1024 {
		t.Fatalf("the answer: %s", w.Body.String())
	}
	// null removes one, a name that is left out stays
	w = e.do(req{method: "PUT", path: "/api/v1/backup/servers/a/settings", bearer: admin, body: map[string]any{"pushParallelism": nil}})
	got.Overrides, got.Effective = nil, nil
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || len(got.Overrides) != 1 || got.Overrides["rateLimitMegabytesPerSecond"] != 20 || got.Effective["pushParallelism"] != 2 {
		t.Fatalf("a null did not remove the value: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "GET", path: "/api/v1/backup/servers/a/settings", bearer: ro})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("getServerBackupSettings", "200", w.Body.Bytes()); err != nil {
		t.Errorf("getServerBackupSettings: %v\n%s", err, w.Body.String())
	}
	// getBackupSettings carries the overrides of the servers that have one
	w = e.do(req{method: "GET", path: "/api/v1/backup/settings", bearer: ro})
	if err := chk.validateResponse("getBackupSettings", "200", w.Body.Bytes()); err != nil {
		t.Errorf("getBackupSettings: %v\n%s", err, w.Body.String())
	}
	var doc struct {
		Servers map[string]map[string]int `json:"servers"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &doc)
	if doc.Servers["a"]["rateLimitMegabytesPerSecond"] != 20 || len(doc.Servers) != 1 {
		t.Fatalf("the settings do not show the override: %s", w.Body.String())
	}
	if !forwardsToLeader(operationOf(t, "setServerBackupSettings")) || !forwardsToLeader(operationOf(t, "getServerBackupSettings")) {
		t.Error("the change and the read must be forwarded to the leader, which has the records")
	}
	var audited bool
	for _, ev := range e.audit.Events() {
		if ev.Action == "setServerBackupSettings" && ev.Details["serverId"] == "a" && ev.Details["settings"] != nil {
			audited = true
		}
	}
	if !audited {
		t.Errorf("no audit event of the change: %+v", e.audit.Events())
	}
	for _, tok := range []string{ro, opsTok} {
		if w := e.do(req{method: "PUT", path: "/api/v1/backup/servers/a/settings", bearer: tok, body: map[string]any{"pushParallelism": 3}}); w.Code != 403 {
			t.Errorf("a change by a role below the administrator: %d", w.Code)
		}
	}
	for _, c := range []struct {
		name, method, path string
		body               any
		code               int
		problem            string
	}{
		{"no such server", "GET", "/api/v1/backup/servers/zz/settings", nil, 404, "not_found"},
		{"no such server to change", "PUT", "/api/v1/backup/servers/zz/settings", map[string]any{"pushParallelism": 3}, 404, "not_found"},
		{"a setting that cannot be overridden", "PUT", "/api/v1/backup/servers/a/settings", map[string]any{"helperDeadlineSeconds": 30}, 400, "validation_failed"},
		{"a value out of its range", "PUT", "/api/v1/backup/servers/a/settings", map[string]any{"pushParallelism": 9}, 400, "validation_failed"},
		{"a value that is not a number", "PUT", "/api/v1/backup/servers/a/settings", map[string]any{"scratchMemoryMegabytes": "big"}, 400, "validation_failed"},
	} {
		w := e.do(req{method: c.method, path: c.path, bearer: admin, body: c.body})
		var p struct{ Code string }
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if w.Code != c.code || p.Code != c.problem {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
			continue
		}
		if err := chk.validateSchema("Problem", w.Body.Bytes()); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
