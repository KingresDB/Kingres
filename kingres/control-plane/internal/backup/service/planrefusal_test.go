// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
)

// The plan of an instance restore of the map group is refused with the reason of the start (issue 70).
func TestRefuseMapGroup(t *testing.T) {
	zero, one := 0, 1
	req := restoreplan.Request{Kind: restoreplan.KindInstance, GroupID: &zero, Target: restoreplan.Target{Type: restoreplan.TargetLatest}}
	var r *restoreplan.Refusal
	if err := refuseMapGroup(req); !errors.As(err, &r) || r.Code != restoreplan.CodeTargetNotAllowed {
		t.Fatalf("group 0: %v", err)
	}
	if err := checkInstanceConfirm(RestoreRequest{Request: req}, restoreplan.Plan{}); !errors.As(err, &r) || r.Code != restoreplan.CodeTargetNotAllowed {
		t.Fatalf("the start: %v", err)
	}
	req.GroupID = &one
	if err := refuseMapGroup(req); err != nil {
		t.Fatalf("group 1: %v", err)
	}
	req.Kind, req.GroupID = restoreplan.KindCluster, &zero
	if err := refuseMapGroup(req); err != nil {
		t.Fatalf("a cluster restore names no map group: %v", err)
	}
}
