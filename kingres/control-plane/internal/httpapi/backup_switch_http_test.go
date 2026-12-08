// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/walallowance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// switchFake answers the two operations of the switch-on and the switch-off; it validates the body as the service does, so that the test sees the problems of the real
// validation.
type switchFake struct {
	enableReq   service.EnableRequest
	disableReq  service.DisableRequest
	enableCalls int
	failWith    error
}

func (f *switchFake) StartEnable(_ context.Context, req service.EnableRequest, actor string) (task.Task, error) {
	f.enableCalls++
	f.enableReq = req
	if _, _, _, err := service.ValidateEnable(req); err != nil {
		return task.Task{}, err
	}
	if f.failWith != nil {
		return task.Task{}, f.failWith
	}
	_ = actor
	return backupFakeTask("backup.enable", "cluster", "backup-enable"), nil
}

func (f *switchFake) StartDisable(_ context.Context, req service.DisableRequest, _ string) (task.Task, error) {
	f.disableReq = req
	if req.Confirm != "disable" {
		return task.Task{}, &service.ValidationError{Field: "confirm", Message: "type disable to confirm"}
	}
	if f.failWith != nil {
		return task.Task{}, f.failWith
	}
	return backupFakeTask("backup.disable", "cluster", "backup-enable"), nil
}

func TestEnableAndDisableMatchTheContract(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, opsTok, admin := e.token(auth.RoleReadonly), e.token(auth.RoleOps), e.token(auth.RoleAdmin)
	good := map[string]any{"repositoryId": 1, "acknowledgeReload": true, "restorePointSchedule": map[string]any{"mode": "interval", "everyMinutes": 30},
		"walDevicePolicy": []map[string]any{{"serverId": "s1", "autoAbandonPercent": 80}, {"serverId": "s2", "acknowledgeSharedDevice": true}}}
	for _, c := range []struct {
		op, path string
		body     any
	}{
		{"enableBackup", "/api/v1/backup/enable", good},
		{"disableBackup", "/api/v1/backup/disable", map[string]any{"confirm": "disable", "acknowledgeChainBreak": true}},
	} {
		w := e.do(req{method: "POST", path: c.path, bearer: admin, body: c.body})
		if w.Code != 202 {
			t.Fatalf("%s: %d %s", c.op, w.Code, w.Body.String())
		}
		if err := chk.validateSchema("Task", w.Body.Bytes()); err != nil {
			t.Errorf("%s: %v", c.op, err)
		}
		if !forwardsToLeader(operationOf(t, c.op)) {
			t.Errorf("%s is not forwarded to the leader", c.op)
		}
	}
	if fake.enableReq.RestorePointSchedule == nil || fake.enableReq.RestorePointSchedule.EveryMinutes != 30 || len(fake.enableReq.WalDevicePolicy) != 2 ||
		fake.enableReq.WalDevicePolicy[0].AutoAbandonPercent == nil || *fake.enableReq.WalDevicePolicy[0].AutoAbandonPercent != 80 || fake.disableReq.Confirm != "disable" {
		t.Fatalf("what the handlers passed on: %+v %+v", fake.enableReq, fake.disableReq)
	}

	t.Run("roles", func(t *testing.T) {
		for _, tok := range []string{ro, opsTok} {
			for _, p := range []string{"/api/v1/backup/enable", "/api/v1/backup/disable"} {
				if w := e.do(req{method: "POST", path: p, bearer: tok, body: good}); w.Code != 403 {
					t.Errorf("%s with a role below administrator: %d", p, w.Code)
				}
			}
		}
	})

	t.Run("problems", func(t *testing.T) {
		with := func(m map[string]any, k string, v any) map[string]any {
			out := map[string]any{}
			for a, b := range m {
				out[a] = b
			}
			if v == nil {
				delete(out, k)
			} else {
				out[k] = v
			}
			return out
		}
		for _, c := range []struct {
			name, path string
			body       any
			fail       error
			code       int
			problem    string
		}{
			{"no restore point choice", "enable", with(good, "restorePointSchedule", nil), nil, 400, "validation_failed"},
			{"no acknowledgement of the reload", "enable", with(good, "acknowledgeReload", false), nil, 400, "validation_failed"},
			{"an interval that cron cannot say", "enable", with(good, "restorePointSchedule", map[string]any{"mode": "interval", "everyMinutes": 7}), nil, 400, "validation_failed"},
			{"both choices for a server", "enable", with(good, "walDevicePolicy", []map[string]any{{"serverId": "s1", "autoAbandonPercent": 80, "acknowledgeSharedDevice": true}}), nil, 400, "validation_failed"},
			{"a level out of range", "enable", with(good, "walDevicePolicy", []map[string]any{{"serverId": "s1", "autoAbandonPercent": 20}}), nil, 400, "validation_failed"},
			{"a member the contract does not have", "enable", with(good, "engine", "pgbackrest"), nil, 400, "validation_failed"},
			{"a server lacks the helper", "enable", good, &service.RequirementError{Problems: []string{"s3: the helper is not there"}}, 409, "server_requirement_missing"},
			{"a choice is missing for the shared device", "enable", good, &service.WalChoiceError{Servers: []string{"s2"}}, 409, "wal_device_choice_required"},
			{"the shared device is too small for the backlog", "enable", good, &service.WalTooSmallError{Shortfalls: []walallowance.Shortfall{{Server: "s2", Device: "/dev/sdb1 xfs", NeedBytes: 5 << 30, FreeBytes: 4 << 30, AllowanceBytes: 1 << 30, Segments: 64, Instances: 1}}}, 409, "wal_device_too_small"},
			{"another operation runs", "enable", good, task.ErrSubjectBusy, 409, "operation_in_progress"},
			{"the repository is not reachable", "enable", good, service.ErrUnreachable, 409, "repository_unreachable"},
			{"the recovery sheet was never checked", "enable", good, fmt.Errorf("%w: main holds the key", service.ErrKeySheetUnchecked), 409, "key_sheet_unchecked"},
			{"a switch-off without the word", "disable", map[string]any{"confirm": "yes", "acknowledgeChainBreak": true}, nil, 400, "validation_failed"},
			{"a switch-off while off", "disable", map[string]any{"confirm": "disable", "acknowledgeChainBreak": true}, service.ErrDisabled, 409, "backup_disabled"},
		} {
			fake.failWith = c.fail
			w := e.do(req{method: "POST", path: "/api/v1/backup/" + c.path, bearer: admin, body: c.body})
			var p struct{ Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &p)
			if w.Code != c.code || p.Code != c.problem {
				t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
			}
		}
		fake.failWith = nil
	})
}
