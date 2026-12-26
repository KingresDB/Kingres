// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/monitor"
)

func TestEscrowConditions(t *testing.T) {
	for _, tc := range []struct {
		name            string
		others, current int
		enabled, auto   bool
		severity, text  string // "" severity: no condition
	}{
		{name: "one server", auto: true},
		{name: "off with automatic failover", others: 2, auto: true, severity: "warning", text: "Automatic failover is on"},
		{name: "off without", others: 1, severity: "info", text: "ca-escrow set --enabled"},
		{name: "on, no copy yet", others: 2, enabled: true, severity: "warning", text: "no server holds a current copy"},
		{name: "on with a copy", others: 2, current: 1, enabled: true, auto: true},
	} {
		got := escrowConditions(tc.others, tc.current, tc.enabled, tc.auto)
		if tc.severity == "" {
			if len(got) != 0 {
				t.Errorf("%s: %v", tc.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Severity != tc.severity || got[0].Subject != "cluster" || got[0].Kind != AlertCANotEscrowed || !strings.Contains(got[0].Message, tc.text) {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// Switching the escrow on updates the alerts at once: the warning goes, and certificateAuthorityUnavailable is resolved on a leader that holds the key.
func TestSetEscrowUpdatesTheAlertsAboutTheKey(t *testing.T) {
	c := newEscrowCluster(t, "a", "b", "c")
	leader := c.servers["a"]
	var raised []monitor.Condition
	var evaluated map[string]bool
	leader.escrowAutoFailover = func(context.Context) (bool, error) { return true, nil }
	leader.escrowAlerts = func(_ context.Context, conds []monitor.Condition, ev map[string]bool) error {
		raised, evaluated = conds, ev
		return nil
	}
	ctx := context.Background()
	if err := leader.ReconcileEscrowAlerts(ctx); err != nil {
		t.Fatal(err)
	}
	if len(raised) != 1 || raised[0].Kind != AlertCANotEscrowed || raised[0].Severity != "warning" {
		t.Fatalf("escrow off: %v", raised)
	}
	if st, err := leader.SetEscrow(ctx, true); err != nil || !st.Complete {
		t.Fatalf("%v %+v", err, st)
	}
	if len(raised) != 0 || !evaluated[AlertCANotEscrowed] || !evaluated[alertCAUnavailable] {
		t.Fatalf("escrow on: %v %v", raised, evaluated)
	}
}
