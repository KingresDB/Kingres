// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover/journal"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// A bootstrap of the map group that was given up before the promotion leaves a report (issue 86). The server of the standby that ran it cannot write one (its copy
// of the system database is read-only, and the leader may be gone), so the journal is kept in a file of the failover directory and handed to the leader when it is
// reachable: the leader records the report, and the file is emptied. The delivery is repeated until it works and is idempotent (the report is keyed by the journal id).

const (
	callMapAttempt   = "POST /failover/map/attempt"
	attemptsFileName = "map-attempts.json"
	attemptsEvery    = 15 * time.Second
	// attemptsMax is how many undelivered reports are kept (the oldest is dropped, with a warning, past it), attemptsBackoffMax the longest wait between two tries of one
	// report, and attemptsOldPeer the wait after the leader answered that it does not know the call (a server of release 0.5.0).
	attemptsMax        = 100
	attemptsBackoffMax = 10 * time.Minute
	attemptsOldPeer    = 30 * time.Minute
)

// attempts is the file of the reports that are not delivered yet.
type attempts struct {
	mu   sync.Mutex
	path string
	log  *slog.Logger // nil: nothing is logged
	// tries is the delivery state of each report in this process (not kept in the file): when it may be tried again and how often it failed.
	tries       map[string]*attemptTry
	lastReadErr string
	lastLeader  string
}

type attemptTry struct {
	fails int
	next  time.Time
}

// due says whether the report may be tried now.
func (a *attempts) due(id string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.tries[id]
	return t == nil || !now.Before(t.next)
}

// failed counts a failed delivery and sets the next try: the wait doubles from the interval to attemptsBackoffMax, and a leader that does not know the call
// (release 0.5.0, answer 404) is asked rarely. It returns the number of failures, so that the caller says the first one and stays quiet after it.
func (a *attempts) failed(id string, now time.Time, tooOld bool) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tries == nil {
		a.tries = map[string]*attemptTry{}
	}
	t := a.tries[id]
	if t == nil {
		t = &attemptTry{}
		a.tries[id] = t
	}
	t.fails++
	wait := attemptsEvery << min(t.fails, 10)
	if wait > attemptsBackoffMax || wait <= 0 {
		wait = attemptsBackoffMax
	}
	if tooOld {
		wait = attemptsOldPeer
	}
	t.next = now.Add(wait)
	return t.fails
}

func (a *attempts) delivered(id string) {
	a.mu.Lock()
	delete(a.tries, id)
	a.mu.Unlock()
}

func newAttempts(dataDir string) *attempts {
	return &attempts{path: filepath.Join(dataDir, "failover", attemptsFileName)}
}

func (a *attempts) read() ([]failover.MapAttempt, error) {
	b, err := os.ReadFile(a.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []failover.MapAttempt
	return out, json.Unmarshal(b, &out)
}

func (a *attempts) write(list []failover.MapAttempt) error {
	if len(list) == 0 {
		if err := os.Remove(a.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(a.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return pki.WriteFile(a.path, append(b, '\n'), 0o600)
}

// add keeps the attempt until it is delivered; the same journal id is kept once.
func (a *attempts) add(at failover.MapAttempt) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	list, err := a.read()
	if err != nil {
		// A file that cannot be read is replaced: a lost report is better than one that is never written. It is said, not dropped silently.
		if a.log != nil {
			a.log.Warn("the file of the undelivered reports of given-up bootstraps of the map group cannot be read and is replaced", "path", a.path, "error", err)
		}
		list = nil
	}
	for _, x := range list {
		if x.JournalID == at.JournalID {
			return nil
		}
	}
	list = append(list, at)
	if len(list) > attemptsMax {
		if a.log != nil {
			a.log.Warn("too many undelivered reports of given-up bootstraps of the map group: the oldest are dropped", "kept", attemptsMax, "dropped", len(list)-attemptsMax)
		}
		list = list[len(list)-attemptsMax:]
	}
	return a.write(list)
}

// attemptOf is the report of a journal that was given up.
func attemptOf(j journal.Journal, self string) failover.MapAttempt {
	at := failover.MapAttempt{JournalID: j.ID, OldServer: j.OldServer, Trigger: j.Trigger, RequestedBy: j.RequestedBy, AllowDataLoss: j.AllowDataLoss, TermBefore: j.Term,
		StartedAt: j.StartedAt, AbandonedAt: j.Abandoned, Candidate: self}
	if j.Pin != nil {
		at.PinServer = j.Pin.Server
	}
	for _, e := range j.Events {
		at.Events = append(at.Events, failover.MapEvent{At: e.At, Step: e.Step, Kind: e.Kind, Detail: e.Detail})
		switch e.Kind {
		case "abandoned":
			if s, ok := e.Detail["reason"].(string); ok {
				at.Reason = s
			}
		case "pinned":
			if s, ok := e.Detail["verdict"].(string); ok {
				at.Verdict = s
			}
			if s, ok := e.Detail["message"].(string); ok {
				at.Message = s
			}
		}
	}
	if at.Reason == "" {
		at.Reason = "given up"
	}
	return at
}

// recordAttempt writes the report on this server, which must be the leader (the system database is writable).
func (m *mapFailover) recordAttempt(ctx context.Context, at failover.MapAttempt) (int64, error) {
	c, err := m.svc.ServiceConn(ctx, sysdb.Database)
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	return m.rr.RecordMapAttempt(ctx, c, at)
}

// DeliverAttempts hands the reports that are kept to the leader until it records them.
func (m *mapFailover) DeliverAttempts(ctx context.Context) {
	if m.attempts == nil {
		return
	}
	t := time.NewTicker(attemptsEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		m.deliverOnce(ctx)
	}
}

func (m *mapFailover) deliverOnce(ctx context.Context) {
	m.attempts.mu.Lock()
	list, err := m.attempts.read()
	m.attempts.mu.Unlock()
	if err != nil {
		if m.attempts.noteReadError(err) {
			m.log.Warn("the file of the undelivered reports of given-up bootstraps of the map group cannot be read", "error", err)
		}
		return
	}
	if len(list) == 0 {
		return
	}
	leader := ""
	if m.fd != nil {
		if d := m.fd.get(); d != nil && d.Leaders != nil {
			if id, lerr := d.Leaders.Get(ctx); lerr == nil {
				leader = id
			}
		}
	}
	if leader == "" {
		return
	}
	m.attempts.leaderIs(leader)
	var left []failover.MapAttempt
	for _, at := range list {
		if !m.attempts.due(at.JournalID, time.Now()) {
			left = append(left, at)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		var err error
		if leader == m.self {
			_, err = m.recordAttempt(cctx, at)
		} else {
			err = m.peers.do(cctx, leader, http.MethodPost, "/failover/map/attempt", at, nil)
		}
		cancel()
		if err != nil {
			var ce *failover.CallError
			tooOld := errors.As(err, &ce) && ce.Status == http.StatusNotFound
			n := m.attempts.failed(at.JournalID, time.Now(), tooOld)
			if n == 1 {
				m.log.Warn("the report of a bootstrap of the map group that was given up is not recorded yet; it is tried again with growing waits", "journal", at.JournalID, "leader", leader, "peerTooOld", tooOld, "error", err)
			} else {
				m.log.Debug("the report of a bootstrap of the map group that was given up is not recorded yet", "journal", at.JournalID, "leader", leader, "failures", n, "error", err)
			}
			left = append(left, at)
		} else {
			m.attempts.delivered(at.JournalID)
		}
	}
	m.attempts.mu.Lock()
	defer m.attempts.mu.Unlock()
	// What was added while this ran stays: only the delivered ones are removed.
	delivered := map[string]bool{}
	for _, o := range list {
		delivered[o.JournalID] = true
	}
	for _, l := range left {
		delete(delivered, l.JournalID)
	}
	now, rerr := m.attempts.read()
	if rerr != nil {
		return
	}
	var keep []failover.MapAttempt
	for _, x := range now {
		if !delivered[x.JournalID] {
			keep = append(keep, x)
		}
	}
	_ = m.attempts.write(keep)
}

// handleMapAttempt is the call of a member that ran a bootstrap of the map group that was given up: the leader records the report.
func handleMapAttempt(ctx context.Context, d *haDeps, _ string, body []byte) (any, error) {
	if d.MapFailover == nil {
		return nil, notStarted
	}
	var at failover.MapAttempt
	if len(body) > attemptBodyMax {
		return nil, badBody("a report of a bootstrap of the map group (too large)")
	}
	if err := json.Unmarshal(body, &at); err != nil || at.JournalID == "" || at.OldServer == "" || len(at.JournalID) > 100 {
		return nil, badBody("a report of a bootstrap of the map group")
	}
	// The old server must be a server of the catalog: a report is a record of the cluster's history and does not name a server that is not in it.
	members, err := d.MapFailover.members(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(members, at.OldServer) {
		return nil, badBody("a report of a bootstrap that names a server of the cluster")
	}
	limitAttempt(&at)
	id, err := d.MapFailover.recordAttempt(ctx, at)
	if err != nil {
		return nil, err
	}
	return map[string]int64{"id": id}, nil
}

// leaderIs forgets the waits when the leader is another server: the new leader may know the call that the old one did not.
func (a *attempts) leaderIs(leader string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastLeader != leader {
		a.lastLeader, a.tries = leader, nil
	}
}

// noteReadError says whether this read error is a new one (the delivery loop runs every 15 s and says a file that stays unreadable once).
func (a *attempts) noteReadError(err error) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastReadErr == err.Error() {
		return false
	}
	a.lastReadErr = err.Error()
	return true
}

// The bounds of a report that a member hands over: the journal of a real bootstrap is far below them.
const (
	attemptBodyMax   = 1 << 20
	attemptEventsMax = 200
	attemptTextMax   = 500
	attemptDetailMax = 8 << 10
)

// limitAttempt cuts the text of a report and keeps at most attemptEventsMax events, the detail of an event only when it is small.
func limitAttempt(at *failover.MapAttempt) {
	cut := func(s string) string { return truncateAttempt(s, attemptTextMax) }
	at.Trigger, at.RequestedBy, at.Reason, at.Candidate, at.PinServer = cut(at.Trigger), cut(at.RequestedBy), cut(at.Reason), cut(at.Candidate), cut(at.PinServer)
	at.Verdict, at.Message = cut(at.Verdict), cut(at.Message)
	if len(at.Events) > attemptEventsMax {
		at.Events = at.Events[:attemptEventsMax]
	}
	for i := range at.Events {
		e := &at.Events[i]
		e.Step, e.Kind = truncateAttempt(e.Step, 100), truncateAttempt(e.Kind, 100)
		if b, err := json.Marshal(e.Detail); err != nil || len(b) > attemptDetailMax {
			e.Detail = map[string]any{"truncated": true}
		}
	}
}

func truncateAttempt(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
