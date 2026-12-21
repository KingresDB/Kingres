// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func TestValidateRepairRestored(t *testing.T) {
	cases := []struct {
		name         string
		req          api.RepairRestoredTableLedgerRequest
		mode, hist   string
		wantFieldsIn string // "" means valid
	}{
		{"append only, default history", api.RepairRestoredTableLedgerRequest{Mode: "appendOnly", AcknowledgeLedgerRestart: true}, "append_only", "rename", ""},
		{"updatable, drop", api.RepairRestoredTableLedgerRequest{Mode: "updatable", History: "drop", AcknowledgeLedgerRestart: true}, "updatable", "drop", ""},
		{"updatable, rename", api.RepairRestoredTableLedgerRequest{Mode: "updatable", History: "rename", AcknowledgeLedgerRestart: true}, "updatable", "rename", ""},
		{"no mode", api.RepairRestoredTableLedgerRequest{AcknowledgeLedgerRestart: true}, "", "", "/mode"},
		{"bad mode", api.RepairRestoredTableLedgerRequest{Mode: "append_only", AcknowledgeLedgerRestart: true}, "", "", "/mode"},
		{"bad history", api.RepairRestoredTableLedgerRequest{Mode: "updatable", History: "keep", AcknowledgeLedgerRestart: true}, "", "", "/history"},
		{"no acknowledgement", api.RepairRestoredTableLedgerRequest{Mode: "updatable"}, "", "", "/acknowledgeLedgerRestart"},
	}
	for _, c := range cases {
		mode, hist, err := validateRepairRestored(c.req)
		if c.wantFieldsIn == "" {
			if err != nil || mode != c.mode || hist != c.hist {
				t.Errorf("%s: got %q %q %v", c.name, mode, hist, err)
			}
			continue
		}
		if err == nil || !strings.Contains(fieldsOf(t, err), c.wantFieldsIn) {
			t.Errorf("%s: want a problem on %s, got %v", c.name, c.wantFieldsIn, err)
		}
	}
}

func TestRepairRestoredNamesNoDatabase(t *testing.T) {
	o := &Ops{}
	ok := api.RepairRestoredTableLedgerRequest{Mode: "appendOnly", AcknowledgeLedgerRestart: true}
	if err := o.RepairRestoredLedger(context.Background(), "bad name\x00", "public", "t", ok); codeOf(err) != "not_found" {
		t.Errorf("a bad database name: %v", err)
	}
	if err := o.RepairRestoredLedger(context.Background(), "shop", "public", "t", ok); codeOf(err) != "unsupported_operation" {
		t.Errorf("a server without an instance: %v", err)
	}
	if err := o.RepairRestoredLedger(context.Background(), "shop", "public", "t", api.RepairRestoredTableLedgerRequest{Mode: "appendOnly"}); codeOf(err) != "validation_failed" {
		t.Errorf("without the acknowledgement: %v", err)
	}
}
