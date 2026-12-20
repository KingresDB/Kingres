// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// A server that reported no driver manifest left `drivers` nil and the list of /cdc/servers said null where the contract has an array (console bug B1 of 0.5.4).
func TestCdcServersNeverAnswerNullLists(t *testing.T) {
	items := []api.CdcServer{{ServerID: "s1"}}
	normalizeCdcServers(items)
	b, err := json.Marshal(api.CdcServerList{Items: items})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "null") && (strings.Contains(string(b), `"drivers":null`) || strings.Contains(string(b), `"runners":null`)) {
		t.Fatalf("a list is null: %s", b)
	}
	if !strings.Contains(string(b), `"drivers":[]`) || !strings.Contains(string(b), `"runners":[]`) {
		t.Fatalf("%s", b)
	}
}
