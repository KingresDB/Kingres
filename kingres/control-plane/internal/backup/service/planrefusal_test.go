// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// The plan of a table or a database restore refuses a distributed table up front, with the reason and the way out, instead of letting the run
// stop with "only an ordinary table can be restored" after the plan said yes.
func TestPlanRefusesADistributedTable(t *testing.T) {
	latest := restoreplan.Target{Type: restoreplan.TargetLatest}
	dist := map[string][]string{"shop": {"public.accounts", "public.orders"}, "mixed": {"public.accounts"}}
	s := &Service{Distributed: func(_ context.Context, database string) ([]string, error) { return dist[database], nil }}
	db := restoreplan.Request{Kind: restoreplan.KindDatabase, Target: latest, Database: "shop", NewName: "shop_rp"}
	var r *restoreplan.Refusal
	err := s.refuseDistributed(context.Background(), db)
	if !errors.As(err, &r) || r.Code != restoreplan.CodeTargetNotAllowed {
		t.Fatalf("a database with distributed tables: %v", err)
	}
	for _, want := range []string{"public.accounts", "public.orders", "restore of the cluster", "the database shop is sharded"} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("the text %q lacks %q", r.Text, want)
		}
	}
	// the same refusal comes from PlanRestore, before anything reads the repository
	if _, err := s.PlanRestore(context.Background(), db); !errors.As(err, &r) || r.Code != restoreplan.CodeTargetNotAllowed {
		t.Fatalf("PlanRestore: %v", err)
	}
	// a table: only that table counts
	tbl := restoreplan.Request{Kind: restoreplan.KindTable, Target: latest, Database: "mixed", Table: "public.accounts", NewName: "accounts_rp"}
	if err := s.refuseDistributed(context.Background(), tbl); !errors.As(err, &r) || !strings.Contains(r.Text, "public.accounts") {
		t.Fatalf("a distributed table: %v", err)
	}
	tbl.Table = "public.notes"
	if err := s.refuseDistributed(context.Background(), tbl); err != nil {
		t.Fatalf("an ordinary table of the same database: %v", err)
	}
	// a read that fails is an error, not "none"
	bad := &Service{Distributed: func(context.Context, string) ([]string, error) { return nil, errors.New("connection refused") }}
	if err := bad.refuseDistributed(context.Background(), db); err == nil || errors.As(err, &r) {
		t.Fatalf("a failed read must fail the request: %v", err)
	}
	// more than ten tables: ten are named and the rest are counted, and the text is the plan's
	var many []string
	for i := 0; i < 250; i++ {
		many = append(many, fmt.Sprintf("public.t%03d", i))
	}
	big := &Service{Distributed: func(context.Context, string) ([]string, error) { return many, nil }}
	if err := big.refuseDistributed(context.Background(), db); !errors.As(err, &r) || !strings.Contains(r.Text, "and 240 more") {
		t.Fatalf("many tables: %v", err)
	}
	if err := big.refuseDistributed(context.Background(), restoreplan.Request{Kind: restoreplan.KindTable, Target: latest, Database: "shop", Table: "public.t249", NewName: "x"}); !errors.As(err, &r) {
		t.Fatalf("a table past the old cap of 200 must be found: %v", err)
	}
	// a database without distributed tables, a cluster or an instance restore, and a server that cannot tell: no refusal here
	if err := s.refuseDistributed(context.Background(), restoreplan.Request{Kind: restoreplan.KindDatabase, Target: latest, Database: "plaindb", NewName: "p2"}); err != nil {
		t.Fatalf("a plain database: %v", err)
	}
	if err := s.refuseDistributed(context.Background(), restoreplan.Request{Kind: restoreplan.KindCluster, Target: latest}); err != nil {
		t.Fatalf("a cluster restore: %v", err)
	}
	if err := (&Service{}).refuseDistributed(context.Background(), db); err != nil {
		t.Fatalf("no reader: %v", err)
	}
}
