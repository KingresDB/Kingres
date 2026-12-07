// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The logins of the connections live in the shared credential store of 0.4.0 (internal/secretstore and internal/credsvc, ADR 0067) as secrets of the kind
// transfer.connection, and nowhere else. This file is the whole of the connection's side of that: the binding of a connection, the store as the service sees it,
// and the owner record that the store asks about (design 6.3 and 7.2 of the store, section 27 of the design of phase 24).

// OwnerKind is the owner kind that the connections register with the store.
const OwnerKind = "transferConnection"

// SystemRootsDigest stands in the binding for "no root certificate is pinned, the system roots decide". The binding of a connection names a digest and cannot name an
// empty one, so a connection without a pinned certificate is bound to this constant; pinning a certificate later is a change of the binding, which makes a new secret.
var SystemRootsDigest = func() string {
	sum := sha256.Sum256([]byte("kingres/transfer-connection/system-roots"))
	return hex.EncodeToString(sum[:])
}()

// BindingOf is the binding of a connection: where its login may be sent (the purpose, host, port, database, user, TLS mode and the pinned root certificate).
// The record of the connection is the owner record; the store compares this binding with the one in the sealed file at every use.
func BindingOf(c Connection) secretstore.ConnectionBinding {
	d := c.RootCertificateDigest
	if d == "" {
		d = SystemRootsDigest
	}
	return secretstore.ConnectionBinding{Purpose: c.Purpose, Host: c.Host, Port: c.Port, Database: c.Database, User: c.User, SSLMode: c.SSLMode, RootCertDigest: d}
}

func sameBinding(a, b secretstore.ConnectionBinding) bool {
	x, err1 := a.Canonical()
	y, err2 := b.Canonical()
	return err1 == nil && err2 == nil && x == y
}

// Write is one write of the secrets of a connection.
type Write struct {
	// ID is empty for a new secret (an id is made) and the id of the secret for a new generation of it. A secret never changes its binding: a changed binding is
	// written with an empty ID.
	ID string
	// Owner is the id of the connection record.
	Owner   int64
	Binding secretstore.ConnectionBinding
	Secrets Secrets
	Actor   string
	// Check runs with the new values before they are used (design 8.1 step 2, the connection test); an error leaves the old values in force.
	Check func(ctx context.Context, s Secrets) error
}

// Written is the answer of a write: the id of the secret and the generation that is active. ID is set whenever a secret exists, also when the write failed.
type Written struct {
	ID         string
	Generation int64
}

// ErrCheckFailed is the error of a write whose check refused the new values.
var ErrCheckFailed = errors.New("transferconn: the check of the new login failed")

// SecretStore is the shared credential store as the connections use it. The values are written and read here and nowhere else.
type SecretStore interface {
	// NotReady lists the servers of the audience (the servers that can lead) that cannot hold or open a secret now: one that does not answer, or whose key is
	// unreadable. An empty list means a secret can be stored.
	NotReady(ctx context.Context) ([]string, error)
	// Write seals the secrets on every server of the audience and activates them.
	Write(ctx context.Context, w Write) (Written, error)
	// Read opens the active secrets of id on this server for a use of the connection with the binding b. A binding that is not the sealed one is refused.
	Read(ctx context.Context, id string, b secretstore.ConnectionBinding) (Secrets, error)
	// Remove deletes the secret on every server (a tombstone); removing what is not there is not an error.
	Remove(ctx context.Context, id string) error
}

// Vault is the leader's side of the store that CredStore calls (credsvc.Service satisfies it).
type Vault interface {
	Stage(ctx context.Context, req credsvc.StageRequest) (credsvc.Staged, error)
	Activate(ctx context.Context, actor, id string, gen int64) (credsvc.Record, error)
	Discard(ctx context.Context, actor, id string, gen int64) (credsvc.Record, error)
	Delete(ctx context.Context, actor, id string) (credsvc.Deleted, error)
}

// Opener is the read of a user of a secret on this server (credsvc.Local satisfies it).
type Opener interface {
	Open(id string, kind secretstore.Kind, want secretstore.Binding) (secretstore.Doc, error)
}

// Audience says which servers hold the secrets of the connections and what each of them reports (the map group, design 7.3).
type Audience interface {
	// Servers lists the servers of the audience.
	Servers(ctx context.Context) ([]string, error)
	// Ready says whether a server answers and can open its key.
	Ready(ctx context.Context, server string) error
}

// CredStore is the SecretStore over the shared credential store.
type CredStore struct {
	Vault    Vault
	Local    Opener
	Audience Audience
}

var _ SecretStore = (*CredStore)(nil)

// NotReady implements SecretStore.
func (s *CredStore) NotReady(ctx context.Context) ([]string, error) {
	servers, err := s.Audience.Servers(ctx)
	if err != nil {
		return nil, err
	}
	var bad []string
	for _, srv := range servers {
		if err := s.Audience.Ready(ctx, srv); err != nil {
			bad = append(bad, srv)
		}
	}
	sort.Strings(bad)
	return bad, nil
}

func storeFields(in Secrets) secretstore.Fields {
	f := secretstore.Fields{}
	for k, v := range in {
		if len(v) > 0 {
			f[k] = secretstore.NewSecret(v)
		}
	}
	return f
}

func secretsFromDoc(d secretstore.Doc) Secrets {
	out := Secrets{}
	for n, v := range d.Fields {
		out[n] = append([]byte(nil), v.Bytes()...)
	}
	return out
}

// Write implements SecretStore.
func (s *CredStore) Write(ctx context.Context, w Write) (Written, error) {
	owner := credsvc.OwnerRef{Kind: OwnerKind, ID: strconv.FormatInt(w.Owner, 10)}
	ctx = withOwnerBinding(ctx, w.Owner, w.Binding)
	st, err := s.Vault.Stage(ctx, credsvc.StageRequest{ID: w.ID, Kind: secretstore.KindTransferConnection, Owner: owner, Binding: w.Binding, Fields: storeFields(w.Secrets), Actor: w.Actor})
	out := Written{ID: st.Record.ID}
	gen := st.Record.StagedGen
	if err != nil {
		if w.ID != "" && gen > 0 {
			// a rotation that was staged on some servers and not on all is not left behind: the old login stays in force and the staged one goes
			_, _ = s.Vault.Discard(context.WithoutCancel(ctx), w.Actor, w.ID, gen)
		}
		return out, err
	}
	if w.Check != nil {
		if cerr := w.Check(ctx, w.Secrets); cerr != nil {
			// the staged generation is useless and holds a login that was refused: it goes, the old one stays in force
			_, _ = s.Vault.Discard(context.WithoutCancel(ctx), w.Actor, out.ID, gen)
			return out, fmt.Errorf("%w", ErrCheckFailed)
		}
	}
	rec, err := s.Vault.Activate(ctx, w.Actor, out.ID, gen)
	if err != nil {
		return out, err
	}
	out.Generation = rec.ActiveGen
	return out, nil
}

// Read implements SecretStore.
func (s *CredStore) Read(_ context.Context, id string, b secretstore.ConnectionBinding) (Secrets, error) {
	d, err := s.Local.Open(id, secretstore.KindTransferConnection, b)
	if err != nil {
		return nil, err
	}
	return secretsFromDoc(d), nil
}

// Remove implements SecretStore.
func (s *CredStore) Remove(ctx context.Context, id string) error {
	_, err := s.Vault.Delete(ctx, "system", id)
	if errors.Is(err, credsvc.ErrNotFound) || errors.Is(err, credsvc.ErrDeleted) {
		return nil
	}
	return err
}

// ------------------------------------------------------------------ the owner record

// ownerState is what a call of the service tells the owner provider while it holds the row of the connection: the binding that the row is about to carry
// (the write happens under the row's lock and before it is committed, so the provider cannot read it from the table) and the connection that is being deleted
// (its row is gone in the same transaction, and a reference that is about to go is not a reference). Only code of this package sets it.
type ownerState struct {
	conn     int64
	binding  *secretstore.ConnectionBinding
	deleting bool
}

type ownerKey struct{}

func withOwnerBinding(ctx context.Context, conn int64, b secretstore.ConnectionBinding) context.Context {
	return context.WithValue(ctx, ownerKey{}, ownerState{conn: conn, binding: &b})
}

func withOwnerDeleting(ctx context.Context, conn int64) context.Context {
	return context.WithValue(ctx, ownerKey{}, ownerState{conn: conn, deleting: true})
}

func ownerStateOf(ctx context.Context) ownerState {
	s, _ := ctx.Value(ownerKey{}).(ownerState)
	return s
}

// OwnerProvider is what the connections give the credential store: the binding of the owner record and the references to a secret (credsvc.OwnerProvider).
type OwnerProvider struct {
	Records livetransfer.Records
}

var _ credsvc.OwnerProvider = OwnerProvider{}

// Binding implements credsvc.OwnerProvider.
func (p OwnerProvider) Binding(ctx context.Context, ownerID string, kind secretstore.Kind) (secretstore.Binding, error) {
	if kind != secretstore.KindTransferConnection {
		return nil, credsvc.ErrNoOwners
	}
	id, err := strconv.ParseInt(ownerID, 10, 64)
	if err != nil {
		return nil, credsvc.ErrNoOwners
	}
	if st := ownerStateOf(ctx); st.conn == id && st.binding != nil {
		return *st.binding, nil
	}
	var c Connection
	err = p.Records.Run(ctx, func(tx pgx.Tx) error {
		var e error
		c, e = scanConn(tx.QueryRow(ctx, `SELECT `+connColumns+` FROM kingres_cp.transfer_connection WHERE connection_id = $1`, id))
		return e
	})
	if err != nil {
		return nil, credsvc.ErrNoOwners
	}
	return BindingOf(c), nil
}

// References implements credsvc.OwnerProvider: the connection whose row names the secret, unless that row is the one that the caller is deleting. An active
// transfer that uses a connection keeps the connection (a foreign key), so it keeps the secret.
func (p OwnerProvider) References(ctx context.Context, secretID string) ([]credsvc.OwnerRef, error) {
	var ids []int64
	err := p.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT connection_id FROM kingres_cp.transfer_connection WHERE secret_id = $1`, secretID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	st := ownerStateOf(ctx)
	var out []credsvc.OwnerRef
	for _, id := range ids {
		if st.deleting && st.conn == id {
			continue
		}
		out = append(out, credsvc.OwnerRef{Kind: OwnerKind, ID: strconv.FormatInt(id, 10)})
	}
	return out, nil
}

// StoreProblem turns an error of the credential store into the answer of the contract. The texts are fixed: they name servers and codes, never a value, a file or
// a key.
func StoreProblem(err error) error {
	var se *credsvc.ServersError
	var re *credsvc.ReferencedError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrCheckFailed):
		return problem.Validation("The connection is not valid.", fieldErr("/password", "the new login was tried on the other server and refused: the old one stays", "check_failed"))
	case errors.As(err, &se):
		return problem.New(problem.ServiceUnavailable, "The credential store could not reach "+strings.Join(se.Servers, ", ")+": the login was not changed. Try again when they answer.").WithRetryAfter(10)
	case errors.As(err, &re):
		return problem.New(problem.ConnectionInUse, "Something still uses the stored login of this connection.")
	case errors.Is(err, secretstore.ErrKindUnavailable), errors.Is(err, credsvc.ErrKindUnavailable):
		return problem.New(problem.CredentialSealUnavailable, "The credential store of this cluster does not hold the logins of the live transfer yet.")
	case errors.Is(err, secretstore.ErrBindingMismatch):
		return problem.New(problem.Conflict, "The stored login does not belong to this address (the record was changed outside the console). Enter the password again.")
	case errors.Is(err, secretstore.ErrUnreadable), errors.Is(err, secretstore.ErrKeyLost), errors.Is(err, secretstore.ErrNotFound):
		return problem.New(problem.ServiceUnavailable, "The stored login of this connection cannot be read on this server.").WithRetryAfter(5)
	}
	return err
}

// NoStore is the store of a process that was not given the credential store (a server that is not configured to manage an instance): nothing is ever ready, so no
// connection can be saved and nothing is stored.
type NoStore struct{}

var errNoStore = errors.New("transferconn: there is no credential store")

// NotReady implements SecretStore.
func (NoStore) NotReady(context.Context) ([]string, error) {
	return []string{"the credential store"}, nil
}

// Write implements SecretStore.
func (NoStore) Write(context.Context, Write) (Written, error) { return Written{}, errNoStore }

// Read implements SecretStore.
func (NoStore) Read(context.Context, string, secretstore.ConnectionBinding) (Secrets, error) {
	return nil, errNoStore
}

// Remove implements SecretStore.
func (NoStore) Remove(context.Context, string) error { return nil }

// ServiceAudience is the Audience over the leader's service: the servers that host the map group (this one always among them) and a report of each.
type ServiceAudience struct{ S *credsvc.Service }

// Servers implements Audience.
func (a ServiceAudience) Servers(ctx context.Context) ([]string, error) {
	sv, err := a.S.Dir.Servers(ctx)
	if err != nil {
		return nil, err
	}
	out := sv.AudienceServers(secretstore.AudienceOf(secretstore.KindTransferConnection))
	for _, m := range out {
		if m == a.S.Self {
			return out, nil
		}
	}
	return append([]string{a.S.Self}, out...), nil
}

// Ready implements Audience: the server answers its report and its key opens.
func (a ServiceAudience) Ready(ctx context.Context, server string) error {
	var rep credsvc.ServerReport
	var err error
	if server == a.S.Self {
		rep, err = a.S.Local.Report(ctx)
	} else {
		rep, err = a.S.Peers.Node(server).Report(ctx)
	}
	if err != nil {
		return err
	}
	if rep.KeyError != "" {
		return errors.New("the key of the credential store cannot be opened")
	}
	return nil
}

// NewCredStore is the SecretStore over the leader's service of the credential store.
func NewCredStore(s *credsvc.Service) *CredStore {
	return &CredStore{Vault: s, Local: s.Local, Audience: ServiceAudience{S: s}}
}
