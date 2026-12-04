// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

var ldapSecretOperationIDs = []string{"listLdapBindSecrets", "getLdapBindSecretStatus", "setLdapBindSecret", "deleteLdapBindSecret", "activateLdapBindSecret", "confirmLdapBindPasswordChanged"}

// TestAuditAndPermissionsOfTheSecretCalls (F10): each of the six calls is routed and kingres_admin only (kingres_ops and below get 403, no credentials 401); no
// response schema of the contract has a password member is asserted by the contract checker, and the operation table says kingres_admin for every one.
func TestAuditAndPermissionsOfTheSecretCalls(t *testing.T) {
	e := newEnv(t, withOps(&ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}))
	e.initialize()
	byID := map[string]contract.Operation{}
	for _, op := range contract.Operations() {
		byID[op.ID] = op
	}
	for _, id := range ldapSecretOperationIDs {
		op, ok := byID[id]
		if !ok {
			t.Fatalf("%s is not an operation of the contract", id)
		}
		if op.Role != "kingres_admin" {
			t.Errorf("%s needs %s, want kingres_admin", id, op.Role)
		}
		if _, ok := e.srv.handlers()[id]; !ok {
			t.Errorf("%s has no handler", id)
		}
		path := concretePath(op.Path)
		if w := e.do(req{method: op.Method, path: path, body: bodyFor0(op.Method)}); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: %d", id, w.Code)
		}
		for _, role := range []string{auth.RoleStats, auth.RoleReadonly, auth.RoleOps} {
			if w := e.do(req{method: op.Method, path: path, bearer: e.token(role), body: bodyFor0(op.Method)}); w.Code != http.StatusForbidden {
				t.Errorf("%s as %s: %d, want 403", id, role, w.Code)
			}
		}
	}
}

// TestNoEchoOverHTTP: a refused character and a very long password answer 422 and the body of the problem repeats no part of the value.
func TestNoEchoOverHTTP(t *testing.T) {
	e := newEnv(t, withOps(&ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}))
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	for _, bad := range []string{"quote\"TOPSECRETx", `back\slashTOPSECRETx`, "line\nTOPSECRETx", strings.Repeat("y", 300) + "TOPSECRETx"} {
		w := e.do(req{method: "PUT", path: "/api/v1/settings/ldap-bind-secrets/dir", bearer: admin, body: map[string]any{
			"password": bad, "servers": []string{"ldap.example.org"}, "bindDn": "cn=svc,dc=example,dc=org", "acknowledgeClearPassword": true}})
		wantProblem(t, w, 422, "unprocessable")
		if strings.Contains(w.Body.String(), "TOPSECRETx") {
			t.Fatalf("the problem repeats the value: %s", w.Body.String())
		}
	}
	// the exposure must be acknowledged
	w := e.do(req{method: "PUT", path: "/api/v1/settings/ldap-bind-secrets/dir", bearer: admin, body: map[string]any{
		"password": "fine-TOPSECRETx", "servers": []string{"ldap.example.org"}, "bindDn": "cn=svc", "acknowledgeClearPassword": false}})
	wantProblem(t, w, 422, "unprocessable")
	if strings.Contains(w.Body.String(), "TOPSECRETx") {
		t.Fatal("echo")
	}
	// a member that the contract does not list, and a password that is not a string, are refused without the value
	w = e.do(req{method: "PUT", path: "/api/v1/settings/ldap-bind-secrets/dir", bearer: admin, body: map[string]any{"password": 12345678, "servers": []string{"h"}, "bindDn": "x", "acknowledgeClearPassword": true}})
	if w.Code != 400 || strings.Contains(w.Body.String(), "12345678") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	// an unsafe reference name
	w = e.do(req{method: "PUT", path: "/api/v1/settings/ldap-bind-secrets/a.b", bearer: admin, body: map[string]any{"password": "p", "servers": []string{"h"}, "bindDn": "x", "acknowledgeClearPassword": true}})
	wantProblem(t, w, 400, "validation_failed")
}

// The answers of the stored-password operations are validated against the schemas of the contract, and no answer type has a member that could hold a password.
func TestSecretAnswersMatchTheContract(t *testing.T) {
	chk := newSchemaChecker(t)
	one := api.LdapBindSecret{SecretID: "dir", ActiveGeneration: 2, StagedGeneration: 3, Tuple: api.LdapBindSecretTuple{Servers: []string{"ldap.example.org"}, Scheme: "ldaps", Port: 636, BindDN: "cn=svc", BaseDN: ""},
		TupleDigest: strings.Repeat("a", 64), ReferencedBy: 1, Servers: []api.LdapBindSecretServerState{{ServerID: "a", State: api.SecretCurrent, ActiveGeneration: 2, StagedGeneration: 3}},
		SetBy: "alice", SetAt: time.Now().UTC(), PendingReminders: []string{"b"}}
	for op, v := range map[string]any{"getLdapBindSecretStatus": one, "listLdapBindSecrets": api.LdapBindSecretList{Items: []api.LdapBindSecret{one}},
		"confirmLdapBindPasswordChanged": api.LdapBindPasswordConfirmationResult{Cleared: []string{"a"}}} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := chk.validateResponse(op, "200", b); err != nil {
			t.Errorf("%s: %v\n%s", op, err, b)
		}
		if strings.Contains(strings.ToLower(string(b)), "password\"") {
			t.Errorf("%s: a password member: %s", op, b)
		}
	}
}

// TestStoredPasswordReadsGoToTheLeader (found by the cluster test of the leader, 2026-12-03): the records of the stored bind passwords are rows of the leader's
// system database, so the two reads are run by the leader like the writes; a server that does not lead would answer 404 for a reference that exists.
func TestStoredPasswordReadsGoToTheLeader(t *testing.T) {
	for _, id := range []string{"listLdapBindSecrets", "getLdapBindSecretStatus", "setLdapBindSecret", "deleteLdapBindSecret", "activateLdapBindSecret"} {
		if !forwardsToLeader(operationOf(t, id)) {
			t.Errorf("%s is not run by the leader", id)
		}
	}
}
