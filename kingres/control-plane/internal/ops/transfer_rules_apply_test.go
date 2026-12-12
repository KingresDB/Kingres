// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// The wiring passes the method of Ops as the applier of the transfer rules.
var _ livetransfer.RuleApplier = livetransfer.RuleApplierFunc((&Ops{}).ApplyTransferRulesEverywhere)

// The kind is part of the closed set of ApplyLocal, takes structured values only, and a server without an instance refuses it.
func TestApplyLocalTransferRulesKind(t *testing.T) {
	o := &Ops{}
	if err := o.ApplyLocal(context.Background(), ApplyTransferRules, []byte(`{"set":{"revision":1,"rules":[]},"surprise":1}`)); err == nil {
		t.Error("an unknown field was accepted")
	}
	if err := o.ApplyLocal(context.Background(), ApplyTransferRules, []byte(`{"set":{"revision":1,"rules":[]},"rules":[],"tlsRequired":false}`)); err == nil {
		t.Error("a server without an instance accepted the rules")
	}
	_ = instance.TransferRules{}
}
