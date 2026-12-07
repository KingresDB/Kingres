// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package task

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemStore is an in-memory Store with the same rules as the PostgreSQL one;
// the unit tests of the engine use it.
type MemStore struct {
	mu     sync.Mutex
	next   int64
	tasks  map[int64]*Task
	failOn func(op string) error // test hook
	// clock stands for the database's clock: every engine that shares the
	// store agrees on it, whatever its own clock says.
	clock func() time.Time
	// closures says which tasks have a database closure row (SetClosure): a paused closing task refuses a task of the layout set only while it has one.
	closures map[int64]bool
	// upgradeState and upgradeTarget stand for the row kingres_cp.cluster_upgrade_state (migration 0048): "none" or "mixed" with the target version.
	upgradeState, upgradeTarget string
}

// SetUpgradeState sets the state of the cluster that the exclusion of phase 19 reads (KX010 and KX011 of migration 0048): "none", or "mixed" with the target version.
func (m *MemStore) SetUpgradeState(state, target string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.upgradeState, m.upgradeTarget = state, target
}

// NewMemStore returns an empty store.
func NewMemStore() *MemStore { return &MemStore{tasks: map[int64]*Task{}, clock: time.Now} }

// NewMemStoreClock returns an empty store whose lease arithmetic uses clock
// (the stand-in for the database clock in tests).
func NewMemStoreClock(clock func() time.Time) *MemStore {
	return &MemStore{tasks: map[int64]*Task{}, clock: clock}
}

// FailOn installs a hook that can make an operation fail (tests).
func (m *MemStore) FailOn(f func(op string) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failOn = f
}

func (m *MemStore) hook(op string) error {
	if m.failOn != nil {
		return m.failOn(op)
	}
	return nil
}

func cp(t *Task) Task {
	c := *t
	c.Steps = append([]StepState(nil), t.Steps...)
	if t.Error != nil {
		e := *t.Error
		c.Error = &e
	}
	return c
}

// ActiveFor implements ActiveStore.
func (m *MemStore) ActiveFor(_ context.Context, kind, subjType, subjID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tasks {
		if t.Kind == kind && t.SubjectType == subjType && t.SubjectID == subjID && t.State.Active() {
			return true, nil
		}
	}
	return false, nil
}

// Create implements Store.
func (m *MemStore) Create(_ context.Context, t Task) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range m.tasks {
		if o.State.Active() && o.SubjectType == t.SubjectType && o.SubjectID == t.SubjectID {
			return Task{}, ErrSubjectBusy
		}
	}
	if x := m.excludedLocked(t.Kind); x != nil {
		return Task{}, x
	}
	if x := m.excludedP23Locked(t); x != nil {
		return Task{}, x
	}
	if x := m.backupExcludedLocked(t); x != nil {
		return Task{}, x
	}
	if x := m.upgradeExcludedLocked(t); x != nil {
		return Task{}, x
	}
	if x := m.adoptExcludedLocked(t); x != nil {
		return Task{}, x
	}
	m.next++
	t.ID = m.next
	m.tasks[t.ID] = &t
	return cp(&t), nil
}

// Get implements Store.
func (m *MemStore) Get(_ context.Context, id int64) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return Task{}, ErrNotFound
	}
	return cp(t), nil
}

func claimable(t *Task, now time.Time) bool {
	return t.State == Pending || (t.State == Running && !t.LeaseExpires.After(now))
}

func (m *MemStore) take(t *Task, holder string, now time.Time, lease time.Duration) *Task {
	t.State, t.Holder, t.LeaseExpires, t.UpdatedAt = Running, holder, now.Add(lease), now
	t.Epoch++
	c := cp(t)
	return &c
}

// Claim implements Store.
func (m *MemStore) Claim(_ context.Context, holder string, lease time.Duration) (*Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	if err := m.hook("claim"); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(m.tasks))
	for id := range m.tasks {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if t := m.tasks[id]; claimable(t, now) {
			return m.take(t, holder, now, lease), nil
		}
	}
	return nil, nil
}

// ClaimKinds implements KindClaimStore.
func (m *MemStore) ClaimKinds(_ context.Context, holder string, lease time.Duration, f KindFilter) (*Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	if err := m.hook("claim"); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(m.tasks))
	for id := range m.tasks {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if t := m.tasks[id]; claimable(t, now) && f.Matches(t.Kind) {
			return m.take(t, holder, now, lease), nil
		}
	}
	return nil, nil
}

// ClaimID implements Store.
func (m *MemStore) ClaimID(_ context.Context, id int64, holder string, lease time.Duration) (*Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	t, ok := m.tasks[id]
	if !ok {
		return nil, ErrNotFound
	}
	if !claimable(t, now) {
		return nil, nil
	}
	return m.take(t, holder, now, lease), nil
}

func (m *MemStore) held(id int64, l Lease) (*Task, error) {
	t, ok := m.tasks[id]
	if !ok {
		return nil, ErrNotFound
	}
	if t.Holder != l.Holder || t.Epoch != l.Epoch || t.State != Running {
		return nil, ErrLeaseLost
	}
	return t, nil
}

// Renew implements Store.
func (m *MemStore) Renew(_ context.Context, id int64, l Lease, lease time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.hook("renew"); err != nil {
		return err
	}
	t, err := m.held(id, l)
	if err != nil {
		return err
	}
	t.LeaseExpires = m.clock().Add(lease)
	return nil
}

// SetStep implements Store.
func (m *MemStore) SetStep(_ context.Context, id int64, l Lease, i int, state string, pct float64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.hook("setstep:" + state); err != nil {
		return false, err
	}
	t, err := m.held(id, l)
	if err != nil {
		return false, err
	}
	now := m.clock()
	if state == StepRunning && !t.LeaseExpires.After(now) {
		return false, ErrLeaseLost // see Store.SetStep
	}
	t.Steps[i].State, t.Percent, t.UpdatedAt = state, pct, now
	return t.CancelRequested, nil
}

// Finish implements Store.
func (m *MemStore) Finish(_ context.Context, id int64, l Lease, state State, e *Error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.held(id, l)
	if err != nil {
		return err
	}
	t.State, t.Error, t.UpdatedAt, t.Holder, t.LeaseExpires = state, e, m.clock(), "", time.Time{}
	if state == Done {
		t.Percent = 100
	}
	return nil
}

// RequestCancel implements Store.
func (m *MemStore) RequestCancel(_ context.Context, id int64, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return ErrNotFound
	}
	switch t.State {
	case Done, Failed:
		return ErrNotCancellable
	case Pending, Paused:
		t.State, t.UpdatedAt = Failed, now
		t.Error = &Error{Code: CodeCanceled, Message: "The task was canceled before it started."}
	default:
		t.CancelRequested = true
	}
	return nil
}

// RequestCancelIf implements CondCancelStore.
func (m *MemStore) RequestCancelIf(_ context.Context, id int64, now time.Time, seen State, fail *Error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return ErrNotFound
	}
	if t.State == Done || t.State == Failed || seen == Done || seen == Failed {
		return ErrNotCancellable
	}
	if t.State != seen {
		return ErrStateChanged
	}
	switch seen {
	case Pending, Paused:
		e := *fail
		t.State, t.UpdatedAt, t.Error = Failed, now, &e
	default:
		t.CancelRequested = true
	}
	return nil
}

// List implements Store.
func (m *MemStore) List(_ context.Context, limit int) ([]Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, cp(t))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Export returns copies of all tasks (for persistence).
func (m *MemStore) Export() []Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, cp(t))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Import replaces the content with tasks (for loading persisted state).
func (m *MemStore) Import(ts []Task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks, m.next = map[int64]*Task{}, 0
	for i := range ts {
		t := ts[i]
		m.tasks[t.ID] = &t
		if t.ID > m.next {
			m.next = t.ID
		}
	}
}

// SetMark implements MarkStore.
func (m *MemStore) SetMark(_ context.Context, id int64, l Lease, mark string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.held(id, l)
	if err != nil {
		return err
	}
	if t.CancelRequested {
		return ErrCancelRequested
	}
	t.Mark = mark
	return nil
}

// SetDetail implements DetailStore.
func (m *MemStore) SetDetail(_ context.Context, id int64, l Lease, detail string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.held(id, l)
	if err != nil {
		return err
	}
	t.Detail = detail
	return nil
}

// Pause implements PauseStore.
func (m *MemStore) Pause(_ context.Context, id int64, l Lease, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.held(id, l)
	if err != nil {
		return err
	}
	t.State, t.Detail, t.UpdatedAt, t.Holder, t.LeaseExpires = Paused, reason, m.clock(), "", time.Time{}
	return nil
}

// Resume implements PauseStore.
func (m *MemStore) Resume(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return ErrNotFound
	}
	if t.State != Paused {
		return ErrNotPaused
	}
	if x := m.upgradeExcludedLocked(*t); x != nil {
		return x
	}
	t.State, t.CancelRequested, t.UpdatedAt = Pending, false, m.clock()
	return nil
}

// serverOps are the kinds that exclude a rebalance (and are excluded by it), see migration 0009.
var serverOps = map[string]bool{"server.add": true, "server.remove": true, "server.leave": true, "server.failover": true, "replication.restorePreferredPrimaries": true}

// failoverClass are the kinds of which at most one is unfinished at any time (migration 0011, KX003).
var failoverClass = map[string]bool{"server.failover": true, "replication.restorePreferredPrimaries": true}

// databaseOps are the kinds that change which databases and tables have a catalog (migration 0016): a failover is
// excluded by them and excludes them.
var databaseOps = map[string]bool{"database.create": true, "database.drop": true, "table.distribute": true,
	// migration 0041: the tasks of the distributed schemas exclude a failover too
	"schema.distribute": true, "schema.move": true, "schema.undistribute": true}

// schemaMoves are the schema tasks that move a bucket (a schema is one bucket of a colocation group of its own; make local may
// move it first): a rebalance and they exclude each other (migration 0041, KX001 and KX002).
var schemaMoves = map[string]bool{"schema.move": true, "schema.undistribute": true}

// preloadOps are the tasks of the preload list. preloadExcluded are the kinds that a preload task is refused beside (KX008); preloadBlocks are the kinds that are refused
// beside a preload task (KX009). A failover and the restore of the preferred primaries are in the first set only: they are never refused for a preload task (migration 0046).
var preloadOps = map[string]bool{"preload.update": true, "preload.check": true}
var preloadExcluded = map[string]bool{"server.add": true, "server.remove": true, "server.leave": true, "server.failover": true, "replication.restorePreferredPrimaries": true,
	"config.restart": true, "config.apply": true}
var preloadBlocks = map[string]bool{"server.add": true, "server.remove": true, "server.leave": true, "config.restart": true, "config.apply": true}

// membershipOps change which servers hold shards: a schema task that moves a bucket and they exclude each other (migration 0041, KX006 and KX007).
var membershipOps = map[string]bool{"server.add": true, "server.remove": true, "server.leave": true}

// excludedLocked is the rule of the database trigger for a task of kind about to be created.
func (m *MemStore) excludedLocked(kind string) error {
	for _, o := range m.tasks {
		switch {
		case kind == "rebalance" && serverOps[o.Kind] && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		case serverOps[kind] && o.Kind == "rebalance" && (o.State == Pending || o.State == Running):
			return &ExcludedError{Kind: kind, Other: "rebalance"}
		case failoverClass[kind] && failoverClass[o.Kind] && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		// Migration 0016 (F3-04): a failover and a creation, a drop or a distribution exclude each other.
		case failoverClass[kind] && databaseOps[o.Kind] && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		case databaseOps[kind] && failoverClass[o.Kind] && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		// Migration 0041: a rebalance and a schema task that moves a bucket exclude each other.
		case kind == "rebalance" && schemaMoves[o.Kind] && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		case schemaMoves[kind] && o.Kind == "rebalance" && (o.State == Pending || o.State == Running):
			return &ExcludedError{Kind: kind, Other: "rebalance"}
		case schemaMoves[kind] && membershipOps[o.Kind] && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		case membershipOps[kind] && schemaMoves[o.Kind] && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		// Migration 0046: a preload task and a change of the servers or of the configuration exclude each other.
		case preloadOps[kind] && preloadExcluded[o.Kind] && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		case preloadBlocks[kind] && preloadOps[o.Kind] && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		// Migration 0045: a database import and a rebalance (a drain is one), or the addition or the removal of a server, exclude each other.
		case kind == "database.import" && o.Kind == "rebalance" && (o.State == Pending || o.State == Running):
			return &ExcludedError{Kind: kind, Other: o.Kind}
		case kind == "database.import" && (o.Kind == "server.add" || o.Kind == "server.remove" || o.Kind == "server.leave") && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		case (kind == "rebalance" || kind == "server.add" || kind == "server.remove" || kind == "server.leave") && o.Kind == "database.import" && o.State.Active():
			return &ExcludedError{Kind: kind, Other: o.Kind}
		}
	}
	return nil
}

// upgradeRefused are the kinds that migrations 0048 and 0052 refuse while the state of the cluster is mixed (and, besides them, every database.snapshot.* and table.snapshot.* kind).
var upgradeRefused = map[string]bool{"rebalance": true, "bucket.split": true, "schema.distribute": true, "schema.move": true, "schema.undistribute": true, "table.distribute": true,
	"table.undistribute": true, "table.alter": true, "table.partition": true, "table.setStorage": true, "partition.maintain": true, "database.approximateAggregates": true,
	"table.export": true, "table.import": true, "database.export": true, "database.import": true, "database.create": true, "server.add": true, "config.restart": true, "preload.update": true,
	"preload.check": true, "extension.install": true, "extension.update": true, "extension.remove": true, "ledger.upgrade": true,
	"database.clone": true, "database.reopen": true, "backup.restore.table": true, "backup.restore.database": true, "backup.verify": true, "backup.enable": true}

// upgradeExcludedLocked is the rule of the trigger of migration 0048 for a task that is created or resumed: while the state is mixed, a task of a kind of upgradeRefused is
// refused (KX010), and a cluster.upgrade whose input names another version than the target is refused (KX011). The detail is the target version, as in the database.
func (m *MemStore) upgradeExcludedLocked(t Task) error {
	if m.upgradeState != "mixed" {
		return nil
	}
	if t.Kind == "cluster.upgrade" || t.Kind == "cluster.upgrade.image" {
		var in struct {
			Version string `json:"version"`
		}
		_ = json.Unmarshal(t.Input, &in)
		if in.Version != m.upgradeTarget {
			return &ExcludedError{Kind: t.Kind, Other: m.upgradeTarget}
		}
		return nil
	}
	if upgradeRefused[t.Kind] || strings.HasPrefix(t.Kind, "database.snapshot.") || strings.HasPrefix(t.Kind, "table.snapshot.") {
		return &ExcludedError{Kind: t.Kind, Other: m.upgradeTarget}
	}
	return nil
}

// ResumeIf implements CondResumeStore.
func (m *MemStore) ResumeIf(_ context.Context, id int64, pausedAt time.Time, detail string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return ErrNotFound
	}
	if t.State != Paused || !t.UpdatedAt.Equal(pausedAt) || t.Detail != detail {
		return ErrNotPaused
	}
	if x := m.upgradeExcludedLocked(*t); x != nil {
		return x
	}
	t.State, t.CancelRequested, t.UpdatedAt = Pending, false, m.clock()
	return nil
}

// SetPausedDetailIf implements CondResumeStore.
func (m *MemStore) SetPausedDetailIf(_ context.Context, id int64, pausedAt time.Time, detail, newDetail string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return ErrNotFound
	}
	if t.State != Paused || !t.UpdatedAt.Equal(pausedAt) || t.Detail != detail {
		return ErrNotPaused
	}
	t.Detail = newDetail
	return nil
}
