// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package journal is the local record of the bootstrap that promotes the map group (design ha-phase5-part2.md, 3.4). The
// system database, the task engine and the leader are on the map group, so while it is being promoted no task row can be
// written: the steps B1 to B8 are recorded in a file of this server, written atomically and durably after every step,
// and read first by a restarted kingresd. The same step functions as the task run against it.
package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// FileName is the journal inside the failover directory of the data directory.
const FileName = "map-journal.json"

// Steps of the bootstrap, in order (design 3.4).
const (
	StepDecide   = "B1 decide"
	StepFreeze   = "B2 freeze"
	StepLease    = "B3 take the fence lease"
	StepPin      = "B4 read and pin"
	StepPromote  = "B5 promote"
	StepCatalog  = "B6 make the catalog follow"
	StepLeader   = "B7 make the new leader"
	StepGateOpen = "B8 open the gate"
)

// Order lists the steps in the order they run.
var Order = []string{StepDecide, StepFreeze, StepLease, StepPin, StepPromote, StepCatalog, StepLeader, StepGateOpen}

// Pin is the standby chosen at B4: it is written once and never replaced (invariant I5).
type Pin struct {
	StandbyID int64  `json:"standbyId"`
	Server    string `json:"server"`
	Node      int32  `json:"node"`
	Instance  int    `json:"instance"`
}

// Event is one line of what the bootstrap did; it becomes a row of the report when the system database is writable.
type Event struct {
	At     time.Time      `json:"at"`
	Step   string         `json:"step"`
	Kind   string         `json:"kind"`
	Detail map[string]any `json:"detail,omitempty"`
}

// Journal is the content of the file.
type Journal struct {
	// ID names this bootstrap; a task that is recorded later carries it.
	ID string `json:"id"`
	// OldServer is the server whose primary of the map group failed.
	OldServer string `json:"oldServer"`
	// Term is the catalog term this server read before it began: a journal of a lower term is a finished bootstrap.
	Term      int64     `json:"term"`
	StartedAt time.Time `json:"startedAt"`
	// Trigger is manual or automatic; RequestedBy names the operator of a manual one.
	Trigger     string `json:"trigger"`
	RequestedBy string `json:"requestedBy,omitempty"`
	// AllowDataLoss is the acceptance of the operator of a manual request.
	AllowDataLoss bool `json:"allowDataLoss,omitempty"`
	// Done are the steps that finished.
	Done   map[string]time.Time `json:"done"`
	Pin    *Pin                 `json:"pin,omitempty"`
	Events []Event              `json:"events"`
	// Recorded says that the task row of the failover was inserted into the system database (B7), so that a restart
	// does not insert a second one.
	Recorded bool  `json:"recorded,omitempty"`
	TaskID   int64 `json:"taskId,omitempty"`
	// Abandoned is when the bootstrap was given up before the promotion (F4-06): its gate is open and a new one may begin.
	Abandoned time.Time `json:"abandoned,omitempty"`
	// Planned is set when the bootstrap serves a planned switchover of the map group (the old leader is alive and stops cleanly; the task row is its task's).
	Planned *Planned `json:"planned,omitempty"`
}

// Planned is what the old leader's task tells the candidate: the id of its task (the bootstrap records none of its own), the standby it chose and has the
// mark replayed on, and, once the old leader stopped cleanly, the proof of the stop (the shutdown checkpoint and the state the cluster was left in).
type Planned struct {
	TaskID       int64  `json:"taskId"`
	StandbyID    int64  `json:"standbyId"`
	Checkpoint   string `json:"checkpoint,omitempty"`
	ClusterState string `json:"clusterState,omitempty"`
	// Hard is a hard failover of a live leader's server: the old leader is stopped fenced (an immediate stop, its lease handed to this server) and no proof
	// exists or is waited for; the standby is ranked after the stop, and the loss is judged with Facts, which the old leader read just before the stop.
	Hard  bool          `json:"hard,omitempty"`
	Facts *PlannedFacts `json:"facts,omitempty"`
	// Target is the server the request named for the map group (empty: the best standby).
	Target string `json:"target,omitempty"`
}

// PlannedFacts are what the old leader knew of the replication of the map group when it stopped (the field names of failover.MapFacts).
type PlannedFacts struct {
	SyncStreaming  bool     `json:"syncStreaming"`
	LastKnownLsn   string   `json:"lastKnownLsn,omitempty"`
	PrimaryPlanned int      `json:"primaryPlanned"`
	AsyncDatabases []string `json:"asyncDatabases,omitempty"`
}

// ErrNewerTerm is returned by Begin when the journal on disk belongs to a bootstrap of a higher term than the one asked for.
var ErrNewerTerm = errors.New("journal: the journal belongs to a bootstrap of a newer term")

// Store keeps the journal of one server.
type Store struct {
	path string
	mu   sync.Mutex
	j    *Journal
	// OnAbandon, when set, is called (outside the lock) with the journal after a bootstrap was given up; the report of it is kept from there (issue 86).
	OnAbandon func(Journal)
	now       func() time.Time
}

// Open reads the journal of dir (the failover directory of the data directory), or starts with none. A file that cannot be
// parsed is an error: a bootstrap that may have been in progress must not be forgotten.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, FileName), now: time.Now}
	b, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, err
	}
	var j Journal
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("journal: %s cannot be read: %w", s.path, err)
	}
	if j.Done == nil {
		j.Done = map[string]time.Time{}
	}
	s.j = &j
	return s, nil
}

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(s.j, "", "  ")
	if err != nil {
		return err
	}
	return pki.WriteFile(s.path, append(b, '\n'), 0o600)
}

// Number reads a whole number of the detail of an event. An event that this process wrote holds the value it was given (an int or an
// int64); one that was read from the file holds a float64.
func (e Event) Number(key string) (int64, bool) {
	switch v := e.Detail[key].(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		return int64(v), true
	}
	return 0, false
}

// Begin starts a bootstrap, or returns the one in progress (a restart: the same old server and term). A journal of a
// finished bootstrap of a lower term is replaced; one of a higher term refuses (ErrNewerTerm).
func (s *Store) Begin(id, oldServer string, term int64, trigger, requestedBy string, allowDataLoss bool) (Journal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j != nil {
		switch {
		case s.j.Term > term:
			return Journal{}, ErrNewerTerm
		case s.j.Term == term && s.j.OldServer == oldServer && !s.finishedLocked() && s.j.Abandoned.IsZero():
			// The bootstrap in progress is the answer, but a repeated request of an operator carries a decision that the first one did not
			// (F4-01: "repeat the request with allowDataLoss set to true"): it is taken as long as nothing was pinned, in either direction,
			// and it never comes from an automatic request.
			if trigger == "manual" && s.j.Pin == nil && (s.j.AllowDataLoss != allowDataLoss || s.j.Trigger != trigger || s.j.RequestedBy != requestedBy) {
				s.j.AllowDataLoss, s.j.Trigger, s.j.RequestedBy = allowDataLoss, trigger, requestedBy
				s.j.Events = append(s.j.Events, Event{At: s.now().UTC(), Step: "request", Kind: "requestRepeated", Detail: map[string]any{"allowDataLoss": allowDataLoss, "requestedBy": requestedBy}})
				return s.copyLocked(), s.saveLocked()
			}
			return s.copyLocked(), nil
		}
	}
	s.j = &Journal{ID: id, OldServer: oldServer, Term: term, StartedAt: s.now().UTC(), Trigger: trigger, RequestedBy: requestedBy,
		AllowDataLoss: allowDataLoss, Done: map[string]time.Time{}, Events: []Event{}}
	return s.copyLocked(), s.saveLocked()
}

func (s *Store) finishedLocked() bool { return s.j != nil && !s.j.Done[StepGateOpen].IsZero() }

func (s *Store) copyLocked() Journal {
	c := *s.j
	c.Done = map[string]time.Time{}
	for k, v := range s.j.Done {
		c.Done[k] = v
	}
	c.Events = append([]Event(nil), s.j.Events...)
	if s.j.Pin != nil {
		p := *s.j.Pin
		c.Pin = &p
	}
	if s.j.Planned != nil {
		p := *s.j.Planned
		if p.Facts != nil {
			f := *p.Facts
			p.Facts = &f
		}
		c.Planned = &p
	}
	return c
}

// Current returns the journal, and false when there is none.
func (s *Store) Current() (Journal, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j == nil {
		return Journal{}, false
	}
	return s.copyLocked(), true
}

// Active says that a bootstrap began and its gate is not open: the task engine of this server neither claims nor runs.
func (s *Store) Active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.j != nil && !s.finishedLocked() && s.j.Abandoned.IsZero()
}

// Done records that a step finished (idempotent: the first time stays).
func (s *Store) Done(step string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j == nil {
		return errors.New("journal: no bootstrap is in progress")
	}
	if _, ok := s.j.Done[step]; ok {
		return nil
	}
	s.j.Done[step] = s.now().UTC()
	return s.saveLocked()
}

// IsDone says whether a step finished.
func (s *Store) IsDone(step string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.j != nil && !s.j.Done[step].IsZero()
}

// SetPin records the chosen standby once and answers the recorded one afterwards (the pin of a journal is never replaced).
func (s *Store) SetPin(p Pin) (Pin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j == nil {
		return Pin{}, errors.New("journal: no bootstrap is in progress")
	}
	if s.j.Pin != nil {
		return *s.j.Pin, nil
	}
	s.j.Pin = &p
	return p, s.saveLocked()
}

// Event appends a line.
func (s *Store) Event(step, kind string, detail map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j == nil {
		return errors.New("journal: no bootstrap is in progress")
	}
	s.j.Events = append(s.j.Events, Event{At: s.now().UTC(), Step: step, Kind: kind, Detail: detail})
	return s.saveLocked()
}

// Recorded says that the task row was inserted with this id.
func (s *Store) Recorded(taskID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j == nil {
		return errors.New("journal: no bootstrap is in progress")
	}
	s.j.Recorded, s.j.TaskID = true, taskID
	return s.saveLocked()
}

// Gate is the function the task engine asks (task.Options.Gate): false while a bootstrap is in progress.
func (s *Store) Gate() bool { return !s.Active() }

// Adopt makes the journal of another server's bootstrap this server's own (the better candidate that was handed the lease at B4):
// it is written as it is, with the steps that finished there, and refused when this server's journal belongs to a newer term or
// to an unfinished bootstrap of another id.
func (s *Store) Adopt(j Journal) (Journal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j != nil {
		switch {
		case s.j.Term > j.Term:
			return Journal{}, ErrNewerTerm
		case s.j.ID == j.ID:
			return s.copyLocked(), nil
		case s.j.Term == j.Term && !s.finishedLocked():
			return Journal{}, errors.New("journal: another bootstrap of this term is in progress")
		}
	}
	if j.Done == nil {
		j.Done = map[string]time.Time{}
	}
	c := j
	s.j = &c
	return s.copyLocked(), s.saveLocked()
}

// Undo forgets that steps finished. A restarted kingresd uses it for the steps whose effect lives in the memory of the process (the
// adoption of the lease at B3 and B5): they are idempotent, so they are done again before the step that needs them (B6).
func (s *Store) Undo(steps ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j == nil {
		return errors.New("journal: no bootstrap is in progress")
	}
	for _, st := range steps {
		delete(s.j.Done, st)
	}
	return s.saveLocked()
}

// ErrAbandoned is returned by PromotionIntent for a bootstrap that was given up: nothing may be promoted for it any more (F6-02).
var ErrAbandoned = errors.New("journal: the bootstrap was given up; nothing is promoted for it")

// ErrPromoted is returned by Abandon for a bootstrap that promoted the standby: it can only go on.
var ErrPromoted = errors.New("journal: the standby was promoted; the bootstrap cannot be given up")

// Abandon gives up a bootstrap that did not reach the promotion (F4-06): the gate of the engine opens, the monitor looks again, and a new
// bootstrap may begin. After the promotion (B5) it is refused: the promoted instance holds the lease and the bootstrap must end.
func (s *Store) Abandon(reason string) error { return s.abandon(reason, false) }

// AbandonUnpromoted is Abandon for a caller that knows that nothing was promoted although the promoting call began: the callee refused before it changed
// anything, or the instance was asked and is still in recovery (F5-03). Only a recorded promotion refuses it.
func (s *Store) AbandonUnpromoted(reason string) error { return s.abandon(reason, true) }

func (s *Store) abandon(reason string, unpromoted bool) error {
	s.mu.Lock()
	if s.j == nil || s.finishedLocked() || !s.j.Abandoned.IsZero() {
		s.mu.Unlock()
		return nil
	}
	if !s.j.Done[StepPromote].IsZero() || (!unpromoted && s.promotionStartedLocked()) {
		s.mu.Unlock()
		return ErrPromoted
	}
	s.j.Abandoned = s.now().UTC()
	s.j.Events = append(s.j.Events, Event{At: s.j.Abandoned, Step: "abandon", Kind: "abandoned", Detail: map[string]any{"reason": reason}})
	err := s.saveLocked()
	cb, given := s.OnAbandon, s.copyLocked()
	s.mu.Unlock()
	if cb != nil {
		cb(given)
	}
	return err
}

// Stuck says whether the bootstrap in progress should be given up: it did not reach the promotion and either the catalog has a newer term
// than it began with (another candidate, or a change, got there first) or it is older than maxAge.
func Stuck(j Journal, catalogTerm int64, now time.Time, maxAge time.Duration) (bool, string) {
	if !j.Done[StepPromote].IsZero() || !j.Done[StepGateOpen].IsZero() || !j.Abandoned.IsZero() {
		return false, ""
	}
	if catalogTerm > j.Term {
		return true, fmt.Sprintf("the catalog has term %d, the bootstrap began with %d", catalogTerm, j.Term)
	}
	if maxAge > 0 && now.Sub(j.StartedAt) > maxAge {
		return true, fmt.Sprintf("the bootstrap began %s ago and did not reach the promotion", now.Sub(j.StartedAt).Round(time.Second))
	}
	return false, ""
}

// SetPlanned marks the bootstrap in progress as the one of a planned switchover. It is refused when a standby is pinned already (the pin is
// the end of what the old leader may still decide) and idempotent for the same task and standby.
func (s *Store) SetPlanned(p Planned) (Journal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j == nil {
		return Journal{}, errors.New("journal: no bootstrap is in progress")
	}
	if s.j.Planned != nil {
		if s.j.Planned.TaskID == p.TaskID && s.j.Planned.StandbyID == p.StandbyID && s.j.Planned.Hard == p.Hard && s.j.Planned.Target == p.Target {
			return s.copyLocked(), nil
		}
		return Journal{}, errors.New("journal: the bootstrap serves another planned switchover")
	}
	if s.j.Pin != nil {
		return Journal{}, errors.New("journal: a standby is pinned already")
	}
	s.j.Planned = &Planned{TaskID: p.TaskID, StandbyID: p.StandbyID, Hard: p.Hard, Facts: p.Facts, Target: p.Target}
	return s.copyLocked(), s.saveLocked()
}

// SetProof records the proof of the clean stop of the old leader. It is refused for a bootstrap that is not planned, and a proof that differs
// from the one recorded is refused (the first stays).
func (s *Store) SetProof(checkpoint, clusterState string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j == nil || s.j.Planned == nil {
		return errors.New("journal: no planned switchover is in progress")
	}
	if s.j.Planned.Checkpoint != "" {
		if s.j.Planned.Checkpoint == checkpoint && s.j.Planned.ClusterState == clusterState {
			return nil
		}
		return errors.New("journal: another proof is recorded")
	}
	s.j.Planned.Checkpoint, s.j.Planned.ClusterState = checkpoint, clusterState
	return s.saveLocked()
}

// promotionStartedLocked says that the call that promotes was begun: the intent is recorded before the call, because the answer is recorded after it and a
// promotion that ran and was not recorded (kingresd ended, or the answer is still on its way) must not be given up as if it had not happened (F5-03).
func (s *Store) promotionStartedLocked() bool {
	if s.j == nil {
		return false
	}
	for _, e := range s.j.Events {
		if e.Step == StepPromote && e.Kind == "promoting" {
			return true
		}
	}
	return false
}

// PromotionIntent records, once, that the call that promotes is about to be made.
func (s *Store) PromotionIntent() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j == nil {
		return errors.New("journal: no bootstrap is in progress")
	}
	if !s.j.Abandoned.IsZero() {
		return ErrAbandoned
	}
	if s.promotionStartedLocked() {
		return nil
	}
	s.j.Events = append(s.j.Events, Event{At: s.now().UTC(), Step: StepPromote, Kind: "promoting"})
	return s.saveLocked()
}

// PromotionStarted says that the intent is recorded.
func (s *Store) PromotionStarted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.promotionStartedLocked()
}
