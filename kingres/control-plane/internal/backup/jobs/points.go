// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/controlfiles"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorepoint"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The tasks of the restore points, the control files and the rebuild of the catalogue (design 10.5, 11.2, 6.1, 20).
const (
	KindRestorePoint   = "backup.restorepoint"
	KindCatalogRebuild = "backup.catalog.rebuild"

	SubjectPointType      = "cluster"
	SubjectPointID        = "backup-restorepoint"
	SubjectRebuildType    = "cluster"
	SubjectRebuildID      = "backup-catalog"
	CallControl           = "POST /backup/control/run"
	PathControl           = "/backup/control/run"
	sectionPointBefore    = "restorePointBefore"
	sectionPointAfter     = "restorePointAfter"
	failuresKey           = "restorepoint.failures"
	failuresBeforeWarning = 3
)

// PointTaker takes a restore point into a repository (restorepoint.Deps).
type PointTaker interface {
	Take(ctx context.Context, repositoryID int64, trigger string, scheduleID int64) (restorepoint.Point, error)
}

// ControlRequest is the body of CallControl: the server writes the tar of its control files into the repository.
type ControlRequest struct {
	Repo RepoSpec `json:"repo"`
}

// Control collects the control files of this server and writes them to the repository (design 10.5).
func (w *Worker) Control(ctx context.Context, req ControlRequest) (controlfiles.Report, error) {
	at := w.now().UTC()
	var buf bytes.Buffer
	rep, err := controlfiles.Collect(w.DataDir, w.Self, at, &buf)
	if err != nil {
		return rep, err
	}
	rep.Key = controlfiles.Key(w.Self, at)
	if err := w.Engine.WriteObject(ctx, w.repository(req.Repo), rep.Key, &buf); err != nil {
		return rep, fmt.Errorf("writing %s: %w", rep.Key, err)
	}
	return rep, nil
}

// Control implements Peers.
func (d *Dispatcher) Control(ctx context.Context, server string, req ControlRequest) (controlfiles.Report, error) {
	if server == d.Self {
		return d.Worker.Control(ctx, req)
	}
	var out controlfiles.Report
	if err := d.remote(server); err != nil {
		return out, err
	}
	err := d.Call(ctx, server, "POST", PathControl, req, &out)
	return out, err
}

// pointDoc is what a run keeps of a restore point that it took before or after it.
type pointDoc struct {
	State         string `json:"state"` // taken, failed or skipped
	Name          string `json:"name,omitempty"`
	Error         string `json:"error,omitempty"`
	WaitedSeconds int    `json:"waitedSeconds,omitempty"`
	Note          string `json:"note,omitempty"`
}

// pointFailureNote says what a run without a point means (design 11.2, the end of the section).
func pointFailureNote(which string) string {
	if which == sectionPointBefore {
		return "the run has no restore point before it"
	}
	return "the backup has no restore point after it: it is not usable as the base of a cluster restore, only of the restore of one group to the end of its WAL"
}

// takePoint takes one point and says what happened; it never returns an error that the caller must act on: a point that cannot be taken is told, and counted.
func (t *Tasks) takePoint(ctx context.Context, repositoryID int64, trigger string, scheduleID int64) (restorepoint.Point, pointDoc, error) {
	if t.Points == nil {
		return restorepoint.Point{}, pointDoc{State: "skipped", Note: "this server cannot take restore points"}, restorepoint.ErrNoSharding
	}
	p, err := t.Points.Take(ctx, repositoryID, trigger, scheduleID)
	doc := pointDoc{Name: p.Name, WaitedSeconds: int(p.Waited.Seconds())}
	switch {
	case err == nil:
		doc.State = "taken"
		t.noteFailures(ctx, true)
	case errors.Is(err, restorepoint.ErrNoSharding):
		doc.State, doc.Note = "skipped", "the cluster has no sharding extension: there is no coordinated restore point"
	case errors.Is(err, restorepoint.ErrMovesSwitching), errors.Is(err, restorepoint.ErrGateBusy), errors.Is(err, restorepoint.ErrGateCapped):
		// the cluster was busy: the point is tried again at its next time, and a busy moment is not a fault
		doc.State, doc.Error = "failed", restorepoint.Summary(err)
	default:
		doc.State, doc.Error = "failed", restorepoint.Summary(err)
		t.noteFailures(ctx, false)
	}
	return p, doc, err
}

// noteFailures counts the points that failed in a row (backup_state key restorepoint.failures); a success resets it. Three in a row is what the alert
// restorePointFailing is about (design 11.2 step 3).
func (t *Tasks) noteFailures(ctx context.Context, ok bool) {
	_ = t.Sys(ctx, func(c *pgx.Conn) error {
		if ok {
			if err := catalog.SetState(ctx, c, failuresKey, 0); err != nil {
				return err
			}
			t.clearFailingAlert(ctx)
			return nil
		}
		n, _ := catalog.GetStateInt(ctx, c, failuresKey)
		if err := catalog.SetState(ctx, c, failuresKey, n+1); err != nil {
			return err
		}
		if n+1 >= FailingAfter && t.Alerts != nil {
			_ = t.Alerts.Raise(ctx, AlertRestorePointFailing, "warning", "cluster", fmt.Sprintf("%d restore points in a row could not be taken: the cluster has no consistent target newer than the last one that succeeded", n+1))
		}
		return nil
	})
}

// The alert of a restore point that keeps failing (design 11.2 step 3, 23): raised when FailingAfter points in a row failed, cleared by the next one that succeeds and by the
// switch-off.
const (
	AlertRestorePointFailing = "restorePointFailing"
	FailingAfter             = 3
)

// AlertSink raises and clears the alerts of the tasks (one open alert for a kind and a subject).
type AlertSink interface {
	Raise(ctx context.Context, kind, severity, subject, message string) error
	Clear(ctx context.Context, kind, subject string) error
}

func (t *Tasks) clearFailingAlert(ctx context.Context) {
	if t.Alerts != nil {
		_ = t.Alerts.Clear(ctx, AlertRestorePointFailing, "cluster")
	}
}

// pointStepResult is how the step ends: done when a point was taken; skipped, with the reason (the error of the point) as the detail of the task, when none was taken. A step that
// took no point never ends as done (issue 69).
func pointStepResult(section string, doc pointDoc) error {
	if doc.State == "taken" {
		return nil
	}
	return task.Skip(fmt.Sprintf("restore point %s: no restore point was taken: %s", strings.TrimPrefix(section, "restorePoint"), firstNonEmpty(doc.Error, doc.Note, doc.State)))
}

// notBaseWarning is the warning that ends the task of a run whose restore point after it was not taken (empty when it was taken, or the cluster has no sharding and so no cluster restore).
func notBaseWarning(after pointDoc) string {
	if after.State == "taken" || after.State == "skipped" {
		return ""
	}
	return "warning: no restore point was taken after this run, so it cannot be the base of a cluster restore (it can still be used to restore one group): " + firstNonEmpty(after.Error, after.Note, "the restore point failed")
}

// pointStep is the step of a run that takes the restore point before or after it. It never fails the run: a run whose point could not be taken goes on, and says so; the step ends as skipped, with the error.
func (t *Tasks) pointStep(section, trigger string) func(ctx context.Context, env *task.Env) error {
	return func(ctx context.Context, env *task.Env) error {
		if err := checkHeld(ctx); err != nil {
			return err
		}
		var in RunInput
		if err := decode(env, &in); err != nil {
			return err
		}
		var runID int64
		var done bool
		if err := t.Sys(ctx, func(c *pgx.Conn) error {
			run, err := catalog.RunOfTask(ctx, c, env.Task.ID)
			if err != nil {
				return err
			}
			runID = run.ID
			raw, err := catalog.RunSection(ctx, c, runID, section)
			done = err == nil && len(raw) > 0 // the step was finished before the leader changed
			return nil
		}); err != nil {
			return err
		}
		if done {
			return nil
		}
		p, doc, _ := t.takePoint(ctx, in.RepositoryID, trigger, 0)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if doc.State != "taken" && doc.State != "skipped" {
			doc.Note = pointFailureNote(section)
		}
		err := t.Sys(ctx, func(c *pgx.Conn) error {
			if err := catalog.SetRunSection(ctx, c, runID, section, doc); err != nil {
				return err
			}
			if doc.State == "taken" && section == sectionPointAfter {
				return catalog.SetRunRestorePoint(ctx, c, runID, p.Name)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("recording the restore point of the run: %w", err)
		}
		if perr := pointStepResult(section, doc); perr != nil {
			return perr // the engine records the step as skipped and keeps the reason as the detail of the task
		}
		_ = env.SetDetail(ctx, fmt.Sprintf("restore point %s: %s %s", strings.TrimPrefix(section, "restorePoint"), doc.State, firstNonEmpty(doc.Name, doc.Error, doc.Note)))
		return nil
	}
}

// controlStep is the step of a run that has one server write its control files into the repository (design 10.5). It never fails the run.
func (t *Tasks) controlStep(server string) func(ctx context.Context, env *task.Env) error {
	return func(ctx context.Context, env *task.Env) error {
		if err := checkHeld(ctx); err != nil {
			return err
		}
		var in RunInput
		if err := decode(env, &in); err != nil {
			return err
		}
		_, spec, err := t.loadRepository(ctx, in.RepositoryID)
		if err != nil {
			return err
		}
		rep, cerr := t.Peers.Control(ctx, server, ControlRequest{Repo: spec})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		doc := map[string]any{"server": server, "report": rep}
		if cerr != nil {
			doc["error"] = cerr.Error()
		}
		return t.Sys(ctx, func(c *pgx.Conn) error {
			run, err := catalog.RunOfTask(ctx, c, env.Task.ID)
			if err != nil {
				return err
			}
			return catalog.SetRunControlServer(ctx, c, run.ID, server, doc)
		})
	}
}

// ---------------------------------------------------------------- backup.restorepoint

// PointInput is the input of backup.restorepoint.
type PointInput struct {
	RepositoryID int64  `json:"repositoryId"`
	Trigger      string `json:"trigger"`
	ScheduleID   int64  `json:"scheduleId,omitempty"`
}

func (t *Tasks) restorePointDefinition() task.Definition {
	return task.Definition{Kind: KindRestorePoint, Steps: []task.Step{{Name: "Take the restore point", Interruptible: true, Run: t.restorePointStep}}}
}

func (t *Tasks) restorePointStep(ctx context.Context, env *task.Env) error {
	if err := checkHeld(ctx); err != nil {
		return err
	}
	var in PointInput
	if err := decode(env, &in); err != nil {
		return err
	}
	if in.Trigger == "" {
		in.Trigger = "manual"
	}
	p, doc, err := t.takePoint(ctx, in.RepositoryID, in.Trigger, in.ScheduleID)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case err == nil:
		_ = env.SetDetail(ctx, "restore point "+p.Name+" taken")
		return nil
	case errors.Is(err, restorepoint.ErrNoSharding):
		return fail("no_sharding", "%s", doc.Note)
	case errors.Is(err, restorepoint.ErrMovesSwitching):
		return fail("moves_switching", "%s", restorepoint.Summary(err))
	case errors.Is(err, restorepoint.ErrGateBusy), errors.Is(err, restorepoint.ErrGateCapped):
		return fail("barrier_gate", "%s", restorepoint.Summary(err))
	case errors.Is(err, restorepoint.ErrIncomplete):
		return fail("point_incomplete", "%s", restorepoint.Summary(err))
	case errors.Is(err, restorepoint.ErrNotArchived):
		return fail("point_not_archived", "%s", restorepoint.Summary(err))
	}
	return fail("restorepoint_failed", "%s", restorepoint.Summary(err))
}

// ---------------------------------------------------------------- backup.catalog.rebuild

// RebuildInput is the input of backup.catalog.rebuild.
type RebuildInput struct {
	RepositoryID int64 `json:"repositoryId"`
}

func (t *Tasks) rebuildDefinition() task.Definition {
	return task.Definition{Kind: KindCatalogRebuild, Steps: []task.Step{{Name: "Fill the catalogue again from the repository", Interruptible: true, Run: t.rebuildStep}}}
}

func (t *Tasks) rebuildStep(ctx context.Context, env *task.Env) error {
	var in RebuildInput
	if err := decode(env, &in); err != nil {
		return err
	}
	_, spec, err := t.loadRepository(ctx, in.RepositoryID)
	if err != nil {
		return err
	}
	st, err := t.Engine.OpenStore(t.local(spec))
	if err != nil {
		return fail("repository_unreachable", "%v", err)
	}
	var res catalog.RebuildResult
	err = t.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		res, err = catalog.Rebuild(ctx, c, in.RepositoryID, st, env.Task.CreatedBy)
		return err
	})
	if err != nil {
		return fail("rebuild_failed", "%v", err)
	}
	_ = env.SetDetail(ctx, fmt.Sprintf("%d lineages, %d backups and %d restore points read from the repository", res.Lineages, res.Backups, res.RestorePoints))
	return nil
}
