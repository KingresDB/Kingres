// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// Gate answers the two questions that decide whether the switch liveTransfer.enabled may change.
type Gate interface {
	// SealedEverywhere reports whether every server of the cluster holds a passphrase file, so that a secret for another server is sealed
	// on every server and never written in clear (rule R4). A cluster without the shared credential store answers false.
	SealedEverywhere(ctx context.Context) (bool, error)
	// ActiveTransfers is the number of transfers in an active state.
	ActiveTransfers(ctx context.Context) (int, error)
}

// CheckSwitch decides a change of the switch. Switching on needs every server to seal (422 credential_seal_unavailable). Switching off
// is refused while a transfer is active (409 transfer_in_progress), so that off really means that nothing of the feature is left (rule R1).
// A value that cannot be read refuses the change: the switch is never moved on a guess.
func CheckSwitch(ctx context.Context, g Gate, on bool) error {
	if on {
		ok, err := g.SealedEverywhere(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return problem.New(problem.CredentialSealUnavailable,
				"Every server of the cluster needs a passphrase file before the live transfer is switched on: it stores the logins of other servers sealed under it.")
		}
		return nil
	}
	n, err := g.ActiveTransfers(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		return problem.New(problem.TransferInProgress,
			"A live transfer is active. Finish or abandon every transfer before the live transfer is switched off.")
	}
	return nil
}

// RecordsGate is a Gate whose count is read from the system database. The seal question is asked of the credential store, which
// this build does not have yet: until it exists the answer is false, so the feature cannot be switched on and holds nothing.
type RecordsGate struct {
	Records Records
	// Sealed answers the seal question; nil means that the shared credential store does not exist (false).
	Sealed func(ctx context.Context) (bool, error)
}

// SealedEverywhere implements Gate.
func (g RecordsGate) SealedEverywhere(ctx context.Context) (bool, error) {
	if g.Sealed == nil {
		return false, nil
	}
	return g.Sealed(ctx)
}

// ActiveTransfers implements Gate.
func (g RecordsGate) ActiveTransfers(ctx context.Context) (int, error) {
	return g.Records.ActiveCount(ctx)
}

// LockKey is the key of the transaction advisory lock that serialises the two decisions that must not interleave: switching the feature
// off (which needs no active transfer) and creating a transfer (which needs the feature on). Both take it as the first statement of the
// transaction in which they read the other's state and write their own, and it is released with the transaction. A creator of a transfer
// calls LockSwitch before it reads liveTransfer.enabled and inserts the record.
const LockKey int64 = 0x4b52_4c54_0001

// LockSwitch takes LockKey for the rest of the transaction.
func LockSwitch(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, LockKey)
	return err
}

// GuardSwitchOff runs inside the transaction that writes liveTransfer.enabled = false: it takes the lock, then counts the transfers in an
// active state, and refuses (409 transfer_in_progress) when there is one. A transfer that is being created holds the lock until it is
// committed, so it is either counted here or it waits for this transaction and finds the feature off.
func GuardSwitchOff(ctx context.Context, tx pgx.Tx) error {
	if err := LockSwitch(ctx, tx); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.live_transfer WHERE state <> ALL ($1)`, EndStates).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return problem.New(problem.TransferInProgress, "A live transfer is active. Finish or abandon every transfer before the live transfer is switched off.")
	}
	return nil
}
