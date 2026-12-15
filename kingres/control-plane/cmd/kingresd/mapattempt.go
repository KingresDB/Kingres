// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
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
)

// attempts is the file of the reports that are not delivered yet.
type attempts struct {
	mu   sync.Mutex
	path string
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
		list = nil // a file that cannot be read is replaced: a lost report is better than one that is never written
	}
	for _, x := range list {
		if x.JournalID == at.JournalID {
			return nil
		}
	}
	return a.write(append(list, at))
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
	if err != nil || len(list) == 0 {
		return
	}
	leader := ""
	if m.fd != nil && m.fd.d != nil && m.fd.d.Leaders != nil {
		if id, lerr := m.fd.d.Leaders.Get(ctx); lerr == nil {
			leader = id
		}
	}
	if leader == "" {
		return
	}
	var left []failover.MapAttempt
	for _, at := range list {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		var err error
		if leader == m.self {
			_, err = m.recordAttempt(cctx, at)
		} else {
			err = m.peers.do(cctx, leader, http.MethodPost, "/failover/map/attempt", at, nil)
		}
		cancel()
		if err != nil {
			m.log.Debug("the report of a bootstrap of the map group that was given up is not recorded yet", "journal", at.JournalID, "leader", leader, "error", err)
			left = append(left, at)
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
	if err := json.Unmarshal(body, &at); err != nil || at.JournalID == "" || at.OldServer == "" {
		return nil, errors.New("the report of the bootstrap is not valid")
	}
	id, err := d.MapFailover.recordAttempt(ctx, at)
	if err != nil {
		return nil, err
	}
	return map[string]int64{"id": id}, nil
}
