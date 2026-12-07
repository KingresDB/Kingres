// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// ErrNotFound: no proof is stored for the log.
var ErrNotFound = errors.New("ledgernotary: not found")

// Proof is the newest registration proof of an aggregate log.
type Proof struct {
	LogID    int64
	Size     int64
	Height   int64
	Data     []byte
	StoredAt time.Time
}

// Store keeps whether the leader submits and the newest proof of each aggregate log. Every write names the term of the leader and begins with the
// term guard of the scheduler, so a deposed leader writes nothing.
type Store interface {
	Enabled(ctx context.Context) (bool, error)
	SetEnabled(ctx context.Context, term scheduler.Term, on bool) error
	// PutProof stores the proof of a log. A proof for a smaller size than the stored one is not stored (nil: it is not an error, the newer one stays).
	PutProof(ctx context.Context, term scheduler.Term, p Proof) error
	Proof(ctx context.Context, logID int64) (Proof, error)
}

// MemStore is a Store in memory (tests; the term it accepts is the one given to NewMemStore).
type MemStore struct {
	mu sync.Mutex
	// Now replaces time.Now for the time a proof is stored (tests).
	Now     func() time.Time
	term    scheduler.Term
	enabled bool
	proofs  map[int64]Proof
}

// NewMemStore returns a MemStore that accepts writes of the term.
func NewMemStore(term scheduler.Term) *MemStore {
	return &MemStore{term: term, proofs: map[int64]Proof{}}
}

func (m *MemStore) Enabled(context.Context) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled, nil
}

func (m *MemStore) SetEnabled(_ context.Context, term scheduler.Term, on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if term != m.term {
		return scheduler.ErrDeposed
	}
	m.enabled = on
	return nil
}

func (m *MemStore) PutProof(_ context.Context, term scheduler.Term, p Proof) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if term != m.term {
		return scheduler.ErrDeposed
	}
	if old, ok := m.proofs[p.LogID]; ok && old.Size > p.Size {
		return nil
	}
	p.Data = append([]byte(nil), p.Data...)
	p.StoredAt = time.Now().UTC()
	if m.Now != nil {
		p.StoredAt = m.Now().UTC()
	}
	m.proofs[p.LogID] = p
	return nil
}

func (m *MemStore) Proof(_ context.Context, logID int64) (Proof, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.proofs[logID]
	if !ok {
		return Proof{}, ErrNotFound
	}
	return p, nil
}

// SysFunc runs f with a service connection to the system database (the leader's).
type SysFunc func(ctx context.Context, f func(c *pgx.Conn) error) error

// PGStore is the Store in kingres_cp (migration 0057).
type PGStore struct{ Sys SysFunc }

func (s PGStore) write(ctx context.Context, term scheduler.Term, f func(tx pgx.Tx) error) error {
	return s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := term.Guard(ctx, tx); err != nil {
			return err
		}
		if err := f(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

// Enabled implements Store.
func (s PGStore) Enabled(ctx context.Context) (bool, error) {
	var on bool
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		return c.QueryRow(ctx, `SELECT notary_enabled FROM kingres_cp.ledger_cluster`).Scan(&on)
	})
	return on, err
}

// SetEnabled implements Store.
func (s PGStore) SetEnabled(ctx context.Context, term scheduler.Term, on bool) error {
	return s.write(ctx, term, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE kingres_cp.ledger_cluster SET notary_enabled = $1`, on)
		return err
	})
}

// PutProof implements Store.
func (s PGStore) PutProof(ctx context.Context, term scheduler.Term, p Proof) error {
	return s.write(ctx, term, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kingres_cp.ledger_notary_proof (log_id, size, height, proof) VALUES ($1, $2, $3, $4)
			ON CONFLICT (log_id) DO UPDATE SET size = EXCLUDED.size, height = EXCLUDED.height, proof = EXCLUDED.proof, stored_at = now()
			WHERE EXCLUDED.size >= kingres_cp.ledger_notary_proof.size`, p.LogID, p.Size, p.Height, p.Data)
		return err
	})
}

// Proof implements Store.
func (s PGStore) Proof(ctx context.Context, logID int64) (Proof, error) {
	var p Proof
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		return c.QueryRow(ctx, `SELECT log_id, size, height, proof, stored_at FROM kingres_cp.ledger_notary_proof WHERE log_id = $1`, logID).
			Scan(&p.LogID, &p.Size, &p.Height, &p.Data, &p.StoredAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Proof{}, ErrNotFound
	}
	p.StoredAt = p.StoredAt.UTC()
	return p, err
}

// SourceOf is the proof source of the publication over a store: the stored proof of a log when it is for exactly the size of the checkpoint that is
// served (a proof of another size is of another checkpoint and is not served with this one).
func SourceOf(st Store) func(ctx context.Context, logID, size int64) ([]byte, bool, error) {
	return func(ctx context.Context, logID, size int64) ([]byte, bool, error) {
		p, err := st.Proof(ctx, logID)
		if errors.Is(err, ErrNotFound) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if p.Size != size {
			return nil, false, nil
		}
		return p.Data, true, nil
	}
}
