// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/gather"
)

// LocalIDBase is the first local id of an alert in the local store. The ids of the system database are far below it (an
// identity column that counts alerts), so one local id never names two alerts, and the cluster-wide id (gather.AlertID)
// keeps the 32 bits of it.
const LocalIDBase int64 = 1 << 31

// MaxLocalAlerts bounds the alerts the local store keeps; past it the oldest resolved alerts go first, then the oldest open ones.
const MaxLocalAlerts = 200

// LocalStore is the alert store of one server for the time its system database refuses writes (the home instance is a
// standby, ADR 0063 placeholder): a small file in the data directory of kingresd, written whole at every change. It holds
// the same alerts as kingres_cp.alert, and what it holds moves into that table when the table is writable again (Drain).
type LocalStore struct {
	path string
	log  *slog.Logger

	mu         sync.Mutex
	next       int64
	alerts     []localAlert
	dropWarned bool
	saveWarned bool
}

type localAlert struct {
	ID             int64      `json:"id"`
	Kind           string     `json:"kind"`
	Severity       string     `json:"severity"`
	Subject        string     `json:"subject"`
	Message        string     `json:"message"`
	RaisedAt       time.Time  `json:"raisedAt"`
	AcknowledgedAt *time.Time `json:"acknowledgedAt,omitempty"`
	AcknowledgedBy *string    `json:"acknowledgedBy,omitempty"`
	ClearedAt      *time.Time `json:"clearedAt,omitempty"`
}

type localFile struct {
	Next   int64        `json:"next"`
	Alerts []localAlert `json:"alerts"`
}

// OpenLocal opens the store in the file path (made on the first change). A file that cannot be read as a store is kept
// beside it as path.bad and the store starts empty, so a damaged file never stops the monitor.
func OpenLocal(path string, log *slog.Logger) (*LocalStore, error) {
	s := &LocalStore{path: path, log: log, next: LocalIDBase}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, err
	}
	var f localFile
	if json.Unmarshal(b, &f) != nil || !validLocal(f) {
		bad := path + ".bad-" + time.Now().UTC().Format("20060102T150405")
		if err := os.Rename(path, bad); err != nil {
			log.Warn("the damaged local alert store could not be set aside; it is replaced at the next change", "file", path, "error", err)
		} else {
			log.Warn("the local alert store could not be read and was set aside", "file", bad)
		}
		return s, nil
	}
	s.next, s.alerts = f.Next, f.Alerts
	return s, nil
}

// validLocal tells whether a file holds a store that can be used: every id is a local id, no id is twice, and the counter is past them all.
func validLocal(f localFile) bool {
	if f.Next < LocalIDBase || f.Next >= 1<<32 {
		return false
	}
	seen := map[int64]bool{}
	for _, a := range f.Alerts {
		if a.ID < LocalIDBase || a.ID >= f.Next || seen[a.ID] || a.Kind == "" || a.RaisedAt.IsZero() {
			return false
		}
		seen[a.ID] = true
	}
	return true
}

// Len is the number of alerts held (open and resolved).
func (s *LocalStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.alerts)
}

func (s *LocalStore) add(a localAlert) {
	a.ID = s.next
	s.next++
	s.alerts = append(s.alerts, a)
}

// save writes the file whole through a temporary file; a failure is logged once for each spell and the memory stays right.
// The caller holds the lock.
func (s *LocalStore) save() {
	b, err := json.Marshal(localFile{Next: s.next, Alerts: s.alerts})
	if err == nil {
		tmp := s.path + ".tmp"
		if err = writeSynced(tmp, b); err == nil {
			err = os.Rename(tmp, s.path)
		}
		if err != nil {
			_ = os.Remove(tmp)
		}
	}
	switch {
	case err != nil && !s.saveWarned:
		s.saveWarned = true
		s.log.Warn("the local alert store could not be written; its alerts are kept in memory until the process ends", "error", err)
	case err == nil:
		s.saveWarned = false
	}
}

// writeSynced writes the file and flushes it to the disk before it is renamed over the store, so that a crash leaves the old file or the new one.
func writeSynced(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// bound keeps at most MaxLocalAlerts: the oldest resolved alerts go first, then the oldest open ones. The caller holds the lock.
func (s *LocalStore) bound() {
	for len(s.alerts) > MaxLocalAlerts {
		drop := 0
		for i, a := range s.alerts {
			if a.ClearedAt != nil {
				drop = i
				break
			}
		}
		s.alerts = append(s.alerts[:drop], s.alerts[drop+1:]...)
		if !s.dropWarned {
			s.dropWarned = true
			s.log.Warn("the local alert store is full; the oldest alerts are dropped", "kept", MaxLocalAlerts)
		}
	}
	if len(s.alerts) <= MaxLocalAlerts/2 {
		s.dropWarned = false
	}
}

// Reconcile is ReconcileScope on the store: the same rules, the same results, kept in the file.
func (s *LocalStore) Reconcile(scope string, conds []Condition, evaluated map[string]bool, now time.Time) error {
	return s.reconcileSeeded(scope, conds, evaluated, now, nil)
}

// reconcileSeeded is Reconcile where seeds are the open alerts of the table for the scope: one of an evaluated kind that the store
// holds no open alert for is copied into the store first (with its raise time and acknowledgement), so that an alert that was open
// when the database became a standby goes on as the same alert, and is resolved in the store when its condition has gone.
func (s *LocalStore) reconcileSeeded(scope string, conds []Condition, evaluated map[string]bool, now time.Time, seeds []localAlert) error {
	for _, cd := range conds {
		if cd.Subject != scope && !strings.HasPrefix(cd.Subject, scope+"|") {
			return errors.New("monitor: the condition " + cd.Kind + " about " + cd.Subject + " is not about " + scope)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	active := map[string]map[string]bool{} // kind -> subjects with a condition
	changed := false
	for _, sd := range seeds {
		if !evaluated[sd.Kind] {
			continue
		}
		have := false
		for _, a := range s.alerts {
			if a.ClearedAt == nil && a.Kind == sd.Kind && a.Subject == sd.Subject {
				have = true
				break
			}
		}
		if !have {
			s.add(sd)
			changed = true
		}
	}
	for _, cd := range conds {
		if active[cd.Kind] == nil {
			active[cd.Kind] = map[string]bool{}
		}
		active[cd.Kind][cd.Subject] = true
		found := false
		for i := range s.alerts {
			if a := &s.alerts[i]; a.ClearedAt == nil && a.Kind == cd.Kind && a.Subject == cd.Subject {
				found = true
				if a.Severity != cd.Severity || a.Message != cd.Message {
					a.Severity, a.Message, changed = cd.Severity, cd.Message, true
				}
				break
			}
		}
		if !found {
			s.add(localAlert{Kind: cd.Kind, Severity: cd.Severity, Subject: cd.Subject, Message: cd.Message, RaisedAt: now})
			changed = true
		}
	}
	for i := range s.alerts {
		a := &s.alerts[i]
		if a.ClearedAt != nil || !evaluated[a.Kind] || (a.Subject != scope && !strings.HasPrefix(a.Subject, scope+"|")) || active[a.Kind][a.Subject] {
			continue
		}
		t := now
		a.ClearedAt = &t
		changed = true
	}
	s.bound()
	if changed {
		s.save()
	}
	return nil
}

// RecordOutage is the function of that name for the store.
func (s *LocalStore) RecordOutage(host string, since, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := now
	s.add(localAlert{Kind: "serverDown", Severity: "critical", Subject: "server:" + host,
		Message: "The PostgreSQL instance of server " + host + " was not running.", RaisedAt: since, ClearedAt: &t})
	s.bound()
	s.save()
}

func (a localAlert) api() api.Alert {
	return makeAlert(a.ID, a.Kind, a.Severity, a.Subject, a.Message, a.RaisedAt, a.AcknowledgedAt, a.AcknowledgedBy, a.ClearedAt)
}

// Alerts returns the alerts that match state and severity (as List does), newest first, that come after the position after
// (ListAfter), with their local ids.
func (s *LocalStore) Alerts(state, severity string, after *gather.AlertKey, limit, ordinal int) []api.Alert {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []api.Alert
	for _, a := range s.alerts {
		v := a.api()
		if (severity != "" && v.Severity != severity) || (state != "" && v.State != state) {
			continue
		}
		if after != nil && !after.Before(gather.AlertKey{Time: v.RaisedAt, ID: gather.AlertID(ordinal, v.ID)}) {
			continue
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].RaisedAt.Equal(out[j].RaisedAt) {
			return out[i].RaisedAt.After(out[j].RaisedAt)
		}
		return out[i].ID > out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// keyLists returns the kind and the stored subject of every alert the store holds, open or resolved, as two lists of one length.
func (s *LocalStore) keyLists() (kinds, subjects []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kinds, subjects = []string{}, []string{}
	for _, a := range s.alerts {
		kinds, subjects = append(kinds, a.Kind), append(subjects, a.Subject)
	}
	return kinds, subjects
}

// Acknowledge is the function of that name for the store.
func (s *LocalStore) Acknowledge(id int64, user string, now time.Time) (api.Alert, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.alerts {
		a := &s.alerts[i]
		if a.ID != id {
			continue
		}
		if a.ClearedAt != nil {
			return api.Alert{}, ErrResolved
		}
		if a.AcknowledgedAt == nil {
			t, u := now, user
			a.AcknowledgedAt, a.AcknowledgedBy = &t, &u
			s.save()
		}
		return a.api(), nil
	}
	return api.Alert{}, ErrNotFound
}

// Drain moves what the store holds into kingres_cp.alert, oldest first, in one transaction, and empties the store when it
// succeeds. A read-only refusal (the table is still not writable) leaves everything in place and is returned.
func (s *LocalStore) Drain(ctx context.Context, c *pgx.Conn) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.alerts) == 0 {
		return nil
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, a := range s.alerts {
		if a.ClearedAt != nil {
			// Once only: a crash between the commit and the emptying of the file makes the next drain run again.
			_, err = tx.Exec(ctx, `INSERT INTO kingres_cp.alert (severity, kind, subject, message, raised_at, cleared_at, acknowledged_at, acknowledged_by)
				SELECT $1, $2, $3, $4, $5::timestamptz, $6::timestamptz, $7, $8
				WHERE NOT EXISTS (SELECT 1 FROM kingres_cp.alert WHERE kind = $2 AND subject = $3 AND raised_at = $5::timestamptz AND cleared_at = $6::timestamptz)`, a.Severity, a.Kind, a.Subject, a.Message, a.RaisedAt, a.ClearedAt, a.AcknowledgedAt, a.AcknowledgedBy)
		} else {
			// An open alert joins the one that is open for the same kind and subject: the older raise time and an acknowledgement win.
			_, err = tx.Exec(ctx, `INSERT INTO kingres_cp.alert (severity, kind, subject, message, raised_at, acknowledged_at, acknowledged_by)
				VALUES ($1, $2, $3, $4, $5, $6, $7)
				ON CONFLICT (kind, subject) WHERE cleared_at IS NULL DO UPDATE SET severity = EXCLUDED.severity, message = EXCLUDED.message,
					raised_at = LEAST(kingres_cp.alert.raised_at, EXCLUDED.raised_at),
					acknowledged_at = COALESCE(kingres_cp.alert.acknowledged_at, EXCLUDED.acknowledged_at),
					acknowledged_by = COALESCE(kingres_cp.alert.acknowledged_by, EXCLUDED.acknowledged_by)`,
				a.Severity, a.Kind, a.Subject, a.Message, a.RaisedAt, a.AcknowledgedAt, a.AcknowledgedBy)
		}
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.alerts = nil
	s.dropWarned = false
	s.save()
	return nil
}

// defaultLocal is the store that Reconcile, ListAfter and Acknowledge use; kingresd sets it at start (SetLocal).
var defaultLocal atomic.Pointer[LocalStore]

// SetLocal sets the local store of this process (nil: none).
func SetLocal(s *LocalStore) { defaultLocal.Store(s) }

// ReconcileLocal is ReconcileScope that, when the database refuses the write (SQLSTATE 25006) and the scope is a
// server's, makes the same change in the local store l (when it is not nil). It tells whether the store took it.
func ReconcileLocal(ctx context.Context, c *pgx.Conn, l *LocalStore, scope string, conds []Condition, evaluated map[string]bool, now time.Time) (local bool, err error) {
	err = ReconcileScope(ctx, c, scope, conds, evaluated, now)
	if l != nil && IsReadOnly(err) && strings.HasPrefix(scope, "server:") {
		return true, l.reconcileSeeded(scope, conds, evaluated, now, openSeeds(ctx, c, scope))
	}
	return false, err
}

// RecordOutageLocal is RecordOutage with the same fallback.
func RecordOutageLocal(ctx context.Context, c *pgx.Conn, l *LocalStore, host string, since, now time.Time) (local bool, err error) {
	err = RecordOutage(ctx, c, host, since, now)
	if l != nil && IsReadOnly(err) {
		l.RecordOutage(host, since, now)
		return true, nil
	}
	return false, err
}

// openSeeds reads the open alerts of the scope from the table (a read works on a standby); a failed read gives none.
func openSeeds(ctx context.Context, c *pgx.Conn, scope string) []localAlert {
	rows, err := c.Query(ctx, `SELECT kind, severity, subject, message, raised_at, acknowledged_at, acknowledged_by FROM kingres_cp.alert
		WHERE cleared_at IS NULL AND (subject = $1 OR left(subject, length($1) + 1) = $1 || '|')`, scope)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []localAlert
	for rows.Next() {
		var a localAlert
		if rows.Scan(&a.Kind, &a.Severity, &a.Subject, &a.Message, &a.RaisedAt, &a.AcknowledgedAt, &a.AcknowledgedBy) == nil {
			out = append(out, a)
		}
	}
	return out
}
