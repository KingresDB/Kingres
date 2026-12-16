// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func holdManager(t *testing.T) *Manager {
	t.Helper()
	root := t.TempDir()
	for _, id := range []int{100, 101} {
		if err := os.MkdirAll(filepath.Join(root, strconv.Itoa(id)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return &Manager{root: root}
}

func TestHoldStoppedIsPerInstanceAndCleared(t *testing.T) {
	m := holdManager(t)
	if m.HeldStopped(100) {
		t.Fatal("nothing is held at the start")
	}
	m.HoldStopped(100, true)
	if !m.HeldStopped(100) || m.HeldStopped(101) {
		t.Fatal("the mark is of one instance")
	}
	m.HoldStopped(100, false)
	if m.HeldStopped(100) {
		t.Fatal("the mark was not cleared")
	}
}

// A kingresd that is restarted still honours an operator's stop: the mark is a file of the instance directory, and a new Manager over the same root reads it. A mark that was
// cleared stays cleared.
func TestHoldStoppedSurvivesARestartOfTheService(t *testing.T) {
	m := holdManager(t)
	m.HoldStopped(100, true)
	again := &Manager{root: m.root}
	if !again.HeldStopped(100) || again.HeldStopped(101) {
		t.Fatal("a new process forgot the operator's stop")
	}
	again.HoldStopped(100, false)
	if (&Manager{root: m.root}).HeldStopped(100) {
		t.Fatal("a cleared mark came back")
	}
}
