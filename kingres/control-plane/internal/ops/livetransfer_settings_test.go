// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

type liveGateFake struct {
	sealed bool
	active int
	calls  int
}

func (g *liveGateFake) ReadableEverywhere(context.Context) (bool, error) {
	g.calls++
	return g.sealed, nil
}
func (g *liveGateFake) ActiveTransfers(context.Context) (int, error) { g.calls++; return g.active, nil }

func problemOf(t *testing.T, err error) *problem.Problem {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) {
		t.Fatalf("not a problem: %v", err)
	}
	return p
}

// The switch of the live transfer is decided before anything is stored: an update that passes the gate reaches the store, which this
// test has none of (an Ops without a service connector answers unsupported_operation), so reaching it proves that the gate let it by.
func TestLiveTransferSwitchIsDecidedBeforeTheStore(t *testing.T) {
	yes, no := true, false
	ctx := context.Background()
	up := func(g *liveGateFake, u api.LiveTransferSettingsUpdate) error {
		_, err := (&Ops{LiveGate: g}).UpdateClusterSettings(ctx, "alice", api.ClusterSettingsUpdateRequest{LiveTransfer: &u})
		return err
	}
	if p := problemOf(t, up(&liveGateFake{sealed: false}, api.LiveTransferSettingsUpdate{Enabled: &yes})); p.Code != problem.CredentialSealUnavailable || p.Status != 422 {
		t.Errorf("a server whose key cannot be opened: %+v", p)
	}
	if p := problemOf(t, up(&liveGateFake{active: 1}, api.LiveTransferSettingsUpdate{Enabled: &no})); p.Code != problem.TransferInProgress || p.Status != 409 {
		t.Errorf("an active transfer: %+v", p)
	}
	if p := problemOf(t, up(&liveGateFake{sealed: true}, api.LiveTransferSettingsUpdate{Enabled: &yes})); p.Code != problem.UnsupportedOp {
		t.Errorf("sealed everywhere must reach the store: %+v", p)
	}
	if p := problemOf(t, up(&liveGateFake{}, api.LiveTransferSettingsUpdate{Enabled: &no})); p.Code != problem.UnsupportedOp {
		t.Errorf("nothing active must reach the store: %+v", p)
	}
	// A change that does not touch the switch never asks the gate.
	g := &liveGateFake{}
	n := 3
	if p := problemOf(t, up(g, api.LiveTransferSettingsUpdate{MaxActive: &n})); p.Code != problem.UnsupportedOp || g.calls != 0 {
		t.Errorf("maxActive: %+v, gate asked %d times", p, g.calls)
	}
}

func TestLiveTransferSettingsAreValidated(t *testing.T) {
	ctx := context.Background()
	big := 99
	_, err := (&Ops{LiveGate: &liveGateFake{}}).UpdateClusterSettings(ctx, "alice", api.ClusterSettingsUpdateRequest{LiveTransfer: &api.LiveTransferSettingsUpdate{MaxActive: &big}})
	p := problemOf(t, err)
	if p.Code != problem.ValidationFailed || len(p.Errors) != 1 || p.Errors[0].Field != "/liveTransfer/maxActive" {
		t.Errorf("%+v", p)
	}
	_, err = (&Ops{}).UpdateClusterSettings(ctx, "alice", api.ClusterSettingsUpdateRequest{LiveTransfer: &api.LiveTransferSettingsUpdate{}})
	p = problemOf(t, err)
	if p.Code != problem.ValidationFailed || len(p.Errors) != 1 || p.Errors[0].Field != "/liveTransfer" {
		t.Errorf("empty update: %+v", p)
	}
}
