// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

// The alerts that the tick keeps beside keySheetUnchecked (design 23): what the state of the catalogue says about the backups, the repositories and the restores. The ones
// of the archive come from the monitors of the servers.
const (
	// AlertBackupOverdue (warning): a schedule of full or incremental backups has no complete run within one and a half of its period.
	AlertBackupOverdue = "backupOverdue"
	// AlertRepositoryFull (critical): the room of a directory repository is under repository.fullPercentFree; new backups are refused, the archive is not.
	AlertRepositoryFull = "repositoryFull"
	// AlertNoVerifiedBackup (warning): off unless alerts.noVerifiedBackupDays is above 0; the newest verification of a lineage is older than that (design 12, B-i).
	AlertNoVerifiedBackup = "noVerifiedBackup"
	// AlertRestoreNeedsAttention (critical): a committed restore stopped at a failed step and waits for resume, rollback or take-over.
	AlertRestoreNeedsAttention = "restoreNeedsAttention"
	// AlertRestoreRunning (info): a restore is under way.
	AlertRestoreRunning = "restoreRunning"
)

// OverdueFactor is how many periods of a schedule may pass without a complete run before the alert is raised: one and a half (design 23).
const OverdueFactor = 1.5

// SubjectLister is implemented by a sink that can say which alerts of a kind are open, so that the tick clears those whose subject is gone (a schedule that was deleted).
type SubjectLister interface {
	OpenSubjects(ctx context.Context, kind string) ([]string, error)
}

// ScheduleSubject is the subject of backupOverdue.
func ScheduleSubject(id int64) string { return fmt.Sprintf("aspect:schedule:%d", id) }

// RepositorySubject is the subject of repositoryFull.
func RepositorySubject(id int64) string { return fmt.Sprintf("aspect:repository:%d", id) }

// LineageSubject is the subject of noVerifiedBackup.
func LineageSubject(group int) string { return fmt.Sprintf("aspect:group:%d", group) }

// RestoreSubject is the subject of restoreNeedsAttention.
func RestoreSubject(task int64) string { return fmt.Sprintf("aspect:task:%d", task) }

// restoreRunningSubject is the one subject of restoreRunning: one restore at a time.
const restoreRunningSubject = "cluster"

// Overdue says whether a schedule is overdue: it is enabled, of a kind that makes backups, and its period (the time between two of its times) and a half have passed since the
// baseline. The period is read from the expression itself, so a daily schedule is overdue after thirty-six hours and an hourly one after ninety minutes.
func Overdue(s catalog.Schedule, baseline, now time.Time) (bool, error) {
	if !s.Enabled || (s.Kind != "full" && s.Kind != "incremental") {
		return false, nil
	}
	v, err := Validate(s.Kind, s.Cron, s.Timezone, now)
	if err != nil {
		return false, err
	}
	first := v.NextAfter(now)
	period := v.NextAfter(first).Sub(first)
	if period <= 0 {
		return false, nil
	}
	return now.Sub(baseline) > time.Duration(float64(period)*OverdueFactor), nil
}

// NoVerifiedBackup says whether a lineage raises the alert for a setting of days (0 is off): it was last verified, or, never verified, its first backup was made, more than
// days days ago.
func NoVerifiedBackup(v catalog.LineageVerification, days int, now time.Time) bool {
	if days <= 0 {
		return false
	}
	since := v.FirstBackupAt
	if v.LastVerifiedAt != nil {
		since = *v.LastVerifiedAt
	}
	return now.Sub(since) > time.Duration(days)*24*time.Hour
}

// stateAlerts keeps the alerts of the state of the catalogue. Switched off, it clears every one of them. A failure of the sink is logged and tried again at the next tick.
func (t *Ticker) stateAlerts(ctx context.Context, on, paused bool, repos []catalog.Repository, schedules []catalog.Schedule, fullPercent, verifyDays int, now time.Time) {
	if t.Alerts == nil {
		return
	}
	want := map[string]map[string]string{} // kind -> subject -> message
	sev := map[string]string{AlertBackupOverdue: "warning", AlertRepositoryFull: "critical", AlertNoVerifiedBackup: "warning", AlertRestoreNeedsAttention: "critical", AlertRestoreRunning: "info"}
	add := func(kind, subject, text string) {
		if want[kind] == nil {
			want[kind] = map[string]string{}
		}
		want[kind][subject] = text
	}
	skip := map[string]bool{} // a kind that could not be evaluated is left as it is
	if on {
		// repositories: the room of a directory
		for _, r := range repos {
			if r.State == "retired" {
				continue
			}
			if pct, known := r.FreePercent(); known && pct < float64(fullPercent) {
				add(AlertRepositoryFull, RepositorySubject(r.ID), fmt.Sprintf("the repository %s has %.1f percent of its file system free, under repository.fullPercentFree (%d): no new backup starts until room is made (the archive is not refused)", r.Name, pct, fullPercent))
			}
		}
		// schedules, lineages and restores are read from the catalogue
		err := t.Sys(ctx, func(c *pgx.Conn) error {
			if !paused {
				for _, s := range schedules {
					if !s.Enabled {
						continue
					}
					base, err := catalog.ScheduleBaseline(ctx, c, s.ID)
					if err != nil {
						return err
					}
					if over, oerr := Overdue(s, base, now); oerr == nil && over {
						add(AlertBackupOverdue, ScheduleSubject(s.ID), fmt.Sprintf("the schedule %s has had no complete run since %s: more than one and a half of its period", s.Name, base.UTC().Format(time.RFC3339)))
					}
				}
			} else {
				skip[AlertBackupOverdue] = true // backups are paused while a restore runs: nothing is overdue then, and nothing that was raised is cleared by the pause
			}
			if verifyDays > 0 {
				vs, err := catalog.LineageVerifications(ctx, c)
				if err != nil {
					return err
				}
				for _, v := range vs {
					if NoVerifiedBackup(v, verifyDays, now) {
						text := fmt.Sprintf("no backup of group %d was verified within %d days: a backup that was never restored is a hope (kingres-cli backup verify)", v.GroupID, verifyDays)
						add(AlertNoVerifiedBackup, LineageSubject(v.GroupID), text)
					}
				}
			}
			rts, err := catalog.ActiveRestoreTasks(ctx, c)
			if err != nil {
				return err
			}
			for _, rt := range rts {
				if rt.State == "paused" {
					add(AlertRestoreNeedsAttention, RestoreSubject(rt.ID), fmt.Sprintf("the restore of task %d (%s) stopped at a failed step after its point of no return: resume it, roll it back or take it over", rt.ID, strings.TrimPrefix(rt.Kind, "backup.restore.")))
				} else if rt.Kind == "backup.restore.cluster" || rt.Kind == "backup.restore.instance" {
					add(AlertRestoreRunning, restoreRunningSubject, "a restore is under way: backups are paused and failovers and server changes are held until it ends")
				}
			}
			return nil
		})
		if err != nil {
			t.log().Warn("the state of the backups could not be read for the alerts", "error", err)
			return
		}
	}
	lister, _ := t.Alerts.(SubjectLister)
	for kind := range sev {
		if skip[kind] {
			continue
		}
		for subject, text := range want[kind] {
			if err := t.Alerts.Raise(ctx, kind, sev[kind], subject, text); err != nil {
				t.log().Warn("an alert of the backups could not be written", "kind", kind, "subject", subject, "error", err)
			}
		}
		if lister == nil {
			continue
		}
		open, err := lister.OpenSubjects(ctx, kind)
		if err != nil {
			t.log().Warn("the open alerts of the backups could not be read", "kind", kind, "error", err)
			continue
		}
		for _, subject := range open {
			if _, keep := want[kind][subject]; keep {
				continue
			}
			if err := t.Alerts.Clear(ctx, kind, subject); err != nil {
				t.log().Warn("an alert of the backups could not be cleared", "kind", kind, "subject", subject, "error", err)
			}
		}
	}
}
