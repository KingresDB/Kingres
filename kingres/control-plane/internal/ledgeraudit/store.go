// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package ledgeraudit is the scheduled audit of the publication of the ledger (design ledger-phase7.md, 4.7 point 1, 6.7 job
// "ledger.publication.audit", 9.7; phase 18 task 1). On the manager leader it re-reads, on a schedule and in passes of bounded work, every log of the
// publication (its tiles and entry bundles, its stored checkpoints and their signatures) and compares it with the database's own chain (every block
// of every shard group, from block 0), and it raises an alert when the publication was altered, is behind the database, or could not be read.
//
// The state of an audit (the settings, the cycle of each database, the progress and the finding of each log) is in kingres_cp (migration 0070), so a
// new leader continues the cycle that the old one left, and an alert is derived from the rows: it survives a restart and a leader change. Every write
// is made under the term of the leader (scheduler.Term.Guard); a deposed leader writes nothing.
package ledgeraudit

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
)

// Findings of a log.
const (
	FindingNone       = ""
	FindingAltered    = "altered"
	FindingBehind     = "behind"
	FindingUnreadable = "unreadable"
)

// Setting is the setting of the audit.
type Setting struct {
	Enabled  bool
	Interval time.Duration
	// RunRequestedAt is when an operator asked for a run now (nil: never).
	RunRequestedAt *time.Time
}

// DefaultInterval is the interval of a new installation (design 6.7: 24 hours).
const DefaultInterval = 24 * time.Hour

// Cycle is the state of the cycle of one database.
type Cycle struct {
	Database   string
	Cycle      int64
	StartedAt  *time.Time
	FinishedAt *time.Time
	Source     string
	LastResult string
	LastReport int64
}

// Running tells whether a cycle was started and has not finished.
func (c Cycle) Running() bool { return c.StartedAt != nil && c.FinishedAt == nil }

// LogState is the progress and the finding of the audit of one log.
type LogState struct {
	LogID    int64
	Database string
	Origin   string
	Kind     string
	Group    *int32
	// Cycle is the cycle whose progress the row holds; a row of an older cycle is not yet audited in the current one.
	Cycle      int64
	StageADone bool
	NextHeight int64
	Compared   int64
	Done       bool
	Finding    string
	Detail     string
	// Document is the JSON of the api.LedgerPublicationLogCheck built so far.
	Document         []byte
	UnreadableCycles int
	CheckedAt        *time.Time
	// AuditSize and AuditRoot name the checkpoint that stage A audits in this cycle, AuditPos is how many of its leaves are audited and AuditFrontier the
	// frontier of those leaves (ledgerlog.AuditResume).
	AuditSize     int64
	AuditRoot     []byte
	AuditPos      int64
	AuditFrontier []byte
	// HighSize and HighRoot are the largest checkpoint of the log that an audit verified. They are never lowered; only an acknowledgement resets them.
	HighSize int64
	HighRoot []byte
	// AlteredDetail is the first altered finding that nobody has acknowledged (empty: none). It keeps the critical alert whatever a later audit finds.
	AlteredDetail string
	AlteredAt     *time.Time
}

// Store keeps the state of the audit. Every write names the term and begins with its guard.
type Store interface {
	Setting(ctx context.Context) (Setting, error)
	// UpdateSetting changes the given members and returns the setting.
	UpdateSetting(ctx context.Context, term scheduler.Term, enabled *bool, interval *time.Duration) (Setting, error)
	// RequestRun records that a run is wanted at now.
	RequestRun(ctx context.Context, term scheduler.Term, now time.Time) error
	// ClearRequest clears the request of a run that is not newer than at (the cycles it asked for have started).
	ClearRequest(ctx context.Context, term scheduler.Term, at time.Time) error
	Cycles(ctx context.Context) ([]Cycle, error)
	// StartCycle starts the next cycle of a database.
	StartCycle(ctx context.Context, term scheduler.Term, db, source string, now time.Time) (Cycle, error)
	// FinishCycle ends the cycle with its result and the report that was stored.
	FinishCycle(ctx context.Context, term scheduler.Term, db string, cycle int64, now time.Time, result string, report int64) error
	// LogStates lists the states of the logs of one database ("" for all), ordered by log id.
	LogStates(ctx context.Context, db string) ([]LogState, error)
	SaveLog(ctx context.Context, term scheduler.Term, s LogState) error
	// Acknowledge clears the unacknowledged altered findings of the logs of a database and resets their high-water marks (the current publication becomes the
	// baseline). It returns how many logs had one; ErrNotFound when none had.
	Acknowledge(ctx context.Context, term scheduler.Term, db string) (int, error)
	// DeleteLogs removes the states of logs that no longer exist.
	DeleteLogs(ctx context.Context, term scheduler.Term, ids []int64) error
}

// ErrNotFound: no such state.
var ErrNotFound = errors.New("ledgeraudit: not found")

// Mem is a Store in memory (tests). A term is not checked.
type Mem struct {
	mu     sync.Mutex
	set    Setting
	cycles map[string]Cycle
	logs   map[int64]LogState
	// Fail, when set, is returned by every write (a deposed term).
	Fail error
}

// NewMem returns a store with the default setting.
func NewMem() *Mem {
	return &Mem{set: Setting{Enabled: true, Interval: DefaultInterval}, cycles: map[string]Cycle{}, logs: map[int64]LogState{}}
}

// Setting implements Store.
func (m *Mem) Setting(context.Context) (Setting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.set, nil
}

// UpdateSetting implements Store.
func (m *Mem) UpdateSetting(_ context.Context, _ scheduler.Term, enabled *bool, interval *time.Duration) (Setting, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.set, m.Fail
	}
	if enabled != nil {
		m.set.Enabled = *enabled
	}
	if interval != nil {
		m.set.Interval = *interval
	}
	return m.set, nil
}

// RequestRun implements Store.
func (m *Mem) RequestRun(_ context.Context, _ scheduler.Term, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	t := now
	m.set.RunRequestedAt = &t
	return nil
}

// Cycles implements Store.
func (m *Mem) Cycles(context.Context) ([]Cycle, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Cycle
	for _, c := range m.cycles {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Database < out[j].Database })
	return out, nil
}

// StartCycle implements Store.
func (m *Mem) StartCycle(_ context.Context, _ scheduler.Term, db, source string, now time.Time) (Cycle, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return Cycle{}, m.Fail
	}
	c := m.cycles[db]
	c.Database, c.Cycle, c.Source = db, c.Cycle+1, source
	t := now
	c.StartedAt, c.FinishedAt = &t, nil
	m.cycles[db] = c
	return c, nil
}

// FinishCycle implements Store.
func (m *Mem) FinishCycle(_ context.Context, _ scheduler.Term, db string, cycle int64, now time.Time, result string, report int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	c := m.cycles[db]
	if c.Cycle != cycle {
		return ErrNotFound
	}
	t := now
	c.FinishedAt, c.LastResult, c.LastReport = &t, result, report
	m.cycles[db] = c
	return nil
}

// LogStates implements Store.
func (m *Mem) LogStates(_ context.Context, db string) ([]LogState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []LogState
	for _, s := range m.logs {
		if db == "" || s.Database == db {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LogID < out[j].LogID })
	return out, nil
}

// SaveLog implements Store.
func (m *Mem) SaveLog(_ context.Context, _ scheduler.Term, s LogState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	m.logs[s.LogID] = s
	return nil
}

// Acknowledge implements Store.
func (m *Mem) Acknowledge(_ context.Context, _ scheduler.Term, db string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return 0, m.Fail
	}
	n := 0
	for id, s := range m.logs {
		if s.Database != db || s.AlteredDetail == "" {
			continue
		}
		s.AlteredDetail, s.AlteredAt, s.HighSize, s.HighRoot = "", nil, 0, nil
		m.logs[id] = s
		n++
	}
	if n == 0 {
		return 0, ErrNotFound
	}
	return n, nil
}

// DeleteLogs implements Store.
func (m *Mem) DeleteLogs(_ context.Context, _ scheduler.Term, ids []int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	for _, id := range ids {
		delete(m.logs, id)
	}
	return nil
}

// ClearRequest implements Store.
func (m *Mem) ClearRequest(_ context.Context, _ scheduler.Term, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	if m.set.RunRequestedAt != nil && !m.set.RunRequestedAt.After(at) {
		m.set.RunRequestedAt = nil
	}
	return nil
}
