// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"encoding/json"
	"testing"
)

// The catalog keeps the probe document; the answer must be the list of its servers (contract: lastProbe is an array), or the console fails on it.
func TestLastProbeJSONIsAListOfServers(t *testing.T) {
	raw := json.RawMessage(`{"at":"2026-12-15T10:00:00Z","ok":true,"servers":[{"server":"s1","ok":true,"steps":[{"name":"write marker","ok":true,"millis":3}],"readBytesPerSec":2500000}]}`)
	got := lastProbeJSON(raw)
	if len(got) != 1 {
		t.Fatalf("want one entry, got %v", got)
	}
	b, _ := json.Marshal(got)
	var back []map[string]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("not an array: %v (%s)", err, b)
	}
	e := back[0]
	if e["serverId"] != "s1" || e["ok"] != true || e["readBytesPerSecond"] != 2500000.0 {
		t.Fatalf("entry %v", e)
	}
	if steps, _ := e["steps"].([]any); len(steps) != 1 {
		t.Fatalf("steps %v", e["steps"])
	}
	if _, has := e["writeBytesPerSecond"]; has {
		t.Fatalf("an unmeasured rate must be left out: %v", e)
	}
	if lastProbeJSON(nil) != nil || lastProbeJSON(json.RawMessage(`{}`)) != nil || lastProbeJSON(json.RawMessage(`null`)) != nil {
		t.Fatal("nothing recorded must give nil")
	}
}
