// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// setBackupRepositoryCredentials and checkBackupKey: the keys go to the service and nowhere else.

// credFake is the part of the fake service that the two operations use.
type credFake struct {
	creds   service.CredentialsRequest
	credsID int64
	checked string
	credErr error
}

func (f *fakeBackup) SetCredentials(_ context.Context, id int64, req service.CredentialsRequest, _ string) (task.Task, error) {
	f.creds, f.credsID = req, id
	if id == 9 {
		return task.Task{}, service.ErrNotFound
	}
	if f.credErr != nil {
		return task.Task{}, f.credErr
	}
	return backupFakeTask("backup.repository.credentials", "repository-credentials", fmt.Sprint(id)), nil
}

func (f *fakeBackup) CheckKey(_ context.Context, id int64, key string) (map[string]any, error) {
	f.checked = key
	if id == 9 {
		return nil, service.ErrNotFound
	}
	if f.credErr != nil {
		return nil, f.credErr
	}
	return map[string]any{"ok": true, "opened": []string{"canary"}, "keySheetCheckedAt": "2026-12-01T12:00:00Z"}, nil
}

func randomWord(t *testing.T, label string) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return label + "-" + hex.EncodeToString(b)
}

func TestTheOperationsOfTheKeysMatchTheContractAndTakeTheRightRoles(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	ro, opsTok, admin := e.token(auth.RoleReadonly), e.token(auth.RoleOps), e.token(auth.RoleAdmin)
	access, secret := randomWord(t, "AK"), randomWord(t, "sk")

	w := e.do(req{method: "PUT", path: "/api/v1/backup/repositories/1/credentials", bearer: admin, body: map[string]any{"accessKeyId": access, "secretAccessKey": secret}})
	if w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateSchema("Task", w.Body.Bytes()); err != nil {
		t.Errorf("setBackupRepositoryCredentials does not match the contract: %v\n%s", err, w.Body.String())
	}
	if w.Header().Get("Location") != "/api/v1/tasks/41" || fake.credsID != 1 || fake.creds.AccessKeyID != access || fake.creds.SecretAccessKey != secret {
		t.Errorf("what the handler passed on: %+v %d %q", fake.creds, fake.credsID, w.Header().Get("Location"))
	}
	if !forwardsToLeader(operationOf(t, "setBackupRepositoryCredentials")) || !forwardsToLeader(operationOf(t, "checkBackupKey")) {
		t.Error("an operation of the keys is not forwarded to the leader, which holds the sealed file")
	}

	w = e.do(req{method: "POST", path: "/api/v1/backup/repositories/1/check-key", bearer: opsTok, body: map[string]any{"key": "kingres-shared-key-v1:AAAAA-BBBBB"}})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("checkBackupKey", "200", w.Body.Bytes()); err != nil {
		t.Errorf("checkBackupKey does not match the contract: %v\n%s", err, w.Body.String())
	}

	// roles: the keys are the administrator's, the check of the sheet is the operator's
	for _, c := range []struct {
		method, path, tok string
		body              any
		want              int
	}{
		{"PUT", "/api/v1/backup/repositories/1/credentials", opsTok, map[string]any{"accessKeyId": "a", "secretAccessKey": "b"}, 403},
		{"PUT", "/api/v1/backup/repositories/1/credentials", ro, map[string]any{"accessKeyId": "a", "secretAccessKey": "b"}, 403},
		{"POST", "/api/v1/backup/repositories/1/check-key", ro, map[string]any{"key": "x"}, 403},
	} {
		if w := e.do(req{method: c.method, path: c.path, bearer: c.tok, body: c.body}); w.Code != c.want {
			t.Errorf("%s %s with a lower role: %d", c.method, c.path, w.Code)
		}
	}
}

// A refusal of the keys is told with a code and no body of the request; no answer, audit entry or log line holds a key.
func TestNoKeyIsInAnAnswerAnAuditEntryOrALog(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	admin, opsTok := e.token(auth.RoleAdmin), e.token(auth.RoleOps)
	access, secret, session, sheet := randomWord(t, "AK"), randomWord(t, "sk"), randomWord(t, "st"), randomWord(t, "sheet")
	var seen []string
	note := func(w interface{ String() string }) { seen = append(seen, w.String()) }

	for _, c := range []struct {
		name   string
		err    error
		code   int
		problm string
	}{
		{"accepted", nil, 202, ""},
		{"an older generation", service.ErrOlderGeneration, 409, "older_generation"},
		{"keys that this server does not hold", fmt.Errorf("%w: the key is on generation 3", service.ErrCredentialsMissing), 409, "credentials_missing"},
		{"a field that fails validation", &service.ValidationError{Field: "accessKeyId", Message: "it is required"}, 400, "validation_failed"},
	} {
		fake.credErr = c.err
		w := e.do(req{method: "PUT", path: "/api/v1/backup/repositories/1/credentials", bearer: admin, body: map[string]any{"accessKeyId": access, "secretAccessKey": secret, "sessionToken": session}})
		if w.Code != c.code {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
			continue
		}
		note(w.Body)
		if c.problm != "" {
			var p struct{ Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &p)
			if p.Code != c.problm {
				t.Errorf("%s: code %q, want %q", c.name, p.Code, c.problm)
			}
			if err := chk.validateSchema("Problem", w.Body.Bytes()); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		}
	}
	// a body with a member that is not part of the request, and a body with the wrong type: refused without a copy of what was sent
	for _, body := range []map[string]any{{"accessKeyId": access, "secretAccessKey": secret, "extra": session}, {"accessKeyId": 7, "secretAccessKey": secret}} {
		w := e.do(req{method: "PUT", path: "/api/v1/backup/repositories/1/credentials", bearer: admin, body: body})
		if w.Code != 400 {
			t.Errorf("a malformed body: %d %s", w.Code, w.Body.String())
		}
		note(w.Body)
	}
	// the check of the sheet: a key that is refused is not repeated either
	for _, err := range []error{service.ErrKeyCheckFailed, &service.ValidationError{Field: "key", Message: "the check does not match, a character was mistyped"}, nil} {
		fake.credErr = err
		w := e.do(req{method: "POST", path: "/api/v1/backup/repositories/1/check-key", bearer: opsTok, body: map[string]any{"key": sheet}})
		note(w.Body)
	}
	for _, ev := range e.audit.Events() {
		b, _ := json.Marshal(ev)
		seen = append(seen, string(b))
	}
	seen = append(seen, e.logs.String())
	for _, text := range seen {
		for _, s := range []string{access, secret, session, sheet} {
			if strings.Contains(text, s) {
				t.Fatalf("a key is in an answer, an audit entry or the log: %.200s", text)
			}
		}
	}
	var sawAudit bool
	for _, ev := range e.audit.Events() {
		if ev.Action == "setBackupRepositoryCredentials" {
			sawAudit = true
			if ev.Details["repositoryId"] == nil {
				t.Errorf("the audit entry of the keys names no repository: %+v", ev.Details)
			}
		}
	}
	if !sawAudit {
		t.Error("no audit entry of setBackupRepositoryCredentials")
	}
}

// A bucket is added with its mode, and the audit entry says it (the answer holds the recovery sheet once, which is not in the audit).
func TestTheCreationOfABucketIsAuditedWithItsMode(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	chk := newSchemaChecker(t)
	body := map[string]any{"name": "lab", "kind": "s3", "encryption": "shared-key",
		"s3": map[string]any{"endpoint": "https://s3.lab.example:9000", "region": "r", "bucket": "lab-bucket"}}
	w := e.do(req{method: "POST", path: "/api/v1/backup/repositories", bearer: e.token(auth.RoleAdmin), body: body})
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("createBackupRepository", "201", w.Body.Bytes()); err != nil {
		t.Errorf("the answer does not match the contract: %v\n%s", err, w.Body.String())
	}
	if fake.created.S3 == nil || fake.created.S3.Bucket != "lab-bucket" || fake.created.Encryption != "shared-key" {
		t.Fatalf("what the handler passed on: %+v", fake.created)
	}
	var seen bool
	for _, ev := range e.audit.Events() {
		if ev.Action == "createBackupRepository" && ev.Details["encryption"] == "shared-key" {
			seen = true
		}
		b, _ := json.Marshal(ev)
		if strings.Contains(string(b), "kingres-shared-key-v1") {
			t.Fatalf("the sheet is in an audit entry: %s", b)
		}
	}
	if !seen {
		t.Errorf("the audit entry names no mode or acknowledgement: %+v", e.audit.Events())
	}
}

// A task that the marker of a restore refuses at the submission is the 409 restore_in_progress of the contract, for the operation that started it.
func TestATaskRefusedByARestoreAnswersRestoreInProgress(t *testing.T) {
	e := newEnv(t)
	for _, kind := range []string{"server.failover", "replication.restorePreferredPrimaries", "server.add", "rebalance", "config.apply"} {
		err := e.srv.taskProblem(nil, &task.ExcludedError{Kind: kind, Other: "backup.restore.cluster"})
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.RestoreInProgress || p.Status != 409 {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

// The acknowledgement of a plain endpoint is no member of the request any more: the keys of a bucket are kept only for an https endpoint (review M1 of 2026-12-08).
func TestTheAcknowledgementOfAPlainEndpointIsNoMemberOfTheCreation(t *testing.T) {
	fake := &fakeBackup{}
	e := newEnv(t, func(d *Deps) { d.Backup = fake })
	e.initialize()
	body := map[string]any{"name": "lab", "kind": "s3", "acknowledgeInsecureTransport": true,
		"s3": map[string]any{"endpoint": "http://10.20.30.40:9000", "region": "r", "bucket": "lab-bucket"}}
	if w := e.do(req{method: "POST", path: "/api/v1/backup/repositories", bearer: e.token(auth.RoleAdmin), body: body}); w.Code != 400 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
