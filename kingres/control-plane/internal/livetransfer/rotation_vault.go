// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The secret side of a rotation (design section 27.12, R2): the password of the next generation is a new secret under a new binding. Its id is on the pending list
// first and is named in progress.rotationSecretId of the record before it is written; Commit points role_secret_id at it and sets progress.roleGen in one write, and
// only then deletes the old secret. The sweep and the store's references count rotationSecretId as a name, so a rotation that waits is never swept.

// RotationLink is the part of the record that a rotation needs (the keys rotationSecretId, rotationGen, roleGen and rotatedAfterCopy of live_transfer.progress).
type RotationLink interface {
	// Next returns the id and generation of the secret of a rotation that was begun, empty and 0 for none.
	Next(ctx context.Context, transferID int64) (id string, gen int, err error)
	// ReserveNext names the id for generation gen only when no rotation is named, and says whether it did.
	ReserveNext(ctx context.Context, transferID int64, id string, gen int) (bool, error)
	// ClearNext takes a reservation back.
	ClearNext(ctx context.Context, transferID int64, id string) error
	// Generation is the generation of the role that the record holds now (1 until the first rotation).
	Generation(ctx context.Context, transferID int64) (int, error)
	// Promote makes the secret the transfer's (role_secret_id) and gen the current generation, and removes the reservation, in one write; false when the
	// reservation is not the one that was asked for, or when the record is not at generation gen-1 any more (a rotation that was begun by a run that another run
	// has overtaken must not make a second secret of the same generation).
	Promote(ctx context.Context, transferID int64, id string, gen int) (bool, error)
}

// RotationPending is the pending list (SecretPending).
type RotationPending interface {
	Mark(ctx context.Context, id string, kind secretstore.Kind) error
	Clear(ctx context.Context, ids ...string) error
}

// Rotation is the Rotator of one transfer over a vault.
type Rotation struct {
	Vault  *RoleVault
	Params func(gen int) RoleParams // the parameters of the role of a generation (role, hosts, TLS mode, root digest)
	ID     int64
}

var _ Rotator = Rotation{}

// Begin implements Rotator.
func (r Rotation) Begin(ctx context.Context, gen int) (string, error) {
	return r.Vault.BeginRotation(ctx, r.Params(gen), gen)
}

// Commit implements Rotator.
func (r Rotation) Commit(ctx context.Context, gen int) error {
	return r.Vault.CommitRotation(ctx, r.Params(gen), gen)
}

// BeginRotation returns the password of the role of generation gen: the stored one when this rotation was begun before (it opens for these parameters), or a new one.
func (v *RoleVault) BeginRotation(ctx context.Context, p RoleParams, gen int) (string, error) {
	if v.Rot == nil || v.Pending == nil {
		return "", errors.New("livetransfer: this vault cannot rotate")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	// A run that was opened before another run rotated the transfer holds a generation that is not the next one any more: it makes no second password.
	if cur, err := v.Rot.Generation(ctx, p.TransferID); err != nil {
		return "", err
	} else if gen != cur+1 {
		return "", ErrRotationStale
	}
	id, g, err := v.Rot.Next(ctx, p.TransferID)
	if err != nil {
		return "", err
	}
	if id != "" {
		if g != gen {
			return "", errors.New("livetransfer: another rotation is in progress")
		}
		pw, err := v.open(id, p)
		if err == nil || !errors.Is(err, secretstore.ErrNotFound) {
			return pw, err
		}
		if !v.neverActivated(ctx, id) {
			return "", ClassifyCredential(err)
		}
		return v.write(ctx, p, id)
	}
	newID, err := secretstore.NewID()
	if err != nil {
		return "", err
	}
	// On the list first, then named in the record, then written: a crash anywhere leaves an id that the sweep finds or a record that names a secret that is not there.
	if err := v.Pending.Mark(ctx, newID, secretstore.KindTransferRole); err != nil {
		return "", err
	}
	won, err := v.Rot.ReserveNext(ctx, p.TransferID, newID, gen)
	if err != nil {
		return "", err
	}
	if !won {
		id, g, err := v.Rot.Next(ctx, p.TransferID)
		if err != nil || id == "" || g != gen {
			return "", errors.Join(err, ClassifyCredential(ErrRoleSecretMissing))
		}
		return v.open(id, p)
	}
	pw, err := v.write(ctx, p, newID)
	if err != nil {
		_ = v.Rot.ClearNext(context.WithoutCancel(ctx), p.TransferID, newID)
		v.drop(ctx, newID)
		return "", err
	}
	return pw, nil
}

// CommitRotation makes the generation the current one and removes the old secret. A second call after it was done is not an error.
func (v *RoleVault) CommitRotation(ctx context.Context, p RoleParams, gen int) error {
	if v.Rot == nil || v.Pending == nil {
		return errors.New("livetransfer: this vault cannot rotate")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	id, g, err := v.Rot.Next(ctx, p.TransferID)
	if err != nil {
		return err
	}
	if id == "" {
		cur, err := v.Link.Get(ctx, p.TransferID)
		if err != nil {
			return err
		}
		if cur != "" {
			if _, err := v.open(cur, p); err == nil {
				return nil // done already: the record names the secret of this generation
			}
		}
		return ClassifyCredential(ErrRoleSecretMissing)
	}
	if g != gen {
		return errors.New("livetransfer: another rotation is in progress")
	}
	old, err := v.Link.Get(ctx, p.TransferID)
	if err != nil {
		return err
	}
	if old != "" {
		if err := v.Pending.Mark(ctx, old, secretstore.KindTransferRole); err != nil {
			return err
		}
	}
	ok, err := v.Rot.Promote(ctx, p.TransferID, id, gen)
	if err != nil {
		return err
	}
	if !ok {
		// Another run switched the record first: the reservation of this one is released and its secret removed, so that no later rotation is refused for it (review N7).
		bg := context.WithoutCancel(ctx)
		_ = v.Rot.ClearNext(bg, p.TransferID, id)
		v.drop(bg, id)
		return ErrRotationStale
	}
	if old != "" && old != id {
		dctx := context.WithValue(ctx, roleOwnerKey{}, roleOwnerState{transfer: p.TransferID, deleting: true})
		if _, err := v.Store.Delete(dctx, v.actor(), old); err == nil || errors.Is(err, credsvc.ErrNotFound) || errors.Is(err, credsvc.ErrDeleted) {
			_ = v.Pending.Clear(context.WithoutCancel(ctx), old)
		} // else it stays on the list and the sweep removes it: no record names it any more
	}
	return nil
}

// RecordsRotationLink is RotationLink over progress of the record.
type RecordsRotationLink struct{ Records Records }

var _ RotationLink = RecordsRotationLink{}

// Next implements RotationLink.
func (l RecordsRotationLink) Next(ctx context.Context, id int64) (string, int, error) {
	var sid *string
	var gen *int
	err := l.Records.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT progress ->> 'rotationSecretId', (progress ->> 'rotationGen')::int FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&sid, &gen)
	})
	if sid == nil || gen == nil {
		return "", 0, err
	}
	return *sid, *gen, err
}

// ReserveNext implements RotationLink.
func (l RecordsRotationLink) ReserveNext(ctx context.Context, id int64, sid string, gen int) (bool, error) {
	var won bool
	err := l.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET
				progress = coalesce(progress, '{}'::jsonb) || jsonb_build_object('rotationSecretId', $2::text, 'rotationGen', $3::int), updated_at = now()
			WHERE transfer_id = $1 AND NOT (coalesce(progress, '{}'::jsonb) ? 'rotationSecretId')`, id, sid, gen)
		won = err == nil && tag.RowsAffected() == 1
		return err
	})
	return won, err
}

// ClearNext implements RotationLink.
func (l RecordsRotationLink) ClearNext(ctx context.Context, id int64, sid string) error {
	return l.Records.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = progress - 'rotationSecretId' - 'rotationGen', updated_at = now()
			WHERE transfer_id = $1 AND progress ->> 'rotationSecretId' = $2`, id, sid)
		return err
	})
}

// Promote implements RotationLink.
func (l RecordsRotationLink) Promote(ctx context.Context, id int64, sid string, gen int) (bool, error) {
	var done bool
	err := l.Records.Run(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET role_secret_id = $2,
				progress = (progress - 'rotationSecretId' - 'rotationGen') || jsonb_build_object('roleGen', $3::int), updated_at = now()
			WHERE transfer_id = $1 AND progress ->> 'rotationSecretId' = $2 AND (progress ->> 'rotationGen')::int = $3
			  AND coalesce((progress ->> 'roleGen')::int, 1) = $3 - 1`, id, sid, gen)
		done = err == nil && tag.RowsAffected() == 1
		return err
	})
	return done, err
}

// RotationState is what the factory and the trigger read of the record.
type RotationState struct {
	RoleGen          int
	RotatedAfterCopy bool
	State            string
}

// ReadRotationState reads the generation of the role and whether the rotation after the copy was done.
func ReadRotationState(ctx context.Context, r Records, id int64) (RotationState, error) {
	var s RotationState
	var gen *int
	var done *bool
	err := r.Run(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT state, (progress ->> 'roleGen')::int, (progress ->> 'rotatedAfterCopy')::boolean FROM kingres_cp.live_transfer WHERE transfer_id = $1`, id).Scan(&s.State, &gen, &done)
	})
	s.RoleGen = 1
	if gen != nil && *gen > 1 {
		s.RoleGen = *gen
	}
	s.RotatedAfterCopy = done != nil && *done
	return s, err
}

// MarkRotatedAfterCopy records that the rotation that follows the copy phase was done, and only when the role generation of the record is still gen, the generation the
// pass that marks has seen or made. The keeper runs without the lock of a rotation by hand (rotMu), and a hand rotation that answers ErrOldRoleStays clears the mark;
// a keeper pass that began before that must not write the mark over the clear. The generation is in the same row, so the check holds across a change of leader. A
// record that moved on is left unmarked and the next pass looks at it again.
func MarkRotatedAfterCopy(ctx context.Context, r Records, id int64, gen int) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = coalesce(progress, '{}'::jsonb) || '{"rotatedAfterCopy": true}'::jsonb, updated_at = now()
			WHERE transfer_id = $1 AND coalesce((progress ->> 'roleGen')::int, 1) = $2`, id, gen)
		return err
	})
}

// ClearRotatedAfterCopy takes the mark back: a rotation by hand that left an older role on a group (ErrOldRoleStays) puts the transfer into the pass that drops the
// older roles on every keeper pass (RotateFinishedCopies drops them while the transfer is at a higher generation and not marked, and marks it when none is left).
func ClearRotatedAfterCopy(ctx context.Context, r Records, id int64) error {
	return r.Run(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.live_transfer SET progress = coalesce(progress, '{}'::jsonb) || '{"rotatedAfterCopy": false}'::jsonb, updated_at = now() WHERE transfer_id = $1`, id)
		return err
	})
}

// RotationRecords is the record side of the automatic rotation.
type RotationRecords interface {
	State(ctx context.Context, transferID int64) (RotationState, error)
	// MarkRotated marks the transfer only when its role generation is still gen (compare-and-set); a record that moved on is left to the pass that moved it.
	MarkRotated(ctx context.Context, transferID int64, gen int) error
}

// RecordsRotation is RotationRecords over the system database.
type RecordsRotation struct{ Records Records }

// State implements RotationRecords.
func (r RecordsRotation) State(ctx context.Context, id int64) (RotationState, error) {
	return ReadRotationState(ctx, r.Records, id)
}

// MarkRotated implements RotationRecords.
func (r RecordsRotation) MarkRotated(ctx context.Context, id int64, gen int) error {
	return MarkRotatedAfterCopy(ctx, r.Records, id, gen)
}

// Generation implements RotationLink.
func (l RecordsRotationLink) Generation(ctx context.Context, id int64) (int, error) {
	st, err := ReadRotationState(ctx, l.Records, id)
	return st.RoleGen, err
}
