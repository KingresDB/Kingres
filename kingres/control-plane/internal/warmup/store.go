// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// Store is the one document of the feature in the system database. Load never creates anything; Update is a read-modify-write that no other
// writer can interleave with.
type Store interface {
	// Load returns the stored document, found false when there is none.
	Load(ctx context.Context) (raw []byte, found bool, err error)
	// Update calls f with the stored document (nil when absent) and stores what f returns, under a lock.
	Update(ctx context.Context, f func(cur []byte) ([]byte, error)) error
}

// RunTx runs f in a transaction on the system database (the leader's service connection).
type RunTx func(ctx context.Context, f func(tx pgx.Tx) error) error

// PGStore is the Store of kingres_cp.cluster_setting.
type PGStore struct{ Run RunTx }

// lockKey is the advisory lock that serialises the writers of the document (a hash of its name; it is not used by anything else).
const lockKey = int64(0x7761726d75703230) // "warmup20"

// Load reads the document with a single primary-key read.
func (p PGStore) Load(ctx context.Context) ([]byte, bool, error) {
	var raw []byte
	found := false
	err := p.Run(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, SettingKey).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		found = err == nil
		return err
	})
	return raw, found, err
}

// Update stores what f returns.
func (p PGStore) Update(ctx context.Context, f func(cur []byte) ([]byte, error)) error {
	return p.Run(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, lockKey); err != nil {
			return err
		}
		var cur []byte
		err := tx.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, SettingKey).Scan(&cur)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		next, err := f(cur)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, SettingKey, next)
		return err
	})
}

// Reader reads the settings. It holds no copy: every call reads the system database (rule 1 of the design).
type Reader struct {
	Store Store
	// Now is the clock of the pause (the system clock when nil).
	Now func() time.Time
}

func (r *Reader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// State is the answer of a read about one part.
type State int

const (
	// On: the work goes on.
	On State = iota
	// Off: a read that succeeded says off. The work stops, the scheduler is reconciled, the alerts of the part are closed.
	Off
	// Unreadable: the system database could not be reached. Nothing new is started, but nothing is stopped or closed either.
	Unreadable
)

// Read returns the settings, Default() when none were ever written. An error is the third answer ("unreadable"), never "off".
func (r *Reader) Read(ctx context.Context) (Settings, error) {
	raw, found, err := r.Store.Load(ctx)
	if err != nil {
		return Default(), fmt.Errorf("warmup: reading the settings: %w", err)
	}
	if !found {
		return Default(), nil
	}
	return Parse(raw)
}

// Check reads the settings and answers for one part: On when the master switch and the switch of the part are on.
func (r *Reader) Check(ctx context.Context, part Part) (State, Settings, error) {
	s, err := r.Read(ctx)
	if err != nil {
		return Unreadable, s, err
	}
	if !s.PartEnabled(part) {
		return Off, s, nil
	}
	return On, s, nil
}

// Require is the first line of every handler of an operation that needs a part: nil when the part is on, 409 warmup_disabled (naming the
// switch that is off) when a read says off, 503 when the read failed. It reads before anything else is read or resolved.
func (r *Reader) Require(ctx context.Context, part Part) (Settings, error) {
	st, s, _ := r.Check(ctx, part)
	switch st {
	case On:
		return s, nil
	case Unreadable:
		return s, UnreadableProblem()
	}
	return s, Disabled(s, part)
}

// Disabled is the 409 of a switch that is off; the detail names the master switch or the part.
func Disabled(s Settings, part Part) *problem.Problem {
	if !s.Enabled {
		return problem.New(problem.WarmupDisabled, "Warm-up is switched off (the master switch \"enabled\"). An administrator switches it on in the settings.")
	}
	return problem.New(problem.WarmupDisabled, fmt.Sprintf("The part %q of Warm-up is switched off. An administrator switches it on in the settings.", string(part)))
}

// UnreadableProblem is the 503 of a read that failed: nothing was started or stopped. The cause is logged by the caller and never sent to the client.
func UnreadableProblem() *problem.Problem {
	return problem.New(problem.ServiceUnavailable, "The settings of Warm-up cannot be read now; nothing was started or stopped. Try again.").WithRetryAfter(5)
}

// Service writes the settings.
type Service struct {
	Reader *Reader
	// OnChange is called after a write that was stored (the scheduler's Reconcile); an error of it is not an error of the write.
	OnChange func(ctx context.Context, before, after Settings)
}

// Update applies a partial update. It returns the stored settings, the warnings, and a problem (400, 409 or 422) when the update is refused.
func (sv *Service) Update(ctx context.Context, patch []byte) (Settings, []Warning, error) {
	var out Settings
	var warns []Warning
	var before Settings
	err := sv.Reader.Store.Update(ctx, func(cur []byte) ([]byte, error) {
		c, err := Parse(cur)
		if err != nil {
			return nil, err
		}
		before = c
		next, w, perr := Apply(c, patch)
		if perr != nil {
			return nil, perr
		}
		out, warns = next, w
		return json.Marshal(next)
	})
	if err != nil {
		var pe *problem.Problem
		if errors.As(err, &pe) {
			return before, nil, pe
		}
		return before, nil, UnreadableProblem()
	}
	if sv.OnChange != nil {
		sv.OnChange(ctx, before, out)
	}
	return out, warns, nil
}

// PauseAll sets or ends the pause of all warming: minutes 0 ends it, otherwise the reads stop for that time (at most limits.maxPauseMinutes).
func (sv *Service) PauseAll(ctx context.Context, minutes int) (Settings, error) {
	var out, before Settings
	err := sv.Reader.Store.Update(ctx, func(cur []byte) ([]byte, error) {
		c, err := Parse(cur)
		if err != nil {
			return nil, err
		}
		before = c
		if minutes < 0 || minutes > c.Limits.MaxPauseMinutes {
			return nil, problem.Validation("The pause is out of range.", problem.FieldError{Field: "/minutes", Message: fmt.Sprintf("must be 0 to %d", c.Limits.MaxPauseMinutes), Code: "out_of_range"})
		}
		if minutes == 0 {
			c.PausedUntil = nil
		} else {
			t := sv.Reader.now().Add(time.Duration(minutes) * time.Minute).UTC()
			c.PausedUntil = &t
		}
		c.Generation++
		out = c
		return json.Marshal(c)
	})
	if err != nil {
		var pe *problem.Problem
		if errors.As(err, &pe) {
			return before, pe
		}
		return before, UnreadableProblem()
	}
	if sv.OnChange != nil {
		sv.OnChange(ctx, before, out)
	}
	return out, nil
}
