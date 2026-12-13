// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcsettings

import (
	"encoding/json"
	"testing"
)

func TestNestAndFlattenRoundTrip(t *testing.T) {
	doc := Nest(Defaults())
	if doc["enabled"] != false || doc["maxMirrors"] != int64(4) {
		t.Fatalf("top level: %v", doc)
	}
	sn, ok := doc["snapshot"].(map[string]any)
	if !ok || sn["chunkRows"] != int64(10000) || sn["workers"] != int64(2) {
		t.Fatalf("snapshot group: %v", doc["snapshot"])
	}
	if d := doc["drift"].(map[string]any); d["mode"] != "off" {
		t.Fatalf("drift: %v", d)
	}
	if _, ok := doc["runnerHeapMB"]; ok {
		t.Error("a host setting is part of the cluster document")
	}
	// every non-host name of the table is in the document, once
	n := 0
	var walk func(m map[string]any)
	walk = func(m map[string]any) {
		for _, v := range m {
			if g, ok := v.(map[string]any); ok {
				walk(g)
			} else {
				n++
			}
		}
	}
	walk(doc)
	if n != len(Names()) {
		t.Errorf("document has %d members, the table %d", n, len(Names()))
	}
	// the document flattens to names that Validate takes back, with the defaults as valid values
	b, _ := json.Marshal(doc)
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(b, &raw)
	flat, errs := Flatten(raw)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	set, ferrs := Validate(flat)
	if len(ferrs) != 0 || len(set) != len(Names()) {
		t.Fatalf("validate: %d values, %v", len(set), ferrs)
	}
}

func TestFlattenRefusals(t *testing.T) {
	_, errs := Flatten(map[string]json.RawMessage{"snapshot": json.RawMessage(`5`)})
	if len(errs) != 1 || errs[0].Field != "snapshot" {
		t.Fatalf("a group that is a number: %v", errs)
	}
	flat, _ := Flatten(map[string]json.RawMessage{"snapshot": json.RawMessage(`{"chunkRows": 5, "nope": 1}`)})
	_, ferrs := Validate(flat)
	if len(ferrs) != 2 {
		t.Fatalf("out of range and unknown: %v", ferrs)
	}
	if Path("snapshot.chunkRows") != "/cdc/snapshot/chunkRows" || Path("") != "/cdc" {
		t.Error("path")
	}
}
