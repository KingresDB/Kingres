// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package ledgerreport stores the results of the checks of a ledger verification ("anchors") and of the scheduled audit of the publication
// (kingres_cp.ledger_check_report, migration 0070) and reads them for the REST operations. A report holds what a check compared and found, never a
// secret and never a row of a user database; it is written once and never changed.
package ledgerreport

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// ErrNotFound: no such report.
var ErrNotFound = errors.New("ledgerreport: not found")

// Filter selects reports of a database, newest first.
type Filter struct {
	Database string
	// Kind is "" for both kinds.
	Kind string
	// TaskID is 0 for every report.
	TaskID int64
	// Before is the id below which reports are listed (0: from the newest).
	Before int64
	Limit  int
}

// Store keeps the reports.
type Store interface {
	// Put stores a report and returns it with its id. term is the zero Term for a write that is not made under the term of the leader (the task of
	// a verification runs on the leader, which guards its write when it holds a term).
	Put(ctx context.Context, term scheduler.Term, r api.LedgerCheckReport) (api.LedgerCheckReport, error)
	Get(ctx context.Context, database string, id int64) (api.LedgerCheckReport, error)
	List(ctx context.Context, f Filter) ([]api.LedgerCheckReport, error)
	// Prune keeps the newest keep reports of each kind of a database and deletes the others (under the term when it is not zero).
	Prune(ctx context.Context, term scheduler.Term, database string, keep int) error
}

// SysFunc runs f with a service connection to the system database.
type SysFunc func(ctx context.Context, f func(c *pgx.Conn) error) error

// PG is the Store in kingres_cp.
type PG struct{ Sys SysFunc }

const cols = `id, database_name, kind, source, task_id, result, summary, document, started_at, finished_at`

func scan(row pgx.Row) (api.LedgerCheckReport, error) {
	var r api.LedgerCheckReport
	var doc []byte
	if err := row.Scan(&r.ID, &r.DatabaseName, &r.Kind, &r.Source, &r.TaskID, &r.Result, &r.Summary, &doc, &r.StartedAt, &r.FinishedAt); err != nil {
		return r, err
	}
	r.StartedAt, r.FinishedAt = r.StartedAt.UTC(), r.FinishedAt.UTC()
	return r, setDocument(&r, doc)
}

func setDocument(r *api.LedgerCheckReport, doc []byte) error {
	switch r.Kind {
	case api.CheckKindAnchors:
		var d api.LedgerAnchorsCheck
		if err := json.Unmarshal(doc, &d); err != nil {
			return err
		}
		r.Anchors = &d
	case api.CheckKindPublication:
		var d api.LedgerPublicationCheck
		if err := json.Unmarshal(doc, &d); err != nil {
			return err
		}
		r.Publication = &d
	}
	return nil
}

func documentOf(r api.LedgerCheckReport) ([]byte, error) {
	switch {
	case r.Kind == api.CheckKindAnchors && r.Anchors != nil:
		return json.Marshal(r.Anchors)
	case r.Kind == api.CheckKindPublication && r.Publication != nil:
		return json.Marshal(r.Publication)
	}
	return nil, errors.New("ledgerreport: the report has no document of its kind")
}

// Put implements Store.
func (s PG) Put(ctx context.Context, term scheduler.Term, r api.LedgerCheckReport) (api.LedgerCheckReport, error) {
	doc, err := documentOf(r)
	if err != nil {
		return r, err
	}
	err = s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if term != 0 {
			if err := term.Guard(ctx, tx); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO kingres_cp.ledger_check_report (database_name, kind, source, task_id, result, summary, document, started_at, finished_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
			r.DatabaseName, r.Kind, r.Source, r.TaskID, r.Result, r.Summary, doc, r.StartedAt, r.FinishedAt).Scan(&r.ID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	return r, err
}

// Get implements Store.
func (s PG) Get(ctx context.Context, database string, id int64) (api.LedgerCheckReport, error) {
	var out api.LedgerCheckReport
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		out, err = scan(c.QueryRow(ctx, `SELECT `+cols+` FROM kingres_cp.ledger_check_report WHERE id = $1 AND database_name = $2`, id, database))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	return out, err
}

// List implements Store.
func (s PG) List(ctx context.Context, f Filter) ([]api.LedgerCheckReport, error) {
	var out []api.LedgerCheckReport
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		rows, err := c.Query(ctx, `SELECT `+cols+` FROM kingres_cp.ledger_check_report
			WHERE database_name = $1 AND ($2 = '' OR kind = $2) AND ($3 = 0 OR task_id = $3) AND ($4 = 0 OR id < $4)
			ORDER BY id DESC LIMIT $5`, f.Database, f.Kind, f.TaskID, f.Before, f.Limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scan(rows)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// Mem is a Store in memory (tests).
type Mem struct {
	mu   sync.Mutex
	rows []api.LedgerCheckReport
	next int64
}

// Put implements Store.
func (m *Mem) Put(_ context.Context, _ scheduler.Term, r api.LedgerCheckReport) (api.LedgerCheckReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	r.ID = m.next
	if r.StartedAt.IsZero() {
		r.StartedAt = time.Now().UTC()
	}
	m.rows = append(m.rows, r)
	return r, nil
}

// Get implements Store.
func (m *Mem) Get(_ context.Context, database string, id int64) (api.LedgerCheckReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.ID == id && r.DatabaseName == database {
			return r, nil
		}
	}
	return api.LedgerCheckReport{}, ErrNotFound
}

// List implements Store.
func (m *Mem) List(_ context.Context, f Filter) ([]api.LedgerCheckReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []api.LedgerCheckReport
	for i := len(m.rows) - 1; i >= 0; i-- {
		r := m.rows[i]
		switch {
		case r.DatabaseName != f.Database, f.Kind != "" && r.Kind != f.Kind, f.TaskID != 0 && (r.TaskID == nil || *r.TaskID != f.TaskID), f.Before != 0 && r.ID >= f.Before:
			continue
		}
		out = append(out, r)
		if f.Limit > 0 && len(out) >= f.Limit {
			break
		}
	}
	return out, nil
}

// Prune implements Store.
func (s PG) Prune(ctx context.Context, term scheduler.Term, database string, keep int) error {
	return s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if term != 0 {
			if err := term.Guard(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM kingres_cp.ledger_check_report WHERE database_name = $1 AND id IN (
			SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY kind ORDER BY id DESC) AS n FROM kingres_cp.ledger_check_report WHERE database_name = $1) x WHERE n > $2)`, database, keep); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

// Prune implements Store.
func (m *Mem) Prune(_ context.Context, _ scheduler.Term, database string, keep int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]int{}
	var kept []api.LedgerCheckReport
	for i := len(m.rows) - 1; i >= 0; i-- {
		r := m.rows[i]
		if r.DatabaseName == database {
			seen[r.Kind]++
			if seen[r.Kind] > keep {
				continue
			}
		}
		kept = append([]api.LedgerCheckReport{r}, kept...)
	}
	m.rows = kept
	return nil
}
