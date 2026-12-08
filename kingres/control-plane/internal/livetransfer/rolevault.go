// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The password of the replication role of a push (rule R4, design section 27) is a secret of the kind transfer.role in the shared credential store: the leader makes
// it, the store seals it on every server that can lead, and a new leader reads it from there to put it into the subscriptions again. The system database holds the id of
// the secret and nothing else.

// RoleOwnerKind is the owner kind that the transfers register with the credential store.
const RoleOwnerKind = "transfer"

// RoleParams is where the password of a transfer role may be sent: the transfer, the role, the hosts of the groups that the subscriptions connect to, the TLS mode and
// the digest of the cluster's root certificate that they verify with. It is the binding of the secret; a change of any member is a new secret.
type RoleParams struct {
	TransferID  int64
	Role        string
	Hosts       []string
	SSLMode     string
	ClusterRoot string
}

// Binding is the binding of the secret for these parameters.
func (p RoleParams) Binding() secretstore.RoleBinding {
	return secretstore.RoleBinding{TransferID: strconv.FormatInt(p.TransferID, 10), Role: p.Role, Hosts: p.Hosts, SSLMode: p.SSLMode, ClusterRoot: p.ClusterRoot}
}

// RoleLink is the one column that ties a transfer to its secret (live_transfer.role_secret_id).
type RoleLink interface {
	// Get returns the id of the secret of a transfer, empty for none.
	Get(ctx context.Context, transferID int64) (string, error)
	// Reserve names the id in the record only when the record names none, and says whether it did: the first of two writers wins and the other reads the winner's.
	Reserve(ctx context.Context, transferID int64, secretID string) (bool, error)
	// Set records the id (empty clears it).
	Set(ctx context.Context, transferID int64, secretID string) error
	// Referencing lists the transfers whose record names the secret.
	Referencing(ctx context.Context, secretID string) ([]int64, error)
}

// RecordsRoleLink is the RoleLink over the system database.
type RecordsRoleLink struct{ Records Records }

// Get implements RoleLink.
func (l RecordsRoleLink) Get(ctx context.Context, id int64) (string, error) {
	var s *string
	err := l.Records.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT role_secret_id FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&s)
	})
	if s == nil {
		return "", err
	}
	return *s, err
}

// Reserve implements RoleLink.
func (l RecordsRoleLink) Reserve(ctx context.Context, id int64, secretID string) (bool, error) {
	var won bool
	err := l.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET role_secret_id = $2, updated_at = now() WHERE transfer_id = $1 AND role_secret_id IS NULL`, id, secretID)
		won = err == nil && tag.RowsAffected() == 1
		return err
	})
	return won, err
}

// Set implements RoleLink.
func (l RecordsRoleLink) Set(ctx context.Context, id int64, secretID string) error {
	return l.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET role_secret_id = NULLIF($2, ''), updated_at = now() WHERE transfer_id = $1`, id, secretID)
		if err == nil && tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return err
	})
}

// Referencing implements RoleLink.
func (l RecordsRoleLink) Referencing(ctx context.Context, secretID string) ([]int64, error) {
	var out []int64
	err := l.Records.Run(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT transfer_id FROM kingres_cp.live_transfer WHERE role_secret_id = $1 OR progress ->> 'rotationSecretId' = $1`, secretID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

type roleOwnerKey struct{}

// roleOwnerState is what RoleVault tells the owner provider while it writes or deletes (the same device as the connections': the record is not committed or is
// about to go, so the provider cannot read what the call is about to say).
type roleOwnerState struct {
	transfer int64
	binding  *secretstore.RoleBinding
	deleting bool
}

// RoleOwner is what the transfers give the credential store (credsvc.OwnerProvider): the binding of a transfer's role secret and the references to it.
type RoleOwner struct{ Link RoleLink }

var _ credsvc.OwnerProvider = RoleOwner{}

// Binding implements credsvc.OwnerProvider. A transfer holds no record of where the groups are: the binding comes from the caller of RoleVault, which computes it from
// the topology it is about to use, and the store checks that the secret is written for exactly that.
func (RoleOwner) Binding(ctx context.Context, ownerID string, kind secretstore.Kind) (secretstore.Binding, error) {
	id, err := strconv.ParseInt(ownerID, 10, 64)
	st, _ := ctx.Value(roleOwnerKey{}).(roleOwnerState)
	if kind != secretstore.KindTransferRole || err != nil || st.binding == nil || st.transfer != id {
		return nil, credsvc.ErrNoOwners
	}
	return *st.binding, nil
}

// References implements credsvc.OwnerProvider.
func (o RoleOwner) References(ctx context.Context, secretID string) ([]credsvc.OwnerRef, error) {
	ids, err := o.Link.Referencing(ctx, secretID)
	if err != nil {
		return nil, err
	}
	st, _ := ctx.Value(roleOwnerKey{}).(roleOwnerState)
	var out []credsvc.OwnerRef
	for _, id := range ids {
		if st.deleting && st.transfer == id {
			continue
		}
		out = append(out, credsvc.OwnerRef{Kind: RoleOwnerKind, ID: strconv.FormatInt(id, 10)})
	}
	return out, nil
}

// RoleStore is the leader's side of the credential store that RoleVault calls (credsvc.Service).
type RoleStore interface {
	Stage(ctx context.Context, req credsvc.StageRequest) (credsvc.Staged, error)
	Activate(ctx context.Context, actor, id string, gen int64) (credsvc.Record, error)
	Delete(ctx context.Context, actor, id string) (credsvc.Deleted, error)
	// Get tells whether a secret was ever activated (its record): a reserved id that never was has no active generation.
	Get(ctx context.Context, id string) (credsvc.View, error)
}

// RoleOpener is the read of a user of a secret on this server (credsvc.Local).
type RoleOpener interface {
	Open(id string, kind secretstore.Kind, want secretstore.Binding) (secretstore.Doc, error)
}

// ErrRoleSecretMissing says that the record of a transfer names no secret for its role: the transfer pauses with credential_missing until the leader makes one.
var ErrRoleSecretMissing = errors.New("livetransfer: the transfer has no stored password for its role")

// RoleVault makes, reads and removes the password of a transfer's replication role.
type RoleVault struct {
	Link  RoleLink
	Store RoleStore
	Local RoleOpener
	// Actor names the writer in the audit of the store (default "system").
	Actor string
	// Rot and Pending are the record and the pending list of a rotation (nil: the vault cannot rotate).
	Rot     RotationLink
	Pending RotationPending
	// Leak is told of a secret that could not be taken away again after a failed write (nil: nobody): the owner puts its id on the list that the sweep reads.
	Leak func(ctx context.Context, id string)

	// mu keeps two Ensure of one process from meeting in the middle of a write: a writer that is still staging looks, to the other, like a crash that left a reserved
	// id, and healing it under the writer would make a second password.
	mu sync.Mutex
}

func (v *RoleVault) actor() string {
	if v.Actor == "" {
		return "system"
	}
	return v.Actor
}

// NewRolePassword makes a password for a transfer role: 256 random bits as text.
func NewRolePassword() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Ensure returns the password of the transfer's role: the stored one when the record names a secret and it opens for these parameters (a step that runs again after a
// crash puts the same password into the same subscriptions), or a new one. The id of the new secret is **named in the record first** (committed, and only if the record
// names none), and the secret is staged and activated under that id afterwards: a crash between the two leaves a record whose secret is not there, which reads as
// credential_missing and never as a second password, and no secret exists that no record names. Two writers at once: the one that names its id wins, the other reads the
// winner's secret and stages nothing. A secret that is named and does not open is an error, never a silent second password.
func (v *RoleVault) Ensure(ctx context.Context, p RoleParams) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	id, err := v.Link.Get(ctx, p.TransferID)
	if err != nil {
		return "", err
	}
	if id != "" {
		pw, err := v.open(id, p)
		if err == nil || !errors.Is(err, secretstore.ErrNotFound) {
			return pw, err
		}
		// The id is named and its secret is not there. When it was never activated (a crash between the reservation and the write), no password was ever returned
		// or used, so a new one is made under the same id. When it was (the files are gone: a restore, a lost key) the password may be in a role and in
		// subscriptions, and a second one would not match them: that stays credential_missing.
		if !v.neverActivated(ctx, id) {
			return "", err
		}
		return v.make(ctx, p, id, false)
	}
	newID, err := secretstore.NewID()
	if err != nil {
		return "", err
	}
	won, err := v.Link.Reserve(ctx, p.TransferID, newID)
	if err != nil {
		return "", err
	}
	if !won {
		winner, err := v.Link.Get(ctx, p.TransferID)
		if err != nil {
			return "", err
		}
		if winner == "" {
			return "", ClassifyCredential(ErrRoleSecretMissing)
		}
		return v.open(winner, p)
	}
	return v.make(ctx, p, newID, true)
}

// neverActivated says whether the record of the store has no active generation for the id (no record at all counts: nothing was ever written).
func (v *RoleVault) neverActivated(ctx context.Context, id string) bool {
	view, err := v.Store.Get(ctx, id)
	if errors.Is(err, credsvc.ErrNotFound) || errors.Is(err, credsvc.ErrDeleted) {
		return true
	}
	return err == nil && view.Record.ActiveGen == 0
}

// make stages and activates a new password under id and returns it. A failure takes away what was staged; when the id was reserved by this call it is given back too.
func (v *RoleVault) make(ctx context.Context, p RoleParams, id string, reservedNow bool) (string, error) {
	if !reservedNow {
		// The decision to remake was taken from a reading that may be old: another leader can have activated a password since. Looked at again right before the stage;
		// a password that is active is never replaced (the stage itself is conditional on the version of the record, which closes what is left inside one process).
		if view, err := v.Store.Get(ctx, id); err == nil && view.Record.ActiveGen > 0 {
			return "", ClassifyCredential(ErrRoleSecretMissing)
		}
	}
	pass, err := v.write(ctx, p, id)
	if err != nil {
		if reservedNow {
			v.drop(ctx, id)
			_ = v.Link.Set(context.WithoutCancel(ctx), p.TransferID, "")
		}
		return "", err
	}
	return pass, nil
}

// write stages and activates a new password under id and returns it.
func (v *RoleVault) write(ctx context.Context, p RoleParams, id string) (string, error) {
	pass, err := NewRolePassword()
	if err != nil {
		return "", err
	}
	b := p.Binding()
	ctx = context.WithValue(ctx, roleOwnerKey{}, roleOwnerState{transfer: p.TransferID, binding: &b})
	st, err := v.Store.Stage(ctx, credsvc.StageRequest{ID: id, Kind: secretstore.KindTransferRole, Owner: credsvc.OwnerRef{Kind: RoleOwnerKind, ID: strconv.FormatInt(p.TransferID, 10)},
		Binding: b, Fields: secretstore.Fields{secretstore.FieldPassword: secretstore.SecretString(pass)}, Actor: v.actor()})
	if err == nil {
		_, err = v.Store.Activate(ctx, v.actor(), id, st.Record.StagedGen)
	}
	if err != nil {
		return "", err
	}
	return pass, nil
}

func (v *RoleVault) drop(ctx context.Context, id string) {
	if id == "" {
		return
	}
	_, err := v.Store.Delete(context.WithoutCancel(ctx), v.actor(), id)
	if err != nil && !errors.Is(err, credsvc.ErrNotFound) && !errors.Is(err, credsvc.ErrDeleted) && v.Leak != nil {
		v.Leak(context.WithoutCancel(ctx), id)
	}
}

// Open returns the stored password for these parameters; ErrRoleSecretMissing when the record names none.
func (v *RoleVault) Open(ctx context.Context, p RoleParams) (string, error) {
	id, err := v.Link.Get(ctx, p.TransferID)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", ClassifyCredential(ErrRoleSecretMissing)
	}
	return v.open(id, p)
}

func (v *RoleVault) open(id string, p RoleParams) (string, error) {
	d, err := v.Local.Open(id, secretstore.KindTransferRole, p.Binding())
	if err != nil {
		return "", ClassifyCredential(err)
	}
	pw, ok := d.Fields[secretstore.FieldPassword]
	if !ok {
		return "", fmt.Errorf("%w", secretstore.ErrBadFields)
	}
	return pw.Reveal(), nil
}

// Remove deletes the secret of a transfer's role on every server and clears the record. A transfer that has none is not an error. The store refuses to delete a
// secret that a record still names, so the removal is made for the record that is about to be cleared.
func (v *RoleVault) Remove(ctx context.Context, transferID int64) error {
	id, err := v.Link.Get(ctx, transferID)
	if err != nil || id == "" {
		return err
	}
	dctx := context.WithValue(ctx, roleOwnerKey{}, roleOwnerState{transfer: transferID, deleting: true})
	if _, err := v.Store.Delete(dctx, v.actor(), id); err != nil && !errors.Is(err, credsvc.ErrNotFound) && !errors.Is(err, credsvc.ErrDeleted) {
		return err
	}
	// A rotation that was begun and never committed (the transfer ended first) has a reserved secret that no pass would ever use: it goes with the rest.
	if v.Rot != nil {
		if nid, _, err := v.Rot.Next(ctx, transferID); err == nil && nid != "" {
			if err := v.Rot.ClearNext(ctx, transferID, nid); err != nil {
				return err
			}
			if _, err := v.Store.Delete(dctx, v.actor(), nid); err != nil && !errors.Is(err, credsvc.ErrNotFound) && !errors.Is(err, credsvc.ErrDeleted) {
				if v.Pending != nil {
					_ = v.Pending.Mark(ctx, nid, secretstore.KindTransferRole)
				}
			} else if v.Pending != nil {
				_ = v.Pending.Clear(context.WithoutCancel(ctx), nid)
			}
		}
	}
	return v.Link.Set(ctx, transferID, "")
}

// The two reasons that a step cannot use a secret that it needs (design section 27): the secret is not there or cannot be opened on this server (no record, the key
// is lost or unreadable, the file is damaged, the store was restored), and the secret is there but is not for the place that the record now says. A transfer that meets
// either is paused with the state detail below and goes on when an administrator enters the login again (or the key is back); it never starts a step without the
// secret and never tries another one.
var (
	ErrCredentialMissing = errors.New("credential_missing")
	ErrCredentialBinding = errors.New("binding_mismatch")
)

// ClassifyCredential wraps an error of the credential store with the sentinel that names why a step cannot use the secret; an error that is not about the store is
// returned as it is. The original error stays in the chain.
func ClassifyCredential(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, secretstore.ErrBindingMismatch):
		return fmt.Errorf("%w: %w", ErrCredentialBinding, err)
	case errors.Is(err, ErrRoleSecretMissing), errors.Is(err, secretstore.ErrUnreadable), errors.Is(err, secretstore.ErrKeyLost), errors.Is(err, secretstore.ErrKeyUnavailable), errors.Is(err, secretstore.ErrNotFound):
		return fmt.Errorf("%w: %w", ErrCredentialMissing, err)
	}
	return err
}

// CredentialDetail is the state detail of a transfer that a step paused because of its secret: a fixed code, or empty when the error is not about a secret.
func CredentialDetail(err error) string {
	switch {
	case errors.Is(err, ErrCredentialBinding):
		return "binding_mismatch"
	case errors.Is(err, ErrCredentialMissing):
		return "credential_missing"
	}
	return ""
}
