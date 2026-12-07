// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"errors"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The calls of the sealed store of the stored LDAP bind password (phase 16, design 4.3a A.3). They run over the mutual-TLS server-to-server API; a body that carries
// a slot holds the password, so none of these bodies is logged and none of the errors below repeats a value.

// SecretRef names a reference, a generation and a slot kind in the calls that need no password.
type SecretRef struct {
	ID   string `json:"id"`
	Gen  int64  `json:"gen,omitempty"`
	Kind string `json:"kind,omitempty"`
}

var _ ops.SecretPeers = (*Manager)(nil)

// SecretState asks a server for the generations it holds of a reference.
func (m *Manager) SecretState(ctx context.Context, server, id string) (ops.SecretLocalState, error) {
	var out ops.SecretLocalState
	err := m.do(ctx, server, "POST", "/secret/state", SecretRef{ID: id}, &out)
	return out, err
}

// SecretInstall writes a slot (the stage of a generation, or the install of a fetched slot) on a server.
func (m *Manager) SecretInstall(ctx context.Context, server string, w ops.SecretWire) error {
	return m.do(ctx, server, "POST", "/secret/install", w, &wire.Empty{})
}

// SecretPromote promotes the staged slot of a generation on a server.
func (m *Manager) SecretPromote(ctx context.Context, server, id string, gen int64) error {
	return m.do(ctx, server, "POST", "/secret/promote", SecretRef{ID: id, Gen: gen}, &wire.Empty{})
}

// SecretDelete removes the slots on a server and writes the tombstone.
func (m *Manager) SecretDelete(ctx context.Context, server, id string, gen int64) error {
	return m.do(ctx, server, "POST", "/secret/delete", SecretRef{ID: id, Gen: gen}, &wire.Empty{})
}

// SecretFetch asks a holder for a slot.
func (m *Manager) SecretFetch(ctx context.Context, server, id, kind string) (ops.SecretWire, error) {
	var out ops.SecretWire
	err := m.do(ctx, server, "POST", "/secret/fetch", SecretRef{ID: id, Kind: kind}, &out)
	return out, err
}

// handleSecretCall answers the calls above on the receiving server.
func (r *Receiver) handleSecretCall(ctx context.Context, key string, body []byte) (any, error) {
	m := r.M
	if m.Ops == nil {
		return nil, &internalapi.CallError{Status: http.StatusNotImplemented, Code: "not_available", Message: "this server cannot run operations"}
	}
	refused := func(err error) error {
		// the text of a store error never carries a value: it is made of fixed words and the names of the store
		code, status := "secret_refused", http.StatusUnprocessableEntity
		if errors.Is(err, secretstore.ErrNotFound) {
			code, status = "not_found", http.StatusNotFound
		}
		return &internalapi.CallError{Status: status, Code: code, Message: err.Error()}
	}
	switch key {
	case "POST /secret/state":
		req, err := decode[SecretRef](body)
		if err != nil {
			return nil, err
		}
		st, err := m.Ops.SecretStateLocal(req.ID)
		if err != nil {
			return nil, refused(err)
		}
		return st, nil
	case "POST /secret/fetch":
		req, err := decode[SecretRef](body)
		if err != nil {
			return nil, err
		}
		w, err := m.Ops.SecretFetchLocal(req.ID, req.Kind)
		if err != nil {
			return nil, refused(err)
		}
		return w, nil
	case "POST /secret/install":
		w, err := decode[ops.SecretWire](body)
		if err != nil {
			return nil, err
		}
		if err := m.Ops.SecretInstallLocal(w); err != nil {
			return nil, refused(err)
		}
		return wire.Empty{}, nil
	case "POST /secret/promote":
		req, err := decode[SecretRef](body)
		if err != nil {
			return nil, err
		}
		if err := m.Ops.SecretPromoteLocal(req.ID, req.Gen); err != nil {
			return nil, refused(err)
		}
		return wire.Empty{}, nil
	case "POST /secret/delete":
		req, err := decode[SecretRef](body)
		if err != nil {
			return nil, err
		}
		if err := m.Ops.SecretDeleteLocal(req.ID, req.Gen); err != nil {
			return nil, refused(err)
		}
		return wire.Empty{}, nil
	}
	return nil, &internalapi.CallError{Status: http.StatusNotFound, Code: "not_found", Message: "No such call."}
}

// MemberCheck is the body of POST /member/check: the server whose membership is asked.
type MemberCheck struct {
	ID string `json:"id"`
}

// MemberCheckAnswer is its answer.
type MemberCheckAnswer struct {
	Member bool `json:"member"`
}

// AskMember asks the leader whether a server is a member (the internal call POST /member/check). It is for a server that does not lead: the list of members is in the
// system database that only the leader holds. An error is never an admission.
func (m *Manager) AskMember(ctx context.Context, leader, peer string) (bool, error) {
	var out MemberCheckAnswer
	if err := m.do(ctx, leader, "POST", "/member/check", MemberCheck{ID: peer}, &out); err != nil {
		return false, err
	}
	return out.Member, nil
}
