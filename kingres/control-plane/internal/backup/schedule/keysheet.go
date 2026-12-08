// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule

import (
	"context"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

// AlertKeySheetUnchecked is raised for an encrypted repository whose recovery sheet was not checked within alerts.keySheetDays (design 17, 23), and for one that never was.
const AlertKeySheetUnchecked = "keySheetUnchecked"

// AlertSink raises and clears the alerts of the feature (one open alert for a kind and a subject).
type AlertSink interface {
	Raise(ctx context.Context, kind, severity, subject, message string) error
	Clear(ctx context.Context, kind, subject string) error
}

// keySheetEvery is how often the tick looks at the sheets; the alert is a matter of days.
const keySheetEvery = 10 * time.Minute

// KeySheetSubject is the subject of the alert of a repository.
func KeySheetSubject(id int64) string { return fmt.Sprintf("aspect:repository:%d", id) }

// KeySheetOverdue says whether the alert is due for a repository: it is encrypted and its sheet was never checked or was last checked more than days days ago.
func KeySheetOverdue(r catalog.Repository, days int, now time.Time) bool {
	if r.State == "retired" || !r.Encrypted() {
		return false
	}
	if r.KeySheetCheckedAt == nil {
		return true
	}
	return now.Sub(*r.KeySheetCheckedAt) > time.Duration(days)*24*time.Hour
}

// keySheetAlerts raises the alert of every repository that is overdue and clears it for the others. Switched off, it clears every one. An error of the sink is logged and tried
// again at the next look.
func (t *Ticker) keySheetAlerts(ctx context.Context, on bool, repos []catalog.Repository, days int, now time.Time) {
	if t.Alerts == nil {
		return
	}
	t.mu.Lock()
	if !t.lastSheets.IsZero() && now.Sub(t.lastSheets) < keySheetEvery {
		t.mu.Unlock()
		return
	}
	t.lastSheets = now
	t.mu.Unlock()
	if days <= 0 {
		days = 90
	}
	for _, r := range repos {
		subject := KeySheetSubject(r.ID)
		var err error
		if on && KeySheetOverdue(r, days, now) {
			text := "the recovery sheet of the repository " + r.Name + " was never checked: check it against the key as printed"
			if r.KeySheetCheckedAt != nil {
				text = fmt.Sprintf("the recovery sheet of the repository %s was last checked on %s, more than %d days ago: check it again against the key as printed", r.Name, r.KeySheetCheckedAt.UTC().Format("2006-01-02"), days)
			}
			err = t.Alerts.Raise(ctx, AlertKeySheetUnchecked, "warning", subject, text)
		} else {
			err = t.Alerts.Clear(ctx, AlertKeySheetUnchecked, subject)
		}
		if err != nil {
			t.log().Warn("the alert of a recovery sheet could not be written", "repository", r.ID, "error", err)
			t.mu.Lock()
			t.lastSheets = time.Time{}
			t.mu.Unlock()
		}
	}
}
