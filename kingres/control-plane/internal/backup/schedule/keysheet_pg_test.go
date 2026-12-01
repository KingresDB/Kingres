// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
)

type fakeAlerts struct {
	mu     sync.Mutex
	raised map[string]string // subject -> message
	err    error
}

func (f *fakeAlerts) Raise(_ context.Context, kind, severity, subject, message string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if kind != schedule.AlertKeySheetUnchecked || severity != "warning" {
		return errors.New("an alert that is not keySheetUnchecked or not a warning: " + kind + " " + severity)
	}
	if f.raised == nil {
		f.raised = map[string]string{}
	}
	f.raised[subject] = message
	return nil
}

func (f *fakeAlerts) Clear(_ context.Context, _, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.raised, subject)
	return nil
}

func (f *fakeAlerts) has(subject string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.raised[subject]
	return ok
}

// keySheetUnchecked: an encrypted repository whose sheet was never checked, or not within alerts.keySheetDays (default 90), is raised; the check, a retired repository and the
// switch-off clear it; a repository with no key never has it. The tick looks at most every ten minutes.
func TestTheAlertOfAKeySheetThatIsNotChecked(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	al := &fakeAlerts{}
	e.tk.Alerts = al
	sealed, err := catalog.CreateRepository(ctx, e.sys, "sealed", "directory", []byte(`{"path":"/s"}`), []byte(`{"mode":"shared-key"}`), "id-2", "test")
	if err != nil {
		t.Fatal(err)
	}
	subj := schedule.KeySheetSubject(sealed.ID)
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if !al.has(subj) || al.has(schedule.KeySheetSubject(e.repoID)) {
		t.Fatalf("never checked: %v", al.raised)
	}
	// a check clears it, but only at the next look, which is ten minutes after the last
	checked, err := catalog.MarkKeySheetChecked(ctx, e.sys, sealed.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.now = base.Add(time.Minute)
	if _, err := e.tk.Once(ctx); err != nil || !al.has(subj) {
		t.Fatalf("the tick looks at most every ten minutes: %v %v", err, al.raised)
	}
	e.now = checked.Add(time.Hour)
	if _, err := e.tk.Once(ctx); err != nil || al.has(subj) {
		t.Fatalf("checked: %v %v", err, al.raised)
	}
	// 91 days after the check it is due again, with the default of 90
	e.now = checked.Add(91 * 24 * time.Hour)
	if _, err := e.tk.Once(ctx); err != nil || !al.has(subj) {
		t.Fatalf("overdue: %v %v", err, al.raised)
	}
	// a retired repository and the switch-off clear it
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET state = 'retired' WHERE id = $1`, sealed.ID); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(11 * time.Minute)
	if _, err := e.tk.Once(ctx); err != nil || al.has(subj) {
		t.Fatalf("retired: %v %v", err, al.raised)
	}
	if _, err := e.sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET state = 'new' WHERE id = $1`, sealed.ID); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(11 * time.Minute)
	if _, err := e.tk.Once(ctx); err != nil || !al.has(subj) {
		t.Fatalf("back: %v %v", err, al.raised)
	}
	if err := catalog.SetEnabled(ctx, e.sys, false); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(11 * time.Minute)
	if _, err := e.tk.Once(ctx); err != nil || al.has(subj) {
		t.Fatalf("switched off: %v %v", err, al.raised)
	}
}

// A sink that fails is tried again at the next tick, not ten minutes later.
func TestTheAlertOfAKeySheetIsTriedAgainAfterAFailure(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	al := &fakeAlerts{err: errors.New("the system database is busy")}
	e.tk.Alerts = al
	sealed, err := catalog.CreateRepository(ctx, e.sys, "sealed", "directory", []byte(`{"path":"/s"}`), []byte(`{"mode":"public-key"}`), "id-2", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.tk.Once(ctx); err != nil {
		t.Fatal(err)
	}
	al.mu.Lock()
	al.err = nil
	al.mu.Unlock()
	e.now = base.Add(time.Minute)
	if _, err := e.tk.Once(ctx); err != nil || !al.has(schedule.KeySheetSubject(sealed.ID)) {
		t.Fatalf("%v %v", err, al.raised)
	}
}
