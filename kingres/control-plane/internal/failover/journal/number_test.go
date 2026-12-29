// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package journal

import (
	"encoding/json"
	"testing"
)

// The report of a failover of the map group takes the timeline and the wait for the lease from events that are in memory
// and, after a restart, from events read from the file.
func TestEventNumberInMemoryAndFromTheFile(t *testing.T) {
	written := Event{Detail: map[string]any{"waitMs": 1500, "timeline": int64(2)}}
	b, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	var read Event
	if err := json.Unmarshal(b, &read); err != nil {
		t.Fatal(err)
	}
	for _, e := range []Event{written, read} {
		if w, ok := e.Number("waitMs"); !ok || w != 1500 {
			t.Errorf("waitMs %v %v of %#v", w, ok, e.Detail)
		}
		if tl, ok := e.Number("timeline"); !ok || tl != 2 {
			t.Errorf("timeline %v %v of %#v", tl, ok, e.Detail)
		}
	}
	if _, ok := written.Number("none"); ok {
		t.Error("a member that is not there")
	}
}
