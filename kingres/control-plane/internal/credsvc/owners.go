// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// OwnerProvider is what one kind of owner gives the store: the binding of an owner record, and the references it makes to secrets. Phase 22 registers
// "backupRepository", phase 24 "transferConnection" and "transfer", phase 16 "networkAccessRule"; each is the code that understands its own record.
type OwnerProvider interface {
	// Binding is the binding that the owner record carries for a secret of the kind (the endpoint and bucket of the repository, the host, port, database and user of
	// the connection). An owner that does not exist, or that cannot hold such a secret, is an error.
	Binding(ctx context.Context, ownerID string, kind secretstore.Kind) (secretstore.Binding, error)
	// References lists the records of this owner kind that reference the secret (and, for a connection, an object of a transfer that is left on the target).
	References(ctx context.Context, secretID string) ([]OwnerRef, error)
}

// OwnerRegistry is an Owners that dispatches on the kind of the owner. An owner kind that nobody registered has no secrets: a stage for it is refused.
type OwnerRegistry struct {
	mu sync.RWMutex
	m  map[string]OwnerProvider
}

// Register adds the provider of an owner kind (replacing an earlier one).
func (r *OwnerRegistry) Register(ownerKind string, p OwnerProvider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]OwnerProvider{}
	}
	r.m[ownerKind] = p
}

// Binding implements Owners.
func (r *OwnerRegistry) Binding(ctx context.Context, owner OwnerRef, kind secretstore.Kind) (secretstore.Binding, error) {
	r.mu.RLock()
	p, ok := r.m[owner.Kind]
	r.mu.RUnlock()
	if !ok {
		return nil, ErrNoOwners
	}
	return p.Binding(ctx, owner.ID, kind)
}

// References implements Owners: the references of every registered owner kind.
func (r *OwnerRegistry) References(ctx context.Context, secretID string) ([]OwnerRef, error) {
	r.mu.RLock()
	ps := make([]OwnerProvider, 0, len(r.m))
	for _, p := range r.m {
		ps = append(ps, p)
	}
	r.mu.RUnlock()
	var out []OwnerRef
	for _, p := range ps {
		refs, err := p.References(ctx, secretID)
		if err != nil {
			return nil, err // a delete is not allowed on a guess
		}
		out = append(out, refs...)
	}
	return out, nil
}

var _ Owners = (*OwnerRegistry)(nil)

// NoPeers is the Peers of a server that is alone: every other server is unreachable.
type NoPeers struct{}

// Node implements Peers.
func (NoPeers) Node(string) Node { return noNode{} }

type noNode struct{}

func (noNode) Put(context.Context, PutWire) (Ack, error)    { return Ack{}, ErrUnreachable }
func (noNode) Promote(context.Context, string, int64) error { return ErrUnreachable }
func (noNode) Discard(context.Context, string, int64) error { return ErrUnreachable }
func (noNode) Delete(context.Context, string, int64) error  { return ErrUnreachable }
func (noNode) Forget(context.Context, string) error         { return ErrUnreachable }
func (noNode) Wipe(context.Context) error                   { return ErrUnreachable }
func (noNode) Report(context.Context) (ServerReport, error) { return ServerReport{}, ErrUnreachable }
