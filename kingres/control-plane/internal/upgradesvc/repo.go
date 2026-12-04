// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ReleaseRec is a row of kingres_cp.upgrade_release.
type ReleaseRec struct {
	Version     string
	Source      string
	PublishedAt *time.Time
	Notes       string
	Stored      bool
	Verified    bool
	SignedBy    string
}

// KeyRec is a row of kingres_cp.upgrade_key.
type KeyRec struct {
	Fingerprint string
	KeyString   string
	Endorsed    bool
	State       string // pending, trusted, retired
	AddedBy     string
}

// Errors of the repository.
var (
	ErrKeyExists   = errors.New("the key is known already")
	ErrNoKey       = errors.New("no such key")
	ErrStateMixed  = errors.New("the cluster is mixed after an upgrade to another version")
	ErrNoSuchState = errors.New("the state is not none or mixed")
)

// Repo is the part of the system database that the service uses (migration 0048).
type Repo interface {
	// State returns "none" or "mixed" and the target of a mixed state.
	State(ctx context.Context) (state, target string, err error)
	// SetMixed makes the state mixed for target; the same target again is a no-op, another target is ErrStateMixed.
	SetMixed(ctx context.Context, target string) error
	// ClearState makes the state none.
	ClearState(ctx context.Context) error
	// RequestPause records that an administrator asked for a pause at the next step boundary; PausePending reads it; ClearPause forgets it.
	RequestPause(ctx context.Context) error
	PausePending(ctx context.Context) (bool, error)
	ClearPause(ctx context.Context) error
	// MarkStartAudited records that the audit event of the start of the run (the task) was written, and returns true only the first time for that task.
	MarkStartAudited(ctx context.Context, taskID int64) (bool, error)
	// RoutingRecord returns the values of the routing settings that the upgrade found and switched off (name -> old value), empty when none is recorded.
	// RecordRouting records the names that are not recorded yet, each once: a name that has a record keeps it (first writer wins, so a second run after a cancel never reads the
	// 'off' it set itself as the old value), and a setting that a later release adds to the list is recorded beside the others. It returns whether it recorded any.
	// itself as the old value). ClearRoutingRecord removes the record.
	RoutingRecord(ctx context.Context) (map[string]string, error)
	RecordRouting(ctx context.Context, old map[string]string) (bool, error)
	ClearRoutingRecord(ctx context.Context) error
	Settings(ctx context.Context) (Settings, *time.Time, string, error)
	PutSettings(ctx context.Context, s Settings) error
	MarkChecked(ctx context.Context, at time.Time, etag string) error
	PutRelease(ctx context.Context, r ReleaseRec) error
	Releases(ctx context.Context) ([]ReleaseRec, error)
	Keys(ctx context.Context) ([]KeyRec, error)
	PutKey(ctx context.Context, k KeyRec) error
	SetKeyState(ctx context.Context, fingerprint, state string) error
}

// ---- memory

// MemRepo is a Repo in memory, for tests.
type MemRepo struct {
	mu       sync.Mutex
	state    string
	target   string
	settings Settings
	checked  *time.Time
	pause    bool
	audited  int64
	etag     string
	releases map[string]ReleaseRec
	keys     map[string]KeyRec
	routing  map[string]string
}

// NewMemRepo returns an empty repository: the state none, the default settings.
func NewMemRepo() *MemRepo {
	return &MemRepo{state: "none", settings: DefaultSettings(), releases: map[string]ReleaseRec{}, keys: map[string]KeyRec{}}
}

func (m *MemRepo) State(context.Context) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state, m.target, nil
}

func (m *MemRepo) SetMixed(_ context.Context, target string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state == "mixed" && m.target != target {
		return ErrStateMixed
	}
	m.state, m.target = "mixed", target
	return nil
}

func (m *MemRepo) ClearState(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state, m.target = "none", ""
	return nil
}

func (m *MemRepo) RoutingRecord(context.Context) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for k, v := range m.routing {
		out[k] = v
	}
	return out, nil
}

func (m *MemRepo) RecordRouting(_ context.Context, old map[string]string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.routing == nil {
		m.routing = map[string]string{}
	}
	any := false
	for k, v := range old {
		if _, there := m.routing[k]; !there {
			m.routing[k] = v
			any = true
		}
	}
	return any, nil
}

func (m *MemRepo) ClearRoutingRecord(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.routing = nil
	return nil
}

func (m *MemRepo) MarkStartAudited(_ context.Context, id int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.audited == id {
		return false, nil
	}
	m.audited = id
	return true, nil
}

func (m *MemRepo) RequestPause(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pause = true
	return nil
}
func (m *MemRepo) PausePending(context.Context) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pause, nil
}
func (m *MemRepo) ClearPause(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pause = false
	return nil
}

func (m *MemRepo) Settings(context.Context) (Settings, *time.Time, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings, m.checked, m.etag, nil
}

func (m *MemRepo) PutSettings(_ context.Context, s Settings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settings = s
	return nil
}

func (m *MemRepo) MarkChecked(_ context.Context, at time.Time, etag string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.checked, m.etag = &at, etag
	return nil
}

func (m *MemRepo) PutRelease(_ context.Context, r ReleaseRec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releases[r.Version] = r
	return nil
}

func (m *MemRepo) Releases(context.Context) ([]ReleaseRec, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ReleaseRec
	for _, r := range m.releases {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return versionLess(out[j].Version, out[i].Version) })
	return out, nil
}

func (m *MemRepo) Keys(context.Context) ([]KeyRec, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []KeyRec
	for _, k := range m.keys {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Fingerprint < out[j].Fingerprint })
	return out, nil
}

func (m *MemRepo) PutKey(_ context.Context, k KeyRec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.keys[k.Fingerprint]; ok {
		return ErrKeyExists
	}
	m.keys[k.Fingerprint] = k
	return nil
}

func (m *MemRepo) SetKeyState(_ context.Context, fp, state string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[fp]
	if !ok {
		return ErrNoKey
	}
	k.State = state
	m.keys[fp] = k
	return nil
}

// ---- PostgreSQL

// DB is the connection to the system database that PGRepo needs (the one of task.PGStore).
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PGRepo is a Repo on kingres_cp of the system database.
type PGRepo struct{ DB DB }

func (p PGRepo) State(ctx context.Context) (string, string, error) {
	var st string
	var target *string
	if err := p.DB.QueryRow(ctx, `SELECT state, target FROM kingres_cp.cluster_upgrade_state`).Scan(&st, &target); err != nil {
		return "", "", err
	}
	if target == nil {
		return st, "", nil
	}
	return st, *target, nil
}

func (p PGRepo) SetMixed(ctx context.Context, target string) error {
	// The statement takes the lock of the operations first, as the trigger of the exclusion does, so that a task that is created at the same moment either sees the state mixed or is
	// already in the table when the state is read (nothing slips between the two).
	tag, err := p.DB.Exec(ctx, `WITH l AS (SELECT kingres_cp.lock_operations())
		UPDATE kingres_cp.cluster_upgrade_state s SET state = 'mixed', target = $1, started_at = COALESCE(s.started_at, now()), updated_at = now()
		FROM l WHERE s.state = 'none' OR s.target = $1`, target)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrStateMixed
	}
	return nil
}

func (p PGRepo) ClearState(ctx context.Context) error {
	_, err := p.DB.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET state = 'none', target = NULL, started_at = NULL, updated_at = now()`)
	return err
}

func (p PGRepo) MarkStartAudited(ctx context.Context, id int64) (bool, error) {
	tag, err := p.DB.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET start_audited_task = $1 WHERE start_audited_task IS DISTINCT FROM $1`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (p PGRepo) RequestPause(ctx context.Context) error {
	_, err := p.DB.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET pause_requested = true`)
	return err
}

func (p PGRepo) PausePending(ctx context.Context) (bool, error) {
	var b bool
	err := p.DB.QueryRow(ctx, `SELECT pause_requested FROM kingres_cp.cluster_upgrade_state`).Scan(&b)
	return b, err
}

func (p PGRepo) ClearPause(ctx context.Context) error {
	_, err := p.DB.Exec(ctx, `UPDATE kingres_cp.cluster_upgrade_state SET pause_requested = false`)
	return err
}

func (p PGRepo) RoutingRecord(ctx context.Context) (map[string]string, error) {
	rows, err := p.DB.Query(ctx, `SELECT name, old_value FROM kingres_cp.upgrade_routing_record`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// RecordRouting records the names that have no record: one statement under the lock of the operations, so two writers cannot both record a name.
func (p PGRepo) RecordRouting(ctx context.Context, old map[string]string) (bool, error) {
	if len(old) == 0 {
		return false, nil
	}
	names, values := make([]string, 0, len(old)), make([]string, 0, len(old))
	for k, v := range old {
		names, values = append(names, k), append(values, v)
	}
	tag, err := p.DB.Exec(ctx, `WITH l AS (SELECT kingres_cp.lock_operations())
		INSERT INTO kingres_cp.upgrade_routing_record (name, old_value)
		SELECT n, v FROM unnest($1::text[], $2::text[]) AS t(n, v), l
		ON CONFLICT (name) DO NOTHING`, names, values)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (p PGRepo) ClearRoutingRecord(ctx context.Context) error {
	_, err := p.DB.Exec(ctx, `DELETE FROM kingres_cp.upgrade_routing_record`)
	return err
}

func (p PGRepo) Settings(ctx context.Context) (Settings, *time.Time, string, error) {
	var s Settings
	var checked *time.Time
	var etag *string
	err := p.DB.QueryRow(ctx, `SELECT check_enabled, check_interval_seconds, fetch_enabled, checked_at, etag FROM kingres_cp.upgrade_setting`).
		Scan(&s.CheckEnabled, &s.CheckIntervalSeconds, &s.FetchEnabled, &checked, &etag)
	if err != nil {
		return Settings{}, nil, "", err
	}
	e := ""
	if etag != nil {
		e = *etag
	}
	return s, checked, e, nil
}

func (p PGRepo) PutSettings(ctx context.Context, s Settings) error {
	_, err := p.DB.Exec(ctx, `UPDATE kingres_cp.upgrade_setting SET check_enabled = $1, check_interval_seconds = $2, fetch_enabled = $3`, s.CheckEnabled, s.CheckIntervalSeconds, s.FetchEnabled)
	return err
}

func (p PGRepo) MarkChecked(ctx context.Context, at time.Time, etag string) error {
	_, err := p.DB.Exec(ctx, `UPDATE kingres_cp.upgrade_setting SET checked_at = $1, etag = NULLIF($2, '')`, at, etag)
	return err
}

func (p PGRepo) PutRelease(ctx context.Context, r ReleaseRec) error {
	_, err := p.DB.Exec(ctx, `INSERT INTO kingres_cp.upgrade_release (version, source, published_at, notes, stored, verified, signed_by)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''))
		ON CONFLICT (version) DO UPDATE SET source = EXCLUDED.source, published_at = EXCLUDED.published_at, notes = EXCLUDED.notes, stored = EXCLUDED.stored,
			verified = EXCLUDED.verified, signed_by = EXCLUDED.signed_by`, r.Version, r.Source, r.PublishedAt, r.Notes, r.Stored, r.Verified, r.SignedBy)
	return err
}

func (p PGRepo) Releases(ctx context.Context) ([]ReleaseRec, error) {
	rows, err := p.DB.Query(ctx, `SELECT version, source, published_at, notes, stored, verified, COALESCE(signed_by, '') FROM kingres_cp.upgrade_release`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReleaseRec
	for rows.Next() {
		var r ReleaseRec
		if err := rows.Scan(&r.Version, &r.Source, &r.PublishedAt, &r.Notes, &r.Stored, &r.Verified, &r.SignedBy); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return versionLess(out[j].Version, out[i].Version) })
	return out, rows.Err()
}

func (p PGRepo) Keys(ctx context.Context) ([]KeyRec, error) {
	rows, err := p.DB.Query(ctx, `SELECT fingerprint, key_string, endorsed, state, added_by FROM kingres_cp.upgrade_key ORDER BY fingerprint`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeyRec
	for rows.Next() {
		var k KeyRec
		if err := rows.Scan(&k.Fingerprint, &k.KeyString, &k.Endorsed, &k.State, &k.AddedBy); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (p PGRepo) PutKey(ctx context.Context, k KeyRec) error {
	tag, err := p.DB.Exec(ctx, `INSERT INTO kingres_cp.upgrade_key (fingerprint, key_string, endorsed, state, added_by) VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
		k.Fingerprint, k.KeyString, k.Endorsed, k.State, k.AddedBy)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrKeyExists
	}
	return nil
}

func (p PGRepo) SetKeyState(ctx context.Context, fp, state string) error {
	tag, err := p.DB.Exec(ctx, `UPDATE kingres_cp.upgrade_key SET state = $2 WHERE fingerprint = $1`, fp, state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNoKey
	}
	return nil
}

// versionLess orders three-number versions.
func versionLess(a, b string) bool {
	pa, pb := nums(a), nums(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

func nums(v string) [3]int {
	var out [3]int
	n, i := 0, 0
	for _, c := range v + "." {
		if c == '.' {
			if i < 3 {
				out[i] = n
			}
			i++
			n = 0
			continue
		}
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		}
	}
	return out
}
