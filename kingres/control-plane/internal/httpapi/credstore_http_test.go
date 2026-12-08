// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contracttest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

var credStoreOperations = map[string]string{
	"listSecrets": "kingres_ops", "getSecret": "kingres_ops", "discardStagedSecret": "kingres_admin", "confirmSecretRotated": "kingres_admin", "rekeyServerStore": "kingres_admin",
}

// The roles of the five operations are as the design says (9.2): the states are read by kingres_ops, every change by kingres_admin; readonly and below get 403.
func TestCredStoreOperationsAndRoles(t *testing.T) {
	e := newEnv(t, withOps(&ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}))
	e.initialize()
	byID := map[string]contract.Operation{}
	for _, op := range contract.Operations() {
		byID[op.ID] = op
	}
	for id, role := range credStoreOperations {
		op, ok := byID[id]
		if !ok {
			t.Fatalf("%s is not an operation of the contract", id)
		}
		if op.Role != role {
			t.Errorf("%s needs %s, want %s", id, op.Role, role)
		}
		if _, ok := e.srv.handlers()[id]; !ok {
			t.Errorf("%s has no handler", id)
		}
		if !forwardsToLeader(op) {
			t.Errorf("%s is not run by the leader", id)
		}
		path := concretePath(op.Path)
		if w := e.do(req{method: op.Method, path: path, body: bodyFor0(op.Method)}); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: %d", id, w.Code)
		}
		below := []string{auth.RoleStats, auth.RoleReadonly}
		if role == "kingres_admin" {
			below = append(below, auth.RoleOps)
		}
		for _, r := range below {
			if w := e.do(req{method: op.Method, path: path, bearer: e.token(r), body: bodyFor0(op.Method)}); w.Code != http.StatusForbidden {
				t.Errorf("%s as %s: %d, want 403", id, r, w.Code)
			}
		}
	}
}

// A server that does not run the store answers 422 unsupported_operation with a fixed sentence, and a bad id is 400.
func TestCredStoreWithoutAStoreAndBadIDs(t *testing.T) {
	e := newEnv(t, withOps(&ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}))
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/secrets", bearer: admin}), 422, "unsupported_operation")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/secrets/s-1", bearer: admin}), 422, "unsupported_operation")
	wantProblem(t, e.do(req{method: "GET", path: "/api/v1/secrets/a.b", bearer: admin}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "DELETE", path: "/api/v1/secrets/s-1/staged?generation=0", bearer: admin}), 400, "validation_failed")
	wantProblem(t, e.do(req{method: "POST", path: "/api/v1/secrets/s-1/rotation-confirmation", bearer: admin, body: map[string]any{"serverId": "a", "password": "x"}}), 400, "validation_failed")
}

// The answers are validated against the schemas of the contract, and the contract has no answer with a member that could hold a value.
func TestCredStoreAnswersMatchTheContract(t *testing.T) {
	chk := newSchemaChecker(t)
	now := time.Now().UTC()
	one := api.StoredSecret{SecretID: "s-1f2e", Kind: "backup.s3", Audience: "all", Owner: api.StoredSecretOwner{Kind: "backupRepository", ID: "r1"}, ActiveGeneration: 2, StagedGeneration: 3,
		Version: strings.Repeat("ab", 16), UpdatedAt: now, UpdatedBy: "alice", LastUsedAt: &now, PendingReminders: []string{"b"},
		Servers: []api.StoredSecretServerState{{ServerID: "a", State: api.StoredSecretOK, ActiveGeneration: 2}, {ServerID: "b", State: api.StoredSecretBindingMismatch, ActiveGeneration: 2, StagedGeneration: 3}}}
	for op, v := range map[string]any{"getSecret": one, "discardStagedSecret": one, "listSecrets": api.StoredSecretList{Items: []api.StoredSecret{one}},
		"confirmSecretRotated": api.StoredSecretRotationConfirmationResult{Cleared: []string{"b"}}} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := chk.validateResponse(op, "200", b); err != nil {
			t.Errorf("%s: %v\n%s", op, err, b)
		}
	}
	for _, kind := range []string{"ldap.bind", "backup.s3", "backup.repokey", "transfer.connection", "transfer.role"} {
		if err := chk.validateSchema("StoredSecretKind", []byte(`"`+kind+`"`)); err != nil {
			t.Errorf("kind %s: %v", kind, err)
		}
	}
}

// T14: no response schema of the contract has a member whose name says it holds a secret. The members of the secrets store and of the stored LDAP bind password
// are the ones that matter, and the whole contract is walked so that no other operation can grow one. The one exception is allowedSecretNamedMembers: a member named like a secret that holds
// no secret.
func TestNoResponseSchemaHasASecretMember(t *testing.T) {
	chk := contracttest.NewChecker(t)
	raw, err := chk.Doc().JSON()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	schemas := map[string]any{}
	if c, ok := doc["components"].(map[string]any); ok {
		if s, ok := c["schemas"].(map[string]any); ok {
			schemas = s
		}
	}
	forbidden := regexp.MustCompile(`(?i)^(password|passwd|passphrase|secretaccesskey|accesskey|accesskeyid|sessiontoken|sharedkey|privatekey|clientkey|clientcertificate|credential|credentials|secret|secretvalue|bindpassword|apikey)$`)
	// collect the schemas that an answer reaches
	reach := map[string]bool{}
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				name := ref[strings.LastIndex(ref, "/")+1:]
				if !reach[name] {
					reach[name] = true
					walk(schemas[name], name)
				}
				return
			}
			for k, c := range x {
				walk(c, path+"."+k)
			}
		case []any:
			for _, c := range x {
				walk(c, path)
			}
		}
	}
	paths, _ := doc["paths"].(map[string]any)
	for _, pi := range paths {
		for method, o := range pi.(map[string]any) {
			if method == "parameters" {
				continue
			}
			op, _ := o.(map[string]any)
			resp, _ := op["responses"].(map[string]any)
			for _, r := range resp {
				walk(r, "")
			}
		}
	}
	// BackupRepository.credentials (phase 22, 0.49.0) is the state of the keys of a repository (the generation and, per server, ok, missing or older): no key and no secret.
	allowedSecretNamedMembers := map[string]bool{"BackupRepository.credentials": true}
	var bad []string
	for name := range reach {
		sch, _ := schemas[name].(map[string]any)
		props, _ := sch["properties"].(map[string]any)
		for p := range props {
			if forbidden.MatchString(p) && !allowedSecretNamedMembers[name+"."+p] {
				bad = append(bad, name+"."+p)
			}
		}
	}
	// The members that hold a number derived from a secret (a fingerprint, a verifier, a salt, a digest or a hash) are refused in the answers about keys and stored secrets (R-M1 of the
	// credential store design): a short hash of a human-chosen secret is an offline oracle for guesses. The signing and release keys, whose fingerprints are public, are other schemas.
	derived := regexp.MustCompile(`(?i)(fingerprint|verifier|salt|digest|hash|checksum|kcv)`)
	keyFamily := regexp.MustCompile(`^(Backup(Credentials|Repository|Key|Recovery)|StoredSecret|Secret)`)
	for name := range reach {
		if !keyFamily.MatchString(name) {
			continue
		}
		sch, _ := schemas[name].(map[string]any)
		props, _ := sch["properties"].(map[string]any)
		for p := range props {
			if derived.MatchString(p) {
				bad = append(bad, name+"."+p+" (a member that may hold a number derived from a secret)")
			}
		}
	}
	sort.Strings(bad)
	// the response components (Problem and the others) are reached through $ref as well
	if len(bad) > 0 {
		t.Fatalf("response schemas with a member that is named like a secret: %v", bad)
	}
	for _, n := range []string{"StoredSecret", "StoredSecretList", "StoredSecretServerState"} {
		if !reach[n] {
			t.Errorf("%s is not reached by any answer", n)
		}
	}
}
