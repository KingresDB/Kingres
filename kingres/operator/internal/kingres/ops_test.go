// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package kingres

import (
	"os"
	"sort"
	"testing"

	"sigs.k8s.io/yaml"
)

// contractOperationIDs reads the operation ids of the REST contract.
func contractOperationIDs(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatalf("the contract: %v", err)
	}
	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, item := range doc.Paths {
		for method, op := range item {
			switch method {
			case "get", "put", "post", "delete", "patch", "head", "options":
			default:
				continue // parameters, summary, servers of the path item
			}
			if m, ok := op.(map[string]any); ok {
				if id, _ := m["operationId"].(string); id != "" {
					ids[id] = true
				}
			}
		}
	}
	if len(ids) < 150 {
		t.Fatalf("read only %d operations from the contract", len(ids))
	}
	return ids
}

// T20: the closed table against the contract.
func TestAllowedOperationsExistInTheContract(t *testing.T) {
	ids := contractOperationIDs(t)
	seen := map[string]bool{}
	for _, o := range Allowed {
		if !ids[o.ID] {
			t.Errorf("%s is not an operation of the contract", o.ID)
		}
		if seen[o.ID] {
			t.Errorf("%s is listed twice", o.ID)
		}
		seen[o.ID] = true
		if o.Role == "" || o.Use == "" {
			t.Errorf("%s has no role or use", o.ID)
		}
	}
}

func TestForbiddenOperationsExistAndAreNotAllowed(t *testing.T) {
	ids := contractOperationIDs(t)
	for _, f := range Forbidden {
		if !ids[f] {
			t.Errorf("%s is on the forbidden list and not in the contract: was it renamed?", f)
		}
		if IsAllowed(f) {
			t.Errorf("%s is allowed", f)
		}
	}
}

// K1: nothing that promotes, fences, restarts or starts a rebalance is
// reachable, whatever the contract holds. Every operation of the contract that
// is not in the table is refused.
func TestEveryOtherOperationIsRefused(t *testing.T) {
	ids := contractOperationIDs(t)
	var refused []string
	for id := range ids {
		if !IsAllowed(id) {
			refused = append(refused, id)
		}
	}
	sort.Strings(refused)
	if len(refused)+len(Allowed) != len(ids) {
		t.Fatalf("%d refused + %d allowed != %d operations", len(refused), len(Allowed), len(ids))
	}
	for _, id := range []string{"failoverServer", "startRebalance", "restartThisServerInstance", "createDatabase", "executeQuery"} {
		if IsAllowed(id) {
			t.Errorf("%s is allowed", id)
		}
	}
}
