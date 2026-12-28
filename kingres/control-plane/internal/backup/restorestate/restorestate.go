// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package restorestate is what a restore keeps outside the system database, because the restore may replace that database (design 13.3): the journal, which is the
// state of the task, and the marker, which says on every server that a restore is under way and for which scope. Both are small JSON files below the data directory of
// kingresd, written whole with a rename, holding no secret.
//
// The marker is read where a decision is made, locally and at that moment: the automatic failover loop, the start of an instance, the engine's gate. A server that was
// down when the marker was written reads it when it starts.
package restorestate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// The scopes of a marker.
const (
	// ScopeCluster holds every group: a cluster restore, and the restore of the map group (whose loss takes the system database with it).
	ScopeCluster = "cluster"
	// ScopeGroup holds the failover of one group only.
	ScopeGroup = "group"
)

// Marker is <data-dir>/restore/active.json.
type Marker struct {
	RestoreID int64  `json:"restoreId"`
	Scope     string `json:"scope"`
	// GroupID is the group of a group scope.
	GroupID int       `json:"groupId,omitempty"`
	Since   time.Time `json:"since"`
}

// Holds says whether the marker holds back the decisions about a group: a cluster scope holds every group, a group scope its own.
func (m Marker) Holds(group int) bool {
	return m.Scope == ScopeCluster || (m.Scope == ScopeGroup && m.GroupID == group)
}

// Executor is the server that makes the calls of the restore under way on this server: the one that the journal names, while the marker of the same restore is here; ""
// otherwise. With clusterOnly only a restore of the cluster counts. While such a restore has instances stopped, a server that cannot read its catalog accepts its calls from
// that server without knowing the leader.
func Executor(dataDir string, clusterOnly bool) string {
	m, ok, err := ReadMarker(dataDir)
	if err != nil || !ok || clusterOnly && m.Scope != ScopeCluster {
		return ""
	}
	j, ok, err := ReadJournal(dataDir)
	if err != nil || !ok || j.RestoreID != m.RestoreID {
		return ""
	}
	return j.Executor
}

// Validate checks the fields.
func (m Marker) Validate() error {
	switch m.Scope {
	case ScopeCluster:
	case ScopeGroup:
		if m.GroupID < 0 {
			return errors.New("restore marker: the group is negative")
		}
	default:
		return fmt.Errorf("restore marker: the scope %q is not cluster or group", m.Scope)
	}
	if m.RestoreID <= 0 {
		return errors.New("restore marker: no restore id")
	}
	return nil
}

func dir(dataDir string) string { return filepath.Join(dataDir, "restore") }

// MarkerPath is where the marker lies.
func MarkerPath(dataDir string) string { return filepath.Join(dir(dataDir), "active.json") }

// JournalPath is where the journal lies.
func JournalPath(dataDir string) string { return filepath.Join(dir(dataDir), "journal.json") }

func writeFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tf, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tf.Name()) }()
	if _, err := tf.Write(b); err != nil {
		_ = tf.Close()
		return err
	}
	if err := tf.Sync(); err != nil {
		_ = tf.Close()
		return err
	}
	if err := tf.Close(); err != nil {
		return err
	}
	return os.Rename(tf.Name(), path)
}

// WriteMarker writes the marker. A marker of another restore is not overwritten: one restore of any kind at a time (ErrOtherRestore); the same restore writes it again
// (the step is repeatable).
func WriteMarker(dataDir string, m Marker) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if cur, ok, err := ReadMarker(dataDir); err != nil {
		return err
	} else if ok && cur.RestoreID != m.RestoreID {
		return fmt.Errorf("%w: restore %d holds this server", ErrOtherRestore, cur.RestoreID)
	}
	if m.Since.IsZero() {
		m.Since = time.Now().UTC()
	}
	return writeFile(MarkerPath(dataDir), m)
}

// ErrOtherRestore is returned when a marker of another restore is there.
var ErrOtherRestore = errors.New("another restore is under way")

// ReadMarker reads the marker; ok is false when there is none. A marker that cannot be read is an error and never "no marker": a fence that a damaged file removed
// would be no fence (the decision that reads it must then fail closed).
func ReadMarker(dataDir string) (m Marker, ok bool, err error) {
	b, err := os.ReadFile(MarkerPath(dataDir)) //nolint:gosec // below the data directory of kingresd
	if errors.Is(err, os.ErrNotExist) {
		return Marker{}, false, nil
	}
	if err != nil {
		return Marker{}, false, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return Marker{}, false, fmt.Errorf("the restore marker %s cannot be read: %w", MarkerPath(dataDir), err)
	}
	if err := m.Validate(); err != nil {
		return Marker{}, false, err
	}
	return m, true, nil
}

// RemoveMarker removes the marker of the restore (the fence ends); a marker of another restore is left and an absent one is not an error.
func RemoveMarker(dataDir string, restoreID int64) error {
	cur, ok, err := ReadMarker(dataDir)
	if err != nil {
		// a broken file of this server is removed by the restore that ends: it would otherwise fence the server for ever
		return os.Remove(MarkerPath(dataDir))
	}
	if !ok {
		return nil
	}
	if cur.RestoreID != restoreID {
		return fmt.Errorf("%w: the marker is restore %d's", ErrOtherRestore, cur.RestoreID)
	}
	return os.Remove(MarkerPath(dataDir))
}

// HoldsGroup says whether a restore holds back the decisions about the group on this server. It fails closed: a marker that cannot be read holds every group.
func HoldsGroup(dataDir string, group int) bool {
	m, ok, err := ReadMarker(dataDir)
	if err != nil {
		return true
	}
	return ok && m.Holds(group)
}

// Step is one step of the journal.
type Step struct {
	Name   string    `json:"name"`
	Done   bool      `json:"done"`
	At     time.Time `json:"at,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

// Journal is <data-dir>/restore/journal.json: the state of a restore task that survives the loss of the system database. Seq grows with every write, so that a takeover
// can tell which copy is the newest.
type Journal struct {
	RestoreID int64  `json:"restoreId"`
	Kind      string `json:"kind"`
	// TaskID is the task of the restore, so that a kingresd that is started again in the middle of the part in which the system database is stopped can go on with it.
	TaskID int64 `json:"taskId,omitempty"`
	// Executor is the server that runs the task now.
	Executor string `json:"executor"`
	Seq      int64  `json:"seq"`
	// Committed is the point of no return (design 13.2 step 5): from it a failure pauses the task and never fails it.
	Committed bool `json:"committed"`
	// Promoted lists the groups whose restored instance was promoted: a rollback is valid for none of them any more.
	Promoted []int `json:"promoted,omitempty"`
	// Steps are the steps taken, in order.
	Steps []Step `json:"steps"`
	// Input is the input of the task (the plan, the repository, the role), so that another server can continue it.
	Input json.RawMessage `json:"input,omitempty"`
	// Repo is the specification of the repository and Primaries the server of the primary of each group, both as they were when the restore stopped the instances. The system
	// database is one of the stopped instances (the map group), so the steps that follow read them here and not there.
	Repo      json.RawMessage `json:"repo,omitempty"`
	Primaries map[int]string  `json:"primaries,omitempty"`
	// Network is the network rules in force before the restore stopped anything.
	Network   *NetworkSnapshot `json:"network,omitempty"`
	UpdatedAt time.Time        `json:"updatedAt"`
}

// Mark records a step as done (or repeats the record of a step that is done) and returns the journal.
func (j *Journal) Mark(name, detail string, now time.Time) {
	for i := range j.Steps {
		if j.Steps[i].Name == name {
			j.Steps[i].Done, j.Steps[i].At, j.Steps[i].Detail = true, now, detail
			return
		}
	}
	j.Steps = append(j.Steps, Step{Name: name, Done: true, At: now, Detail: detail})
}

// The steps that the local rollback of a restore records in the journal of its server (restoreinst.LocalRollback): the first before it touches anything, the second when the
// old instances run again. A journal with either of them belongs to a restore that is never continued on that server.
const (
	StepRollingBackLocally = "rolling-back-locally"
	StepRolledBackLocally  = "rolled-back-locally"
)

// RolledBack says whether a local rollback of the restore was started on this server.
func (j *Journal) RolledBack() bool {
	return j.Done(StepRollingBackLocally) || j.Done(StepRolledBackLocally)
}

// Done says whether a step is recorded as done.
func (j *Journal) Done(name string) bool {
	for _, s := range j.Steps {
		if s.Name == name && s.Done {
			return true
		}
	}
	return false
}

// StepDetail returns the detail recorded for a step ("" when the step is not done).
func (j *Journal) StepDetail(name string) string {
	for _, s := range j.Steps {
		if s.Name == name && s.Done {
			return s.Detail
		}
	}
	return ""
}

// IsPromoted says whether the group's restored instance was promoted.
func (j *Journal) IsPromoted(group int) bool {
	for _, g := range j.Promoted {
		if g == group {
			return true
		}
	}
	return false
}

// MarkPromoted records the promotion of a group.
func (j *Journal) MarkPromoted(group int) {
	if !j.IsPromoted(group) {
		j.Promoted = append(j.Promoted, group)
	}
}

// Write writes the journal with the next sequence number.
func WriteJournal(dataDir string, j *Journal, now time.Time) error {
	j.Seq++
	j.UpdatedAt = now.UTC()
	return writeFile(JournalPath(dataDir), j)
}

// ReadJournal reads the journal; ok is false when there is none.
func ReadJournal(dataDir string) (j Journal, ok bool, err error) {
	b, err := os.ReadFile(JournalPath(dataDir)) //nolint:gosec // below the data directory of kingresd
	if errors.Is(err, os.ErrNotExist) {
		return Journal{}, false, nil
	}
	if err != nil {
		return Journal{}, false, err
	}
	if err := json.Unmarshal(b, &j); err != nil {
		return Journal{}, false, fmt.Errorf("the restore journal %s cannot be read: %w", JournalPath(dataDir), err)
	}
	return j, true, nil
}

// StoreMirror writes a copy that another server sent: it never replaces a newer journal (ErrOlderJournal), and never one of another restore that still holds this server
// (the journal of a restore that ended, without its marker, gives way: the next restore writes its own). What a local rollback recorded here stays.
func StoreMirror(dataDir string, j Journal) error {
	cur, ok, err := ReadJournal(dataDir)
	if err != nil {
		return err
	}
	if ok {
		if j.RestoreID < cur.RestoreID && j.UpdatedAt.Before(cur.UpdatedAt) {
			// a late copy of the journal of an earlier restore. The time is asked too: a database that was restored to an earlier state can hand out a lower number again.
			return ErrOlderJournal
		}
		if cur.RestoreID != j.RestoreID {
			m, held, err := ReadMarker(dataDir)
			if err != nil {
				return err
			}
			if held && m.RestoreID == cur.RestoreID {
				return fmt.Errorf("%w: the journal on this server is restore %d's", ErrOtherRestore, cur.RestoreID)
			}
		} else if cur.Seq > j.Seq {
			return ErrOlderJournal
		} else {
			for _, s := range cur.Steps {
				if (s.Name == StepRollingBackLocally || s.Name == StepRolledBackLocally) && !j.Done(s.Name) {
					j.Steps = append(j.Steps, s)
				}
			}
		}
	}
	return writeFile(JournalPath(dataDir), j)
}

// ErrOlderJournal is returned when a mirror is older than the journal that is there.
var ErrOlderJournal = errors.New("the journal that was sent is older than the one on this server")

// RemoveJournal removes the journal of the restore (after the report is recorded and the old directories are cleaned, or on the end of a restore that failed before the
// commit).
func RemoveJournal(dataDir string, restoreID int64) error {
	cur, ok, err := ReadJournal(dataDir)
	if err != nil || !ok {
		if err != nil {
			return os.Remove(JournalPath(dataDir))
		}
		return nil
	}
	if cur.RestoreID != restoreID {
		return nil
	}
	return os.Remove(JournalPath(dataDir))
}
