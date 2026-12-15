// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"slices"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"strings"
	"testing"
)

// operationParam returns the schema of one declared parameter of an operation, with a $ref of the parameter or of the schema followed.
func operationParam(t *testing.T, raw map[string]any, opID, name string) map[string]any {
	t.Helper()
	ref := func(v any) map[string]any {
		m, _ := v.(map[string]any)
		for i := 0; i < 5 && m != nil; i++ {
			r, ok := m["$ref"].(string)
			if !ok {
				break
			}
			var cur any = raw
			for _, part := range strings.Split(strings.TrimPrefix(r, "#/"), "/") {
				cm, _ := cur.(map[string]any)
				cur = cm[part]
			}
			m, _ = cur.(map[string]any)
		}
		return m
	}
	paths, _ := raw["paths"].(map[string]any)
	for _, pi := range paths {
		pim, _ := pi.(map[string]any)
		for _, o := range pim {
			om, _ := o.(map[string]any)
			if om["operationId"] != opID {
				continue
			}
			params, _ := om["parameters"].([]any)
			for _, p := range params {
				pm := ref(p)
				if pm["name"] == name {
					return ref(pm["schema"])
				}
			}
		}
	}
	t.Fatalf("%s has no parameter %s", opID, name)
	return nil
}

// The limits of a parameter that the handler enforces are the limits the contract declares: a client generated from the contract must not be able to send a
// value that the contract allows and the server refuses, or the reverse.
func TestDeclaredParameterLimitsMatchTheHandlers(t *testing.T) {
	raw := loadSpec(t).Raw
	for _, c := range []struct {
		op, param, key string
		want           float64
	}{
		{"listBackups", "lineageId", "minimum", 1},
		{"deleteTableSnapshot", "confirm", "maxLength", 80},
	} {
		got := toFloat(operationParam(t, raw, c.op, c.param)[c.key])
		if got != c.want {
			t.Errorf("%s %s: %s is %v, the handler enforces %v", c.op, c.param, c.key, got, c.want)
		}
	}
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}

// Every authenticated operation answers 400 for a query parameter the contract does not declare for it (the guard's checkQuery), whatever else the operation
// does. The test sends one to every operation, and checks that every operation of the first half of the alphabet declares the 400.
func TestAuthenticatedOperationsAnswerAndDeclareTheUnknownQueryParameter(t *testing.T) {
	doc := loadSpec(t)
	e := newEnv(t)
	e.initialize()
	tok := e.token(auth.RoleAdmin)
	for _, op := range doc.Operations {
		if op.Role == "none" {
			continue
		}
		w := e.do(req{method: op.Method, path: concretePath(op.Path) + "?zz_unknown=1", bearer: tok, tls: true, body: bodyFor0(op.Method)})
		if w.Code != 400 {
			t.Errorf("%s answered %d to an unknown query parameter", op.ID, w.Code)
		}
		if strings.ToLower(op.ID)[0] <= 'l' && !slices.Contains(op.Responses, "400") {
			t.Errorf("%s answers 400 to an unknown query parameter and does not declare it", op.ID)
		}
	}
}

// idPathParameters are the path parameters that the handlers read with pathInt64 (at least 1) or with pathInt32Min / pathInt64Min at 0: the contract declares
// the same minimum on every operation that has one of them.
var idPathParameters = map[string]float64{
	"anchorId": 1, "backupId": 1, "bundleId": 1, "changeId": 1, "mirrorId": 1, "reportId": 1, "repositoryId": 1, "restoreId": 1, "restorePointId": 1, "runId": 1,
	"scheduleId": 1, "snapshotId": 1, "sourceId": 1, "targetId": 1, "taskId": 1, "verificationId": 1, "witnessId": 1,
	"bucket": 0, "shardGroupId": 0,
}

func TestIntegerPathParametersDeclareTheMinimumTheHandlersEnforce(t *testing.T) {
	doc := loadSpec(t)
	seen := map[string]bool{}
	for _, op := range doc.Operations {
		for _, name := range op.PathParams {
			want, ok := idPathParameters[name]
			if !ok {
				continue
			}
			schema := pathParamSchema(doc.Raw, op.ID, name)
			min, declared := schema["minimum"]
			if !declared || toFloat(min) != want {
				t.Errorf("%s: path parameter %s declares minimum %v, the handler enforces %v", op.ID, name, min, want)
			}
			seen[name] = true
		}
	}
	for name := range idPathParameters {
		if !seen[name] {
			t.Errorf("no operation has the path parameter %s", name)
		}
	}
}

func TestPathParameterMinimums(t *testing.T) {
	read := func(value string, f func(p *params)) *params {
		r := httptest.NewRequest("GET", "/x", nil)
		r.SetPathValue("id", value)
		p := newParams(r)
		f(p)
		return p
	}
	for _, c := range []struct {
		value string
		f     func(p *params)
		bad   bool
	}{
		{"1", func(p *params) { p.pathInt64("id") }, false},
		{"0", func(p *params) { p.pathInt64("id") }, true},
		{"-5", func(p *params) { p.pathInt64("id") }, true},
		{"x", func(p *params) { p.pathInt64("id") }, true},
		{"0", func(p *params) { p.pathInt64Min("id", 0) }, false},
		{"-1", func(p *params) { p.pathInt64Min("id", 0) }, true},
		{"0", func(p *params) { p.pathInt32Min("id", 0) }, false},
		{"-1", func(p *params) { p.pathInt32Min("id", 0) }, true},
	} {
		if got := read(c.value, c.f).err() != nil; got != c.bad {
			t.Errorf("%q: refused = %v, want %v", c.value, got, c.bad)
		}
	}
}

// pathParamSchema returns the schema of a path parameter of an operation (declared on the operation or on its path), with $ref followed.
func pathParamSchema(raw map[string]any, opID, name string) map[string]any {
	deref := func(v any) map[string]any {
		m, _ := v.(map[string]any)
		for i := 0; i < 5 && m != nil; i++ {
			r, ok := m["$ref"].(string)
			if !ok {
				break
			}
			var cur any = raw
			for _, part := range strings.Split(strings.TrimPrefix(r, "#/"), "/") {
				cm, _ := cur.(map[string]any)
				cur = cm[part]
			}
			m, _ = cur.(map[string]any)
		}
		return m
	}
	paths, _ := raw["paths"].(map[string]any)
	for _, pi := range paths {
		pim, _ := pi.(map[string]any)
		var hit map[string]any
		for k, o := range pim {
			if om, ok := o.(map[string]any); ok && k != "parameters" && om["operationId"] == opID {
				hit = om
			}
		}
		if hit == nil {
			continue
		}
		var all []any
		all = append(all, asAnySlice(pim["parameters"])...)
		all = append(all, asAnySlice(hit["parameters"])...)
		for _, p := range all {
			pm := deref(p)
			if pm["name"] == name && pm["in"] == "path" {
				return deref(pm["schema"])
			}
		}
	}
	return nil
}

func asAnySlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// closedRequestSchemas are request bodies (and objects only they contain) that the handlers decode with DisallowUnknownFields: a member that is not listed is a 400,
// so the contract says additionalProperties false.
var closedRequestSchemas = strings.Fields(`AddServerRequest AlterTableDistributionRequest ApproximateAggregatesRequest AttachTablePartitionRequest CaEscrowUpdate
	ClusterSettingsUpdateRequest CreateDataUploadRequest CreateTablePartitionRequest DatabaseCreateRequest DatabaseUpdateRequest DetachTablePartitionRequest
	DistributeTableRequest EnableTableLedgerRequest ExportTableRequest FailoverRequest GrantRequest GrantTemplateRequest InitClusterRequest InstanceActionRequest
	JoinClusterRequest LeaveClusterRequest LedgerSettingsUpdate LedgerVerifyRequest LoginRequest NetworkAccessUpdateRequest PartitionPolicyRequest
	PlanPartitionPolicyRequest QueryRequest RebalanceOptions RestorePreferredPrimariesRequest RoleClusterRolesRequest RoleCreateRequest RoleMembershipsRequest
	RoleUpdateRequest RunPartitionPolicyRequest ServerGroupCreateRequest TableChangeRequest TableStorageRequest AdminAccount AdminCredentials DatabaseGeneralCreate
	LedgerCreateSettings ReplicationCreateSettings ShardingCreateSettings FailoverTarget RelatedTableChoice DataTransferSettingsUpdate LiveTransferSettingsUpdate`)

func TestClosedRequestSchemasSayAdditionalPropertiesFalse(t *testing.T) {
	raw := loadSpec(t).Raw
	comp, _ := raw["components"].(map[string]any)
	schemas, _ := comp["schemas"].(map[string]any)
	for _, name := range closedRequestSchemas {
		s, _ := schemas[name].(map[string]any)
		if s == nil {
			t.Errorf("no schema %s", name)
			continue
		}
		if v, ok := s["additionalProperties"].(bool); !ok || v {
			t.Errorf("%s: additionalProperties is %v, the handlers refuse an unknown member", name, s["additionalProperties"])
		}
	}
}

// The refusal itself, on requests that reach their decoding without a service: an unknown member is a 400.
func TestAnUnknownMemberOfAClosedRequestIsRefused(t *testing.T) {
	e := newEnv(t, withOps(&ops.Ops{ServerHost: "a", Log: slog.New(slog.DiscardHandler)}))
	e.initialize()
	tok := e.token(auth.RoleAdmin)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/v1/roles", `{"name":"r1","zz_unknown":1}`},
		{"POST", "/api/v1/grants", `{"zz_unknown":1}`},
		{"PUT", "/api/v1/settings/network-access", `{"zz_unknown":1}`},
	} {
		w := e.do(req{method: c.method, path: c.path, bearer: tok, tls: true, body: json.RawMessage(c.body)})
		if w.Code != 400 {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body.String())
		}
	}
}
