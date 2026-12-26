// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contracttest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The contract: AuditEvent.taskId is set for every operation that starts a task. The operations that start one are those that declare a 202 answer; every
// one of them must be audited, answer with a Task, and get the task id into its event without the handler having to add it.
func TestEveryTaskStartingOperationAuditsItsTaskID(t *testing.T) {
	doc := contracttest.Load(t)
	starting := map[string]bool{}
	components := doc.Raw["components"].(map[string]any)["responses"].(map[string]any)
	for _, item := range doc.Raw["paths"].(map[string]any) {
		for _, v := range item.(map[string]any) {
			op, ok := v.(map[string]any)
			if !ok {
				continue
			}
			responses, _ := op["responses"].(map[string]any)
			accepted, ok := responses["202"].(map[string]any)
			if !ok {
				continue
			}
			id, _ := op["operationId"].(string)
			starting[id] = true
			if ref, ok := accepted["$ref"].(string); ok {
				accepted = components[ref[strings.LastIndex(ref, "/")+1:]].(map[string]any)
			}
			schema := accepted["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
			if schema["$ref"] != "#/components/schemas/Task" {
				t.Errorf("%s: the 202 answer is %v, not a Task: its audit event would have no taskId", id, schema)
			}
		}
	}
	if len(starting) < 100 {
		t.Fatalf("only %d operations of the contract declare 202", len(starting))
	}
	e := newEnv(t)
	for _, op := range contract.Operations() {
		if !starting[op.ID] {
			continue
		}
		if !op.Mutating() || !contract.IsAuditAction(op.ID) {
			t.Errorf("%s starts a task and is not audited", op.ID)
			continue
		}
		for _, answer := range []any{nil, "stored"} {
			r := httptest.NewRequest(op.Method, "/", nil)
			r = r.WithContext(context.WithValue(r.Context(), keyState, &reqState{operation: op.ID}))
			w := httptest.NewRecorder()
			// The two ways the server answers with a task: accepted, and the stored task of a restore.
			if answer == nil {
				e.srv.accepted(w, r, task.Task{ID: 42})
			} else {
				e.srv.writeJSON(w, r, http.StatusAccepted, task.Task{ID: 42})
			}
			e.srv.recordAudit(&call{op: op, session: &auth.Session{Username: "alice", Kind: auth.KindToken}}, r, w.Code)
			events := e.audit.Events()
			got := events[len(events)-1]
			if got.Action != op.ID || got.TaskID == nil || *got.TaskID != 42 || got.Details["taskId"] != int64(42) {
				t.Errorf("%s: event %s has taskId %v and details %v", op.ID, got.Action, got.TaskID, got.Details["taskId"])
			}
		}
	}
}

// A handler that wrote 202 itself would pass the audit by; only the restore keeps a bare one, for a task it cannot read (its handler records the id).
func TestAcceptedIsWrittenOnlyWithATask(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	bare := regexp.MustCompile(`WriteHeader\((http\.StatusAccepted|202)\)`)
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n += len(bare.FindAll(src, -1))
	}
	if n != 1 {
		t.Errorf("%d places write 202 without a task, want the one of answerRestoreTask", n)
	}
}
