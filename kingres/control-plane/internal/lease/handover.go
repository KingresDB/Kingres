// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// handOverMark is the mark of a hand-over as it was read: what it said, and which write of it that was.
type handOverMark struct {
	gen  uint64
	text string
}

func (m *Manager) writeMark(group int32, text string) error {
	m.markMu.Lock()
	defer m.markMu.Unlock()
	m.bumpMarkLocked(group)
	return pki.WriteFile(MarkerPath(m.c.Dir, RelinquishedMarker, group), []byte(text+"\n"), 0o600)
}

func (m *Manager) removeMark(group int32) error {
	m.markMu.Lock()
	defer m.markMu.Unlock()
	return m.removeMarkLocked(group)
}

func (m *Manager) removeMarkLocked(group int32) error {
	m.bumpMarkLocked(group)
	if err := os.Remove(MarkerPath(m.c.Dir, RelinquishedMarker, group)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (m *Manager) bumpMarkLocked(group int32) {
	if m.markGen == nil {
		m.markGen = map[int32]uint64{}
	}
	m.markGen[group]++
}

// readMark is the mark of a hand-over of the group, if there is one. A mark that cannot be read is one.
func (m *Manager) readMark(group int32) (handOverMark, bool) {
	m.markMu.Lock()
	defer m.markMu.Unlock()
	return m.readMarkLocked(group)
}

func (m *Manager) readMarkLocked(group int32) (handOverMark, bool) {
	b, err := os.ReadFile(MarkerPath(m.c.Dir, RelinquishedMarker, group))
	if errors.Is(err, os.ErrNotExist) {
		return handOverMark{}, false
	}
	return handOverMark{gen: m.markGen[group], text: strings.TrimSpace(string(b))}, true
}

// HandOver says that a hand-over of the group runs on this server until the returned function is called. A retake ends no mark meanwhile.
func (m *Manager) HandOver(group int32) func() {
	m.markMu.Lock()
	defer m.markMu.Unlock()
	if m.handing == nil {
		m.handing = map[int32]int{}
	}
	m.handing[group]++
	return func() {
		m.markMu.Lock()
		defer m.markMu.Unlock()
		m.handing[group]--
	}
}

func (m *Manager) handingOver(group int32) bool {
	m.markMu.Lock()
	defer m.markMu.Unlock()
	return m.handing[group] > 0
}

// endHandOver ends the hand-over that the mark was read of, once the claim is on disk: the wait marker, so that the primary starts only with the lease,
// then the mark, then the memory of it, as Unrelinquish. A mark written since, or a hand-over that runs now, is left alone.
func (m *Manager) endHandOver(ctx context.Context, group int32, read handOverMark) (bool, error) {
	running := false
	if inst, have := m.instance(group); have {
		up, err := inst.Running(ctx)
		if err != nil {
			return false, err
		}
		running = up
	}
	m.markMu.Lock()
	defer m.markMu.Unlock()
	if now, have := m.readMarkLocked(group); !have || now != read || m.handing[group] > 0 {
		return false, nil
	}
	if !running {
		if err := pki.WriteFile(MarkerPath(m.c.Dir, WaitMarker, group), []byte("waiting for the group lease\n"), 0o600); err != nil {
			return false, err
		}
	}
	m.step("retake:waitMarker")
	if err := m.removeMarkLocked(group); err != nil {
		return false, err
	}
	m.step("retake:markRemoved")
	m.mu.Lock()
	delete(m.relinq, group)
	delete(m.retakeWhy, group)
	m.mu.Unlock()
	m.ForgetCandidate(group)
	m.c.Log.Info("lease: the hand-over of the group is ended: nothing was promoted", "group", group, "mark", read.text)
	return true, nil
}

// EndOwnHandOver ends the mark of a hand-over of the group on the server whose own epoch is still the newest: the candidate took none, so it never ran
// pg_promote. expected is the epoch the caller saw and has to be that of the primary directory here, and a majority has to record it for this server. While a
// hand-over of the group runs here, or when the mark was written again, it is left alone. It allows nothing by itself: the primary starts with the lease of its
// own epoch, which a candidate that takes the next one first keeps it from.
func (m *Manager) EndOwnHandOver(ctx context.Context, group int32, expected int64) (bool, error) {
	if m.c.Epoch == nil || expected <= 0 || m.c.Epoch(group) != expected {
		return false, nil
	}
	mark, marked := m.readMark(group)
	if !marked || m.handingOver(group) {
		return false, nil
	}
	top, _, err := m.probe(ctx, group, m.memberList(), false)
	if err != nil || top.Epoch != expected || top.Owner != m.c.Self {
		return false, err
	}
	if !m.majorityRecords(ctx, group, m.memberList(), top) {
		return false, m.notTakenBack(group, "lease: epoch %d of shard group %d is not recorded for this server by a majority; the hand-over is not ended", top.Epoch, group)
	}
	return m.endHandOver(ctx, group, mark)
}

// step is a test's look between the parts of a change on disk.
func (m *Manager) step(name string) {
	if m.atStep != nil {
		m.atStep(name)
	}
}
