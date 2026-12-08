// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The calls of the shared credential store (credential-store-040.md 7.2, internal-api.md "Secrets"). The leader pushes a slot to the servers of the audience; no call
// reads a secret from a server. The bodies of the calls that carry a slot hold the value and are never logged; none of the errors below repeats a value.

// CredPeers is the client side: the leader's view of the stores of the other servers (credsvc.Peers).
type CredPeers struct{ M *Manager }

var _ credsvc.Peers = CredPeers{}

// Node is the store of one server.
func (p CredPeers) Node(server string) credsvc.Node { return credNode{m: p.M, server: server} }

type credNode struct {
	m      *Manager
	server string
}

func credErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, peerclient.ErrUnreachable) {
		return fmt.Errorf("%w", credsvc.ErrUnreachable)
	}
	return err
}

func (n credNode) Put(ctx context.Context, w credsvc.PutWire) (credsvc.Ack, error) {
	var ack credsvc.Ack
	err := n.m.do(ctx, n.server, "POST", "/secrets/put", w.Wire(), &ack) // the one place where the value is serialised
	return ack, credErr(err)
}

func (n credNode) Promote(ctx context.Context, id string, gen int64) error {
	return credErr(n.m.do(ctx, n.server, "POST", "/secrets/promote", SecretRef{ID: id, Gen: gen}, &wire.Empty{}))
}

func (n credNode) Discard(ctx context.Context, id string, gen int64) error {
	return credErr(n.m.do(ctx, n.server, "POST", "/secrets/discard", SecretRef{ID: id, Gen: gen}, &wire.Empty{}))
}

func (n credNode) Delete(ctx context.Context, id string, gen int64) error {
	return credErr(n.m.do(ctx, n.server, "POST", "/secrets/delete", SecretRef{ID: id, Gen: gen}, &wire.Empty{}))
}

func (n credNode) Forget(ctx context.Context, id string) error {
	return credErr(n.m.do(ctx, n.server, "POST", "/secrets/forget", SecretRef{ID: id}, &wire.Empty{}))
}

func (n credNode) Wipe(ctx context.Context) error {
	return credErr(n.m.do(ctx, n.server, "POST", "/secrets/wipe", wire.Empty{}, &wire.Empty{}))
}

func (n credNode) Report(ctx context.Context) (credsvc.ServerReport, error) {
	var out credsvc.ServerReport
	err := n.m.do(ctx, n.server, "POST", "/secrets/report", wire.Empty{}, &out)
	return out, credErr(err)
}

// Rekey asks a server to move its files to a new root key (design 5.3); the key of a server is its own, so no other server is involved.
func (p CredPeers) Rekey(ctx context.Context, server string) error {
	return credErr(p.M.do(ctx, server, "POST", "/secrets/rekey", wire.Empty{}, &wire.Empty{}))
}

// credRefused maps what the store says to the answer of the internal API. The texts are the fixed words of the errors.
func credRefused(err error) error {
	code, status := "secret_refused", http.StatusUnprocessableEntity
	switch {
	case errors.Is(err, credsvc.ErrKindUnavailable):
		code = "kind_unavailable"
	case errors.Is(err, credsvc.ErrNotInAudience):
		code = "not_in_audience"
	case errors.Is(err, credsvc.ErrNoRecord):
		code = "no_record"
	case errors.Is(err, credsvc.ErrBindingNotRecord):
		code = "binding_not_record"
	case errors.Is(err, secretstore.ErrTombstoned):
		code = "tombstoned"
	case errors.Is(err, secretstore.ErrNotFound):
		code, status = "not_found", http.StatusNotFound
	}
	return &internalapi.CallError{Status: status, Code: code, Message: err.Error()}
}

// handleCredCall answers the calls above on the receiving server.
func (r *Receiver) handleCredCall(ctx context.Context, key string, body []byte) (any, error) {
	l := r.M.Cred
	if l == nil {
		return nil, &internalapi.CallError{Status: http.StatusNotImplemented, Code: "not_available", Message: "this server has no store for secrets"}
	}
	switch key {
	case "POST /secrets/put":
		w, err := decode[credsvc.PutWire](body)
		if err != nil {
			return nil, err
		}
		defer func() {
			for _, v := range w.Fields {
				for i := range v {
					v[i] = 0
				}
			}
		}()
		ack, err := l.Put(ctx, w)
		if err != nil {
			return nil, credRefused(err)
		}
		return ack, nil
	case "POST /secrets/promote", "POST /secrets/discard", "POST /secrets/delete", "POST /secrets/forget":
		req, err := decode[SecretRef](body)
		if err != nil {
			return nil, err
		}
		switch key {
		case "POST /secrets/promote":
			err = l.Promote(ctx, req.ID, req.Gen)
		case "POST /secrets/discard":
			err = l.Discard(ctx, req.ID, req.Gen)
		case "POST /secrets/delete":
			err = l.Delete(ctx, req.ID, req.Gen)
		default:
			err = l.Forget(ctx, req.ID)
		}
		if err != nil {
			return nil, credRefused(err)
		}
		return wire.Empty{}, nil
	case "POST /secrets/wipe":
		if err := l.Wipe(ctx); err != nil {
			return nil, credRefused(err)
		}
		return wire.Empty{}, nil
	case "POST /secrets/rekey":
		if err := l.Store.Rekey(); err != nil {
			return nil, credRefused(err)
		}
		return wire.Empty{}, nil
	case "POST /secrets/report":
		rep, err := l.Report(ctx)
		if err != nil {
			return nil, credRefused(err)
		}
		return rep, nil
	}
	return nil, &internalapi.CallError{Status: http.StatusNotFound, Code: "not_found", Message: "No such call."}
}
