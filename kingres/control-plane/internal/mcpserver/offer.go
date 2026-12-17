// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package mcpserver

import (
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

// Offer is what the policy does with one operation, before the role of a sign-in is known.
type Offer struct {
	Operation contract.Operation
	Summary   string
	// Offered is false when the operation is never given to an agent under the policy; Why says why.
	Offered bool
	Why     string
	// Destroys and NeedsConfirmation describe a call of it.
	Destroys          bool
	NeedsConfirmation bool
}

// Offers lists every operation of the contract with what the policy does with it, sorted by id. The role of the
// sign-in narrows the list further when the server runs (kingres_session says how many are left).
func Offers(p Policy) ([]Offer, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	cat, err := Catalog()
	if err != nil {
		return nil, err
	}
	s := &Server{o: Options{Policy: p}, cat: cat}
	var out []Offer
	for _, op := range contract.Operations() {
		ok, why := s.availability(op, nil)
		o := Offer{Operation: op, Offered: ok, Why: why, Destroys: Destructive(op), NeedsConfirmation: needsConfirmation(p.Confirm, op)}
		if d := cat.Operations[op.ID]; d != nil {
			o.Summary = d.Summary
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Operation.ID < out[j].Operation.ID })
	return out, nil
}
