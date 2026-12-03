// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// documentedStatuses reads the responses of an operation from the contract.
func documentedStatuses(t *testing.T, id string) map[string]bool {
	t.Helper()
	doc := loadSpec(t)
	paths, _ := doc.Raw["paths"].(map[string]any)
	for _, item := range paths {
		for _, m := range []string{"get", "post", "put", "patch", "delete"} {
			op, _ := item.(map[string]any)[m].(map[string]any)
			if op != nil && op["operationId"] == id {
				out := map[string]bool{}
				for k := range op["responses"].(map[string]any) {
					out[k] = true
				}
				return out
			}
		}
	}
	t.Fatalf("operation %s is not in the contract", id)
	return nil
}

// The status that a handler answers is a status that the contract documents for the operation, for every family of the tag: the reads, the settings, the releases, the run
// and its control, the state, the keys and the uploads. A refusal of a role is 403 and of a missing token 401, which every authenticated operation lists.
func TestTheUpgradeOperationsAnswerOnlyWhatTheContractDocuments(t *testing.T) {
	e, svc, tasks, repo := upgradeEnv(t, "0.2.0")
	admin, ro := e.token(auth.RoleAdmin), e.token(auth.RoleReadonly)
	e.do(req{method: "POST", path: "/api/v1/upgrade/check", bearer: admin})
	run := task.Task{ID: 50, Kind: clusterupgrade.Kind, State: task.Running, Input: []byte(`{"version":"0.3.0"}`), CreatedAt: time.Now(), UpdatedAt: time.Now()}
	tasks.put(run)
	other := task.Task{ID: 60, Kind: "rebalance", State: task.Running}
	tasks.put(other)

	type c struct {
		op, method, path string
		body             any
		bearer           string
		want             int
		setup            func()
	}
	good := map[string]any{"version": "0.3.0", "confirm": "0.3.0", "confirmBackup": true, "acceptOutageGroups": []int{}, "acceptVisibilityGap": false}
	cases := []c{
		// reads
		{"getUpgradeStatus", "GET", "/api/v1/upgrade", nil, ro, 200, nil},
		{"getUpgradeStatus", "GET", "/api/v1/upgrade", nil, "", 401, nil},
		{"getUpgradeSettings", "GET", "/api/v1/upgrade/settings", nil, ro, 200, nil},
		{"listUpgradeReleases", "GET", "/api/v1/upgrade/releases", nil, ro, 200, nil},
		{"listUpgradeKeys", "GET", "/api/v1/upgrade/keys", nil, ro, 200, nil},
		// settings
		{"updateUpgradeSettings", "PUT", "/api/v1/upgrade/settings", map[string]any{"checkEnabled": true, "checkIntervalSeconds": 7200, "fetchEnabled": false}, admin, 200, nil},
		{"updateUpgradeSettings", "PUT", "/api/v1/upgrade/settings", map[string]any{"checkEnabled": true, "checkIntervalSeconds": 10, "fetchEnabled": false}, admin, 400, nil},
		{"updateUpgradeSettings", "PUT", "/api/v1/upgrade/settings", map[string]any{"checkEnabled": true}, admin, 400, nil},
		{"updateUpgradeSettings", "PUT", "/api/v1/upgrade/settings", map[string]any{"checkEnabled": true, "checkIntervalSeconds": 7200, "fetchEnabled": false}, ro, 403, nil},
		// releases
		{"checkUpgrade", "POST", "/api/v1/upgrade/check", nil, admin, 200, nil},
		{"checkUpgrade", "POST", "/api/v1/upgrade/check", nil, admin, 409, func() { svc.Source = upSource{fail: errors.New("no route")} }},
		{"fetchUpgradeRelease", "POST", "/api/v1/upgrade/releases/0.3.0/fetch", nil, admin, 202, func() { svc.Source = upSource{} }},
		{"fetchUpgradeRelease", "POST", "/api/v1/upgrade/releases/9.9.9/fetch", nil, admin, 404, nil},
		{"fetchUpgradeRelease", "POST", "/api/v1/upgrade/releases/latest/fetch", nil, admin, 400, nil},
		// preflight and start
		{"getUpgradePreflight", "POST", "/api/v1/upgrade/preflight", map[string]any{"version": "0.3.0"}, admin, 200, nil},
		{"getUpgradePreflight", "POST", "/api/v1/upgrade/preflight", map[string]any{"version": "x"}, admin, 400, nil},
		{"getUpgradePreflight", "POST", "/api/v1/upgrade/preflight", map[string]any{"version": "9.9.9"}, admin, 404, nil},
		{"startUpgrade", "POST", "/api/v1/upgrade/runs", map[string]any{"version": "0.3.0", "confirm": "0.4.0", "confirmBackup": true}, admin, 400, nil},
		{"startUpgrade", "POST", "/api/v1/upgrade/runs", good, admin, 409, func() { tasks.open = &task.Task{ID: 7, Kind: clusterupgrade.Kind} }},
		{"startUpgrade", "POST", "/api/v1/upgrade/runs", good, admin, 202, func() { tasks.open = nil }},
		{"startUpgrade", "POST", "/api/v1/upgrade/runs", good, ro, 403, nil},
		// the run
		{"pauseUpgrade", "POST", "/api/v1/upgrade/runs/50/pause", nil, admin, 200, nil},
		{"pauseUpgrade", "POST", "/api/v1/upgrade/runs/60/pause", nil, admin, 404, nil},
		{"pauseUpgrade", "POST", "/api/v1/upgrade/runs/50/pause", nil, admin, 409, func() { r := run; r.State = task.Done; tasks.put(r) }},
		{"resumeUpgrade", "POST", "/api/v1/upgrade/runs/50/resume", nil, admin, 409, nil},
		{"resumeUpgrade", "POST", "/api/v1/upgrade/runs/50/resume", nil, admin, 200, func() { r := run; r.State = task.Paused; tasks.put(r) }},
		{"cancelUpgrade", "POST", "/api/v1/upgrade/runs/50/cancel", map[string]any{"confirm": "9.9.9"}, admin, 400, func() { r := run; r.State = task.Running; tasks.put(r) }},
		{"cancelUpgrade", "POST", "/api/v1/upgrade/runs/50/cancel", map[string]any{"confirm": "0.3.0"}, admin, 200, nil},
		{"cancelUpgrade", "POST", "/api/v1/upgrade/runs/50/cancel", map[string]any{"confirm": "0.3.0"}, admin, 409, nil},
		{"cancelUpgrade", "POST", "/api/v1/upgrade/runs/99/cancel", map[string]any{"confirm": "0.3.0"}, admin, 404, nil},
		// the state
		{"declareUpgradeConsistent", "POST", "/api/v1/upgrade/state/clear", nil, admin, 200, nil},
		{"declareUpgradeConsistent", "POST", "/api/v1/upgrade/state/clear", map[string]any{"force": true}, admin, 400, func() { _ = repo.SetMixed(context.Background(), "0.3.0") }},
		{"declareUpgradeConsistent", "POST", "/api/v1/upgrade/state/clear", nil, admin, 409, nil},
		{"restoreUpgradePrimaries", "POST", "/api/v1/upgrade/state/restore-primaries", nil, admin, 422, nil},
		// keys
		{"addUpgradeKey", "POST", "/api/v1/upgrade/keys", map[string]any{"key": "nonsense"}, admin, 400, nil},
		{"retireUpgradeKey", "POST", "/api/v1/upgrade/keys/" + strings.Repeat("a", 64) + "/retire", map[string]any{"statement": "x"}, admin, 404, nil},
		{"retireUpgradeKey", "POST", "/api/v1/upgrade/keys/" + strings.Repeat("a", 64) + "/retire", map[string]any{"statement": ""}, admin, 422, nil},
		{"retireUpgradeKey", "POST", "/api/v1/upgrade/keys/short/retire", map[string]any{"statement": "x"}, admin, 400, nil},
		// uploads
		{"createUpgradeUpload", "POST", "/api/v1/upgrade/uploads", map[string]any{"fileName": "kingres-SHA256SUMS", "sizeBytes": 10}, admin, 201, nil},
		{"createUpgradeUpload", "POST", "/api/v1/upgrade/uploads", map[string]any{"fileName": "kingres-SHA256SUMS", "sizeBytes": 10}, admin, 409, nil},
		{"createUpgradeUpload", "POST", "/api/v1/upgrade/uploads", map[string]any{"fileName": "../x", "sizeBytes": 10}, admin, 400, nil},
		{"getUpgradeUpload", "GET", "/api/v1/upgrade/uploads/1", nil, admin, 200, nil},
		{"getUpgradeUpload", "GET", "/api/v1/upgrade/uploads/99", nil, admin, 404, nil},
		{"uploadUpgradeChunk", "PATCH", "/api/v1/upgrade/uploads/1", []byte("0123456789"), admin, 409, nil},
		{"deleteUpgradeUpload", "DELETE", "/api/v1/upgrade/uploads/1", nil, admin, 204, nil},
		{"deleteUpgradeUpload", "DELETE", "/api/v1/upgrade/uploads/1", nil, admin, 404, nil},
	}
	seen := map[string]map[int]bool{}
	for i, cs := range cases {
		if cs.setup != nil {
			cs.setup()
		}
		r := req{method: cs.method, path: cs.path, body: cs.body, bearer: cs.bearer}
		if cs.op == "uploadUpgradeChunk" {
			r.header = map[string]string{"Upload-Offset": "5", "Content-Type": "application/octet-stream"}
		}
		var w *httptest.ResponseRecorder = e.do(r)
		if w.Code != cs.want {
			t.Errorf("case %d %s %s: status %d, want %d: %s", i, cs.op, cs.path, w.Code, cs.want, w.Body.String())
			continue
		}
		if seen[cs.op] == nil {
			seen[cs.op] = map[int]bool{}
		}
		seen[cs.op][w.Code] = true
	}
	var ops []string
	for op := range seen {
		ops = append(ops, op)
	}
	sort.Strings(ops)
	for _, op := range ops {
		doc := documentedStatuses(t, op)
		for code := range seen[op] {
			if !doc[itoaCode(code)] {
				t.Errorf("%s answers %d, which the contract does not document (it documents %v)", op, code, keysOf(doc))
			}
		}
	}
	// every operation of the tag was exercised
	for id := range e.srv.upgradeHandlers() {
		if seen[id] == nil {
			t.Errorf("%s has no case", id)
		}
	}
}

func itoaCode(n int) string {
	return string(rune('0'+n/100)) + string(rune('0'+n/10%10)) + string(rune('0'+n%10))
}

func keysOf(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
