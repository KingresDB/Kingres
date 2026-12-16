// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/apidoc"
)

func requiredFields(t *testing.T, op, body string) []string {
	t.Helper()
	r := httptest.NewRequest("POST", "/x", nil)
	r = r.WithContext(context.WithValue(r.Context(), keyState, &reqState{operation: op}))
	p := checkRequiredScalars(r, []byte(body))
	if p == nil {
		return nil
	}
	var out []string
	for _, e := range p.Errors {
		out = append(out, e.Field)
	}
	return out
}

// A request that leaves out a required boolean or number is refused with the member named, not read as false or 0.
func TestARequiredBooleanOrNumberLeftOutIsRefused(t *testing.T) {
	for _, c := range []struct{ op, body, want string }{
		{"configureApproximateAggregates", `{}`, "/enabled"},
		{"configureApproximateAggregates", `{"enabled":null}`, "/enabled"},
		{"configureApproximateAggregates", `{"enabled":false}`, ""},
		{"configureApproximateAggregates", `{"ENABLED":false}`, ""},
		{"setCaEscrow", `{}`, "/enabled"},
		{"setWarmupDatabase", `{}`, "/enabled"},
		{"updateLedgerNotarySettings", `{}`, "/enabled"},
		{"createLedgerBundle", `{}`, "/includeAnchors"},
		{"createLedgerBundle", `{"includeAnchors":false}`, ""},
		{"initCluster", `{"memoryQuota":{},"features":{}}`, "/memoryQuota/totalMegabytes,/features/sharding,/features/ledger"},
		{"initCluster", `{"memoryQuota":{"totalMegabytes":1024},"features":{"sharding":false,"ledger":false}}`, ""},
		{"initCluster", `{}`, ""},
		{"updateThisServerSettings", `{"memoryQuota":{}}`, "/memoryQuota/totalMegabytes"},
		{"updateThisServerSettings", `{"logDirectory":"/x"}`, ""},
		{"moveSchema", `{}`, "/targetShardGroupId"},
		{"moveSchema", `{"targetShardGroupId":0}`, ""},
		{"pauseAllWarming", `{}`, "/minutes"},
		{"putWarmPolicy", `{"options":{"enabled":true}}`, "/options/indexes,/options/toast,/options/priority,/options/targetPercent"},
		{"previewWarmPolicy", `{"options":{}}`, "/options/enabled,/options/indexes,/options/toast,/options/priority,/options/targetPercent"},
		{"activateLdapBindSecret", `{}`, "/generation"},
		{"listServers", `{}`, ""},
	} {
		got := strings.Join(requiredFields(t, c.op, c.body), ",")
		if got != c.want {
			t.Errorf("%s %s: refused %q, want %q", c.op, c.body, got, c.want)
		}
	}
}

// requiredScalarsOfContract lists, for every operation with a JSON body, the paths of its required members that are a boolean, an integer or a number (through allOf and nested
// objects, not through arrays), by operation id.
func requiredScalarsOfContract(t *testing.T) map[string][]string {
	t.Helper()
	b, err := apidoc.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var walk func(schema map[string]any, at []string, depth int) []string
	walk = func(schema map[string]any, at []string, depth int) []string {
		schema = resolveRef(doc, schema)
		if schema == nil || depth > 4 {
			return nil
		}
		props := map[string]map[string]any{}
		required := map[string]bool{}
		var collect func(s map[string]any, d int)
		collect = func(s map[string]any, d int) {
			s = resolveRef(doc, s)
			if s == nil || d > 4 {
				return
			}
			if all, ok := s["allOf"].([]any); ok {
				for _, part := range all {
					collect(obj(part), d+1)
				}
			}
			for name, p := range obj(s["properties"]) {
				props[name] = resolveRef(doc, obj(p))
			}
			if req, ok := s["required"].([]any); ok {
				for _, n := range req {
					if name, ok := n.(string); ok {
						required[name] = true
					}
				}
			}
		}
		collect(schema, depth)
		var out []string
		for name, prop := range props {
			path := append(slices.Clone(at), name)
			switch prop["type"] {
			case "boolean", "integer", "number":
				if required[name] {
					out = append(out, strings.Join(path, "/"))
				}
			case "object":
				out = append(out, walk(prop, path, depth+1)...)
			}
		}
		sort.Strings(out)
		return out
	}
	out := map[string][]string{}
	for _, pi := range obj(doc["paths"]) {
		for method, o := range obj(pi) {
			op := obj(o)
			id, _ := op["operationId"].(string)
			if id == "" || method == "parameters" {
				continue
			}
			rb := resolveRef(doc, obj(op["requestBody"]))
			schema := obj(obj(obj(rb["content"])["application/json"])["schema"])
			if len(schema) == 0 {
				continue
			}
			if found := walk(schema, nil, 0); len(found) > 0 {
				out[id] = found
			}
		}
	}
	return out
}

// Every required boolean or number of the contract is either guarded (requiredScalars) or excused with a reason, and the guard lists exactly what the contract requires: a
// new required member that nobody listed fails here, not in production.
func TestEveryRequiredScalarIsGuardedOrExcused(t *testing.T) {
	contract := requiredScalarsOfContract(t)
	for id, paths := range contract {
		guarded, isGuarded := requiredScalars[id]
		if _, excused := requiredScalarsExcused[id]; !isGuarded && !excused {
			t.Errorf("%s: the contract requires %v and the operation is neither guarded nor excused", id, paths)
		}
		if isGuarded {
			g := slices.Clone(guarded)
			sort.Strings(g)
			if !slices.Equal(g, paths) {
				t.Errorf("%s: guarded %v, the contract requires %v", id, g, paths)
			}
		}
	}
	for id := range requiredScalars {
		if _, ok := contract[id]; !ok {
			t.Errorf("%s is guarded but the contract requires nothing of it", id)
		}
	}
	for id := range requiredScalarsExcused {
		if _, ok := contract[id]; !ok {
			t.Errorf("%s is excused but the contract requires nothing of it", id)
		}
	}
}
