// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Starter starts the tasks a schedule asks for. The implementation refuses what the operation of the same name refuses (a repository that is not ready, a paused feature, an
// exclusion); the tick records the refusal as the reason and goes on.
type Starter interface {
	StartRun(ctx context.Context, kind string, repositoryID int64, scheduleID int64, fallbackToFull bool, actor string) (task.Task, error)
	StartExpire(ctx context.Context, repositoryID int64, actor string) (task.Task, error)
	StartRestorePoint(ctx context.Context, scheduleID int64, actor string) (task.Task, error)
}

// Actor is the name the tasks of the schedules are started under.
const Actor = "schedule"

// Ticker is the scheduler (design 11.1). Once is one tick; Run calls it every minute on the leader. The tick reads the switch and the pause at every pass: an unreadable
// value starts nothing.
type Ticker struct {
	// Sys runs f on a connection to the system database.
	Sys     func(ctx context.Context, f func(c *pgx.Conn) error) error
	Starter Starter
	// IsLeader says whether this server is the manager leader; nil means yes.
	IsLeader func(ctx context.Context) bool
	Now      func() time.Time
	Every    time.Duration
	Log      *slog.Logger
	// Alerts raises and clears keySheetUnchecked; nil raises none.
	Alerts AlertSink
	// Sync is called at every tick of the leader while backup is on: it sends the settings of the archive to the servers that did not take them (a server that was down when a
	// setting changed, or joined since); nil does nothing.
	Sync func(ctx context.Context)

	mu         sync.Mutex
	lastSheets time.Time
}

// Outcome is what one tick did with one due schedule.
type Outcome struct {
	ScheduleID int64
	Name       string
	Kind       string
	TaskID     int64
	Started    bool
	Skip       string
}

func (t *Ticker) now() time.Time {
	if t.Now != nil {
		return t.Now().UTC()
	}
	return time.Now().UTC()
}

func (t *Ticker) log() *slog.Logger {
	if t.Log != nil {
		return t.Log
	}
	return slog.Default()
}

// Once is one tick. It returns what it started or skipped; a schedule that is not due is not in the result.
func (t *Ticker) Once(ctx context.Context) ([]Outcome, error) {
	if t.IsLeader != nil && !t.IsLeader(ctx) {
		return nil, nil
	}
	now := t.now()
	var all []catalog.Schedule
	var repos []catalog.Repository
	var on, paused bool
	var sheetDays, fullPercent, verifyDays int
	err := t.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		if on, err = catalog.Enabled(ctx, c); err != nil {
			return err
		}
		if repos, err = catalog.ListRepositories(ctx, c); err != nil {
			return err
		}
		if st, err := catalog.LoadSettings(ctx, c); err == nil {
			sheetDays, fullPercent, verifyDays = st.Alerts.KeySheetDays, st.Repository.FullPercentFree, st.Alerts.NoVerifiedBackupDays
		}
		if !on {
			return nil
		}
		if paused, err = catalog.Paused(ctx, c); err != nil {
			return err
		}
		all, err = catalog.ListSchedules(ctx, c)
		return err // nothing starts while backups are paused (the loop below skips every schedule); a due time is run once when they are not
	})
	if err != nil {
		return nil, fmt.Errorf("reading the schedules: %w", err)
	}
	t.keySheetAlerts(ctx, on, repos, sheetDays, now)
	t.stateAlerts(ctx, on, paused, repos, all, fullPercent, verifyDays, now)
	if on && t.Sync != nil {
		t.Sync(ctx)
	}
	var out []Outcome
	for _, s := range all {
		if !s.Enabled || paused {
			continue
		}
		o, err := t.one(ctx, s, repos, now)
		if err != nil {
			return out, err
		}
		if o != nil {
			out = append(out, *o)
		}
	}
	return out, nil
}

// one handles one enabled schedule.
func (t *Ticker) one(ctx context.Context, s catalog.Schedule, repos []catalog.Repository, now time.Time) (*Outcome, error) {
	v, err := Validate(s.Kind, s.Cron, s.Timezone, now)
	if err != nil {
		// a row that was written by hand, or whose zone data changed: say so in its record and start nothing
		return nil, t.skipText(ctx, s, now, "the schedule cannot be used: "+err.Error())
	}
	if s.NextRunAt == nil {
		next := v.NextAfter(now)
		return nil, t.Sys(ctx, func(c *pgx.Conn) error { return catalog.SetNextRun(ctx, c, s.ID, next) })
	}
	if s.NextRunAt.After(now) {
		return nil, nil
	}
	// A schedule never queues a backlog: whatever was missed is one run now, and the next time is counted from now.
	next := v.NextAfter(now)
	var claimed bool
	if err := t.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		claimed, err = catalog.ClaimSchedule(ctx, c, s.ID, *s.NextRunAt, next)
		return err
	}); err != nil {
		return nil, err
	}
	if !claimed {
		return nil, nil // another tick took this due time
	}
	o := &Outcome{ScheduleID: s.ID, Name: s.Name, Kind: s.Kind}
	tk, err := t.start(ctx, s, repos)
	if err != nil {
		o.Skip = skipReason(err)
		t.log().Info("a scheduled backup task did not start", "schedule", s.Name, "kind", s.Kind, "reason", o.Skip)
		return o, t.Sys(ctx, func(c *pgx.Conn) error { return catalog.RecordScheduleSkip(ctx, c, s.ID, now, o.Skip) })
	}
	o.Started, o.TaskID = true, tk.ID
	return o, t.Sys(ctx, func(c *pgx.Conn) error { return catalog.RecordScheduleStart(ctx, c, s.ID, now, tk.ID) })
}

func (t *Ticker) skipText(ctx context.Context, s catalog.Schedule, now time.Time, text string) error {
	if s.LastSkip == text {
		return nil
	}
	return t.Sys(ctx, func(c *pgx.Conn) error { return catalog.RecordScheduleSkip(ctx, c, s.ID, now, text) })
}

// repositoryOf is the repository a schedule uses: the one it names, else the default of the cluster, else the only one.
func repositoryOf(s catalog.Schedule, repos []catalog.Repository) (int64, error) {
	if s.RepositoryID != nil {
		return *s.RepositoryID, nil
	}
	var live []catalog.Repository
	for _, r := range repos {
		if r.State == "retired" {
			continue
		}
		if r.ClusterDefault {
			return r.ID, nil
		}
		live = append(live, r)
	}
	if len(live) == 1 {
		return live[0].ID, nil
	}
	return 0, errors.New("the schedule names no repository and the cluster has no default repository")
}

func (t *Ticker) start(ctx context.Context, s catalog.Schedule, repos []catalog.Repository) (task.Task, error) {
	switch s.Kind {
	case KindRestorePoint:
		return t.Starter.StartRestorePoint(ctx, s.ID, Actor)
	case KindFull, KindIncremental, KindExpire:
		id, err := repositoryOf(s, repos)
		if err != nil {
			return task.Task{}, err
		}
		if s.Kind == KindExpire {
			return t.Starter.StartExpire(ctx, id, Actor)
		}
		var opt struct {
			FallbackToFull bool `json:"fallbackToFull"`
		}
		_ = json.Unmarshal(s.Options, &opt)
		return t.Starter.StartRun(ctx, s.Kind, id, s.ID, opt.FallbackToFull, Actor)
	}
	return task.Task{}, fmt.Errorf("the kind %q cannot be scheduled", s.Kind)
}

// Skip is the error of a starter that says that a time does not start a task for a reason that is not a failure: the schedule records the text and goes on.
type Skip struct{ Reason string }

func (s *Skip) Error() string { return s.Reason }

// skipReason is the text recorded for a time that did not start a task.
func skipReason(err error) string {
	var ex *task.ExcludedError
	var sk *Skip
	switch {
	case errors.As(err, &sk):
		return sk.Reason
	case errors.As(err, &ex):
		return "excluded: a task of kind " + ex.Other + " is unfinished"
	case errors.Is(err, task.ErrSubjectBusy):
		return "the previous task of this kind is still running"
	}
	return err.Error()
}

// Run calls Once every Every (default a minute) until ctx ends.
func (t *Ticker) Run(ctx context.Context) {
	every := t.Every
	if every <= 0 {
		every = time.Minute
	}
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			if _, err := t.Once(ctx); err != nil && ctx.Err() == nil {
				t.log().Warn("the backup schedules could not be read, nothing was started", "error", err)
			}
		}
	}
}
