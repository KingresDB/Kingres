// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package problem

import (
	"sort"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contracttest"
)

// Every code the server can answer is a value of the ProblemCode enum of the contract (a client that validates the answer would reject any other), and
// every value of the enum that the server names has a status and a title here.
func TestEveryServerCodeIsInTheContractEnum(t *testing.T) {
	doc := contracttest.Load(t)
	comps, _ := doc.Raw["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	pc, _ := schemas["ProblemCode"].(map[string]any)
	vals, _ := pc["enum"].([]any)
	if len(vals) == 0 {
		t.Fatal("ProblemCode has no enum in the contract")
	}
	inEnum := map[string]bool{}
	for _, v := range vals {
		s, _ := v.(string)
		inEnum[s] = true
	}
	var missing []string
	for code, sp := range specs {
		if !inEnum[string(code)] {
			missing = append(missing, string(code))
		}
		if sp.title == "" || sp.slug == "" || sp.status < 400 || sp.status > 599 {
			t.Errorf("code %s has an incomplete entry %+v", code, sp)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("codes the server answers that are not in the ProblemCode enum of the contract: %v", missing)
	}
	// The other way: a code of the contract that New does not know would be answered as internal_error, so no client could ever see it.
	var unknown []string
	for c := range inEnum {
		if _, ok := specs[Code(c)]; !ok {
			unknown = append(unknown, c)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		t.Errorf("codes of the ProblemCode enum that the server cannot produce (New answers internal_error for them): %v", unknown)
	}
	seen := map[string]bool{}
	for _, v := range vals {
		s, _ := v.(string)
		if seen[s] {
			t.Logf("the contract lists the code %q twice in ProblemCode (a duplicate of the enum; harmless, not changed here)", s)
		}
		seen[s] = true
	}
}
