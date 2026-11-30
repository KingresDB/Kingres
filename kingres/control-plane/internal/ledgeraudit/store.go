// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package ledgeraudit is the scheduled audit of the publication of the ledger (design ledger-phase7.md, 4.7 point 1, 6.7 job
// "ledger.publication.audit", 9.7; phase 18 task 1). On the manager leader it re-reads, on a schedule and in passes of bounded work, every log of the
// publication (its tiles and entry bundles, its stored checkpoints and their signatures) and compares it with the database's own chain (every block
// of every shard group, from block 0), and it raises an alert when the publication was altered, is behind the database, or could not be read.
//
// The state of an audit (the settings, the cycle of each database, the progress and the finding of each log) is in kingres_cp (migration 0047), so a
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
	// AuditSigned says that a signature that counts was verified on the checkpoint under audit; the mark is raised only then.
	AuditSigned bool
	// AckEpoch is raised by every acknowledgement of the log. A pass writes the finding and the mark only while the epoch is the one it read.
	AckEpoch int64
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
	// SaveLog writes the progress and the result of a pass: not the finding (AlteredDetail), the mark (HighSize, HighRoot) or the epoch, which only
	// RaiseAltered, RaiseHigh and Acknowledge write, so that a pass that began before an acknowledgement cannot undo it.
	SaveLog(ctx context.Context, term scheduler.Term, s LogState) error
	// RaiseAltered records the first unacknowledged altered finding of a log, and RaiseHigh raises its mark; both only while the epoch of the log is epoch.
	// They return false when the epoch changed (an acknowledgement came after the pass read the state) or, for the finding, when one is recorded already.
	RaiseAltered(ctx context.Context, term scheduler.Term, logID, epoch int64, detail string, at time.Time) (bool, error)
	RaiseHigh(ctx context.Context, term scheduler.Term, logID, epoch, size int64, root []byte) (bool, error)
	// Acknowledge clears the unacknowledged altered findings of the logs of a database (of the chain log of one shard group when group is not nil), resets
	// their marks, raises their epochs and records who, when, why, the finding and the old mark. It returns the records; ErrNotFound when no log had a finding.
	Acknowledge(ctx context.Context, term scheduler.Term, db string, group *int32, by, reason string, at time.Time) ([]AckRecord, error)
	// Acks lists the newest acknowledgements first.
	Acks(ctx context.Context, limit int) ([]AckRecord, error)
	// UnreportedAcks lists the acknowledgements that have no report yet, and LinkAcks gives them the report that was written for them.
	UnreportedAcks(ctx context.Context) ([]AckRecord, error)
	LinkAcks(ctx context.Context, term scheduler.Term, ids []int64, report int64) error
	// Check says whether the tables have the form that this version expects (a development database that applied an earlier form of migration 0047 does not).
	Check(ctx context.Context) error
	DeleteLogs(ctx context.Context, term scheduler.Term, ids []int64) error
}

// ErrNotFound: no such state.
var ErrNotFound = errors.New("ledgeraudit: not found")

// Mem is a Store in memory (tests). A term is not checked.
type Mem struct {
	mu      sync.Mutex
	set     Setting
	cycles  map[string]Cycle
	logs    map[int64]LogState
	acks    []AckRecord
	nextAck int64
	// CheckErr is what Check returns (tests).
	CheckErr error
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

// AckRecord is one acknowledgement of one log: who, when, why, the finding that was accepted and the mark that was reset.
type AckRecord struct {
	ID          int64
	Database    string
	LogID       int64
	Origin      string
	Group       *int32
	At          time.Time
	By          string
	Reason      string
	Finding     string
	OldHighSize int64
	OldHighRoot []byte
	ReportID    int64
}

// SaveLog implements Store.
func (m *Mem) SaveLog(_ context.Context, _ scheduler.Term, s LogState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	if old, ok := m.logs[s.LogID]; ok {
		s.AlteredDetail, s.AlteredAt, s.HighSize, s.HighRoot, s.AckEpoch = old.AlteredDetail, old.AlteredAt, old.HighSize, old.HighRoot, old.AckEpoch
	} else {
		s.AlteredDetail, s.AlteredAt, s.HighSize, s.HighRoot, s.AckEpoch = "", nil, 0, nil, 0
	}
	m.logs[s.LogID] = s
	return nil
}

// RaiseAltered implements Store.
func (m *Mem) RaiseAltered(_ context.Context, _ scheduler.Term, logID, epoch int64, detail string, at time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return false, m.Fail
	}
	s, ok := m.logs[logID]
	if !ok || s.AckEpoch != epoch || s.AlteredDetail != "" {
		return false, nil
	}
	s.AlteredDetail, s.AlteredAt = detail, &at
	m.logs[logID] = s
	return true, nil
}

// RaiseHigh implements Store.
func (m *Mem) RaiseHigh(_ context.Context, _ scheduler.Term, logID, epoch, size int64, root []byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return false, m.Fail
	}
	s, ok := m.logs[logID]
	if !ok || s.AckEpoch != epoch || s.HighSize > size {
		return false, nil
	}
	s.HighSize, s.HighRoot = size, append([]byte(nil), root...)
	m.logs[logID] = s
	return true, nil
}

// Acknowledge implements Store.
func (m *Mem) Acknowledge(_ context.Context, _ scheduler.Term, db string, group *int32, by, reason string, at time.Time) ([]AckRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return nil, m.Fail
	}
	var ids []int64
	for id, s := range m.logs {
		if s.Database == db && s.AlteredDetail != "" && (group == nil || (s.Group != nil && *s.Group == *group)) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var out []AckRecord
	for _, id := range ids {
		s := m.logs[id]
		m.nextAck++
		a := AckRecord{ID: m.nextAck, Database: db, LogID: id, Origin: s.Origin, Group: s.Group, At: at, By: by, Reason: reason, Finding: s.AlteredDetail, OldHighSize: s.HighSize, OldHighRoot: s.HighRoot}
		s.AlteredDetail, s.AlteredAt, s.HighSize, s.HighRoot, s.AckEpoch = "", nil, 0, nil, s.AckEpoch+1
		m.logs[id] = s
		m.acks = append(m.acks, a)
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}

// Acks implements Store.
func (m *Mem) Acks(_ context.Context, limit int) ([]AckRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []AckRecord
	for i := len(m.acks) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.acks[i])
	}
	return out, nil
}

// UnreportedAcks implements Store.
func (m *Mem) UnreportedAcks(context.Context) ([]AckRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []AckRecord
	for _, a := range m.acks {
		if a.ReportID == 0 {
			out = append(out, a)
		}
	}
	return out, nil
}

// LinkAcks implements Store.
func (m *Mem) LinkAcks(_ context.Context, _ scheduler.Term, ids []int64, report int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return m.Fail
	}
	for i := range m.acks {
		for _, id := range ids {
			if m.acks[i].ID == id {
				m.acks[i].ReportID = report
			}
		}
	}
	return nil
}

// Check implements Store.
func (m *Mem) Check(context.Context) error { return m.CheckErr }
