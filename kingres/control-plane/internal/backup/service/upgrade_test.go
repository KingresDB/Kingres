// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
)

func TestUpgradeInfoOf(t *testing.T) {
	if UpgradeInfoOf("none", "", 0, false) != nil || UpgradeInfoOf("none", "", 9, false) != nil {
		t.Fatal("a finished upgrade is none")
	}
	if u := UpgradeInfoOf("mixed", "0.3.1", 41, false); u == nil || u.Name != "41" || u.Target != "0.3.1" || u.State != "mixed" {
		t.Fatalf("%+v", u)
	}
	if u := UpgradeInfoOf("mixed", "0.3.1", 0, false); u == nil || u.Name != "0.3.1" {
		t.Fatalf("no task: %+v", u)
	}
	if u := UpgradeInfoOf("none", "", 7, true); u == nil || u.Name != "7" || u.State != "none" {
		t.Fatalf("a paused run before the first restart: %+v", u)
	}
}

// The typed confirmation of a cluster restore names the unfinished upgrade when the plan does (design 24, item a).
func TestAClusterRestoreConfirmationNamesTheUpgrade(t *testing.T) {
	s := &Service{}
	pt := "rp-1"
	plan := restoreplan.Plan{Point: &pt}
	req := RestoreRequest{Confirm: &RestoreConfirm{Word: "restore", RestorePoint: "rp-1"},
		AcknowledgeDataLoss: true, AcknowledgeDowntime: true, AcknowledgeLedger: true, AcknowledgeSequences: true, AcknowledgeStandbys: true}
	if err := s.checkClusterConfirm(req, plan); err != nil {
		t.Fatalf("no upgrade, no name: %v", err)
	}
	plan.Upgrade = &restoreplan.UpgradeInfo{Name: "41", Target: "0.3.1", State: "mixed"}
	var ve *ValidationError
	if err := s.checkClusterConfirm(req, plan); !errors.As(err, &ve) || ve.Field != "confirm.upgrade" {
		t.Fatalf("without the id: %v", err)
	}
	req.Confirm.Upgrade = "40"
	if err := s.checkClusterConfirm(req, plan); !errors.As(err, &ve) {
		t.Fatalf("a wrong id: %v", err)
	}
	req.Confirm.Upgrade = "41"
	if err := s.checkClusterConfirm(req, plan); err != nil {
		t.Fatalf("the id: %v", err)
	}
}
