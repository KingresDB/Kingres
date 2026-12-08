// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

type liveDir struct{}

func (liveDir) Servers(context.Context) (credsvc.Servers, error) {
	return credsvc.Servers{All: []string{"s1"}, MapGroup: []string{"s1"}}, nil
}

func liveOps(t *testing.T, opts secretstore.Options) (*ops.Ops, *secretstore.Store) {
	t.Helper()
	st, err := secretstore.OpenWith(t.TempDir(), opts)
	if err != nil {
		t.Fatal(err)
	}
	owners := &credsvc.OwnerRegistry{}
	local := &credsvc.Local{Store: st, ServerID: "s1"}
	return &ops.Ops{CredOwners: owners, Creds: &credsvc.Service{Self: "s1", Local: local, Peers: credsvc.NoPeers{}, Dir: liveDir{}, Records: credsvc.NewMemRecords(), Owners: owners}}, st
}

// With a credential store on this server the live transfer is put on it: both owners are registered (the store asks every owner kind what references a secret),
// both kinds are open, and the switch asks the store whether the key of every server that can lead can be opened.
func TestTheLiveTransferIsPutOnTheCredentialStore(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(secretstore.SetKindAvailable(secretstore.KindTransferConnection, false))
	t.Cleanup(secretstore.SetKindAvailable(secretstore.KindTransferRole, false))
	o, _ := liveOps(t, secretstore.Options{})
	owners := o.CredOwners
	asked := 0
	records := livetransfer.Records{Run: func(context.Context, func(tx pgx.Tx) error) error { asked++; return nil }}

	if secretstore.KindAvailable(secretstore.KindTransferConnection) || secretstore.KindAvailable(secretstore.KindTransferRole) {
		t.Fatal("the kinds are open before the wiring")
	}
	store := wireLiveSecrets(o, records)
	if _, isNo := store.(transferconn.NoStore); isNo {
		t.Fatal("a server with a credential store got the store that is never ready")
	}
	for _, k := range []secretstore.Kind{secretstore.KindTransferConnection, secretstore.KindTransferRole} {
		if !secretstore.KindAvailable(k) {
			t.Errorf("the kind %s is closed", k)
		}
	}
	// the store asks every registered owner kind what references a secret: the connections and the transfers
	if refs, err := owners.References(ctx, "s-000000000000000000000000"); err != nil || len(refs) != 0 || asked != 2 {
		t.Errorf("%d owners were asked (%v %v), want both", asked, refs, err)
	}
	// the switch: a ready server lets it go on, a server whose key cannot be opened does not
	ok, err := o.LiveGate.ReadableEverywhere(ctx)
	if err != nil || !ok {
		t.Fatalf("a ready store: %v %v", ok, err)
	}
	if err := livetransfer.CheckSwitch(ctx, o.LiveGate, true); err != nil {
		t.Errorf("%v", err)
	}
}

// Without a credential store nothing is kept and the switch cannot go on.
func TestWithoutACredentialStoreTheKindsStayClosedAndNothingIsReady(t *testing.T) {
	t.Cleanup(secretstore.SetKindAvailable(secretstore.KindTransferConnection, false))
	store := wireLiveSecrets(&ops.Ops{}, livetransfer.Records{})
	if _, isNo := store.(transferconn.NoStore); !isNo {
		t.Fatalf("%T", store)
	}
	if secretstore.KindAvailable(secretstore.KindTransferConnection) {
		t.Error("the kind is open without a store")
	}
	if bad, err := store.NotReady(context.Background()); err != nil || len(bad) == 0 {
		t.Errorf("%v %v", bad, err)
	}
}

// A server that can lead and cannot open the key of the store keeps the switch off, with the answer of the contract that says why.
func TestTheSwitchStaysOffWhileTheKeyOfALeaderCannotBeOpened(t *testing.T) {
	t.Cleanup(secretstore.SetKindAvailable(secretstore.KindTransferConnection, false))
	t.Cleanup(secretstore.SetKindAvailable(secretstore.KindTransferRole, false))
	// an external key file that is not there: nothing is regenerated and every secret on this server is unreadable
	o, _ := liveOps(t, secretstore.Options{KeyFile: filepath.Join(t.TempDir(), "no-such-key")})
	wireLiveSecrets(o, livetransfer.Records{})
	ok, err := o.LiveGate.ReadableEverywhere(context.Background())
	if err != nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
	var p *problem.Problem
	if err := livetransfer.CheckSwitch(context.Background(), o.LiveGate, true); !errors.As(err, &p) || p.Code != problem.CredentialSealUnavailable {
		t.Errorf("%v", err)
	}
}
