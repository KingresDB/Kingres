// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	backupsettings "github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// Phase 22 (contract 0.49.0): backup and restore. This file serves the operations of the Backup tag: the ones that read the catalogue and change the settings and the
// repositories, and the three that start a task (probeBackupRepository, expireBackups, startBackupRun; the answer is 202 with the task, a dry run of the expiry is 200).

// BackupService is what the handlers need of internal/backup/service; a test gives a fake.
type BackupService interface {
	Overview(ctx context.Context) (map[string]any, error)
	Settings(ctx context.Context) (backupsettings.Settings, error)
	SettingsDocument(ctx context.Context) (map[string]any, error)
	ServerSettings(ctx context.Context, server string) (map[string]any, error)
	SetServerSettings(ctx context.Context, server string, patch []byte) (map[string]any, error)
	UpdateSettings(ctx context.Context, patch []byte) (backupsettings.Settings, error)
	Repositories(ctx context.Context, limit int, cursor string) (service.Page[map[string]any], error)
	Repository(ctx context.Context, id int64) (map[string]any, error)
	Retention(ctx context.Context, repositoryID int64) (map[string]any, error)
	SetRetention(ctx context.Context, repositoryID int64, req service.RetentionRequest, actor string) (map[string]any, error)
	CreateRepository(ctx context.Context, req service.CreateRepositoryRequest, actor string) (map[string]any, error)
	Archive(ctx context.Context) (map[string]any, error)
	Lineages(ctx context.Context, limit int, cursor string) (service.Page[map[string]any], error)
	Backups(ctx context.Context, f catalog.BackupFilter, limit int, cursor string) (service.Page[map[string]any], error)
	Backup(ctx context.Context, id int64) (map[string]any, error)
	StartProbe(ctx context.Context, id int64, actor string) (task.Task, error)
	SetCredentials(ctx context.Context, id int64, req service.CredentialsRequest, actor string) (task.Task, error)
	CheckKey(ctx context.Context, id int64, key string) (map[string]any, error)
	ExpireBackups(ctx context.Context, id int64, dryRun bool, actor string) (*jobs.ExpirePlan, task.Task, error)
	StartRun(ctx context.Context, req service.RunRequest, actor string) (task.Task, error)
	StartVerify(ctx context.Context, backupID int64, level int, actor string) (task.Task, error)
	Schedules(ctx context.Context, limit int, cursor string) (service.Page[map[string]any], error)
	Schedule(ctx context.Context, id int64) (map[string]any, error)
	CreateSchedule(ctx context.Context, req service.ScheduleRequest, actor string) (map[string]any, error)
	UpdateSchedule(ctx context.Context, id int64, req service.ScheduleRequest, actor string) (map[string]any, error)
	DeleteSchedule(ctx context.Context, id int64) error
	DeleteRepository(ctx context.Context, id int64, actor string) error
	Runs(ctx context.Context, limit int, cursor string) (service.Page[map[string]any], error)
	Run(ctx context.Context, id int64) (map[string]any, error)
	StartRestorePoint(ctx context.Context, req service.PointRequest, trigger string, scheduleID int64, actor string) (task.Task, error)
	RestorePoints(ctx context.Context, limit int, cursor string) (service.Page[map[string]any], error)
	RestorePoint(ctx context.Context, id int64) (map[string]any, error)
	StartCatalogRebuild(ctx context.Context, repositoryID *int64, actor string) (task.Task, error)
	StartEnable(ctx context.Context, req service.EnableRequest, actor string) (task.Task, error)
	StartDisable(ctx context.Context, req service.DisableRequest, actor string) (task.Task, error)
	PlanRestore(ctx context.Context, req restoreplan.Request) (restoreplan.Plan, error)
	StartRestore(ctx context.Context, req service.RestoreRequest, actor string) (task.Task, int64, error)
	Restores(ctx context.Context, limit int, cursor string) (service.Page[map[string]any], error)
	Restore(ctx context.Context, id int64) (map[string]any, error)
	ResumeRestore(ctx context.Context, id int64, actor string) error
	RollbackRestore(ctx context.Context, id int64, confirm, actor string) (task.Task, error)
	TakeOverRestore(ctx context.Context, id int64, confirm, actor string) error
	CleanupRestore(ctx context.Context, id int64, confirm, actor string) (task.Task, error)
}

func (s *Server) backupHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getBackupOverview":              s.getBackupOverview,
		"getBackupSettings":              s.getBackupSettings,
		"updateBackupSettings":           s.updateBackupSettings,
		"listBackupRepositories":         s.listBackupRepositories,
		"createBackupRepository":         s.createBackupRepository,
		"getBackupRepository":            s.getBackupRepository,
		"getBackupArchive":               s.getBackupArchive,
		"listBackupLineages":             s.listBackupLineages,
		"listBackups":                    s.listBackups,
		"getBackup":                      s.getBackup,
		"probeBackupRepository":          s.probeBackupRepository,
		"setBackupRepositoryCredentials": s.setBackupRepositoryCredentials,
		"checkBackupKey":                 s.checkBackupKey,
		"expireBackups":                  s.expireBackups,
		"getBackupRetention":             s.getBackupRetention,
		"setBackupRetention":             s.setBackupRetention,
		"getServerBackupSettings":        s.getServerBackupSettings,
		"setServerBackupSettings":        s.setServerBackupSettings,
		"startBackupRun":                 s.startBackupRun,
		"verifyBackup":                   s.verifyBackup,
		"listBackupSchedules":            s.listBackupSchedules,
		"createBackupSchedule":           s.createBackupSchedule,
		"getBackupSchedule":              s.getBackupSchedule,
		"updateBackupSchedule":           s.updateBackupSchedule,
		"deleteBackupSchedule":           s.deleteBackupSchedule,
		"deleteBackupRepository":         s.deleteBackupRepository,
		"listBackupRuns":                 s.listBackupRuns,
		"getBackupRun":                   s.getBackupRun,
		"createRestorePoint":             s.createRestorePoint,
		"listRestorePoints":              s.listRestorePoints,
		"getRestorePoint":                s.getRestorePoint,
		"rebuildBackupCatalog":           s.rebuildBackupCatalog,
		"enableBackup":                   s.enableBackup,
		"disableBackup":                  s.disableBackup,
		"planRestore":                    s.planRestore,
		"startRestore":                   s.startRestore,
		"listRestores":                   s.listRestores,
		"getRestore":                     s.getRestore,
		"resumeRestore":                  s.resumeRestore,
		"rollbackRestore":                s.rollbackRestore,
		"takeOverRestore":                s.takeOverRestore,
		"cleanupRestore":                 s.cleanupRestore,
	}
}

func (s *Server) needBackup() (BackupService, error) {
	if s.deps.Backup == nil {
		return nil, problem.New(problem.UnsupportedOp, "This server does not manage a cluster with a system database, so it has no backup and restore.")
	}
	return s.deps.Backup, nil
}

// backupProblem maps what the service says to a problem of the contract.
func backupProblem(err error) error {
	var ve *service.ValidationError
	var iu *catalog.InUseError
	var vs *service.ValidationErrors
	var re *service.RequirementError
	var we *service.WalChoiceError
	var wt *service.WalTooSmallError
	var xe *task.ExcludedError
	var rf *restoreplan.Refusal
	var iv *restoreplan.Invalid
	var sn *service.ScratchNoRoomError
	var aw *service.ArchiveWaitingError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &iu):
		return problem.New(problem.RepositoryInUse, "The repository is still in use: "+strings.Join(iu.Reasons, "; ")+".")
	case errors.Is(err, catalog.ErrStoredSettingsInvalid):
		return problem.New(problem.BackupSettingConflict, "The stored backup settings no longer validate: "+err.Error()+". The request was not at fault; nothing was changed.")
	case errors.Is(err, service.ErrDisabled):
		return problem.New(problem.BackupDisabled, "Backup and restore is not switched on for this cluster.")
	case errors.Is(err, service.ErrNotFound):
		return problem.New(problem.NotFound, "There is no such object.")
	case errors.Is(err, service.ErrUnsupported):
		return problem.New(problem.UnsupportedOp, err.Error())
	case errors.Is(err, service.ErrOlderGeneration):
		return problem.New(problem.OlderGeneration, "A server holds the keys of this repository at a later generation. Read the repository and set the keys again.")
	case errors.Is(err, service.ErrCredentialsMissing):
		return problem.New(problem.CredentialsMissing, err.Error())
	case errors.Is(err, service.ErrKeySheetUnchecked):
		return problem.New(problem.KeySheetUnchecked, err.Error())
	case errors.Is(err, service.ErrKeyCheckFailed):
		return problem.New(problem.KeyCheckFailed, "The key does not open the key canary or an object of the archive of this repository.")
	case errors.Is(err, repo.ErrBelongsToAnotherCluster):
		return problem.New(problem.RepositoryBelongsToAnotherCluster, "The identity file of the repository names another cluster.")
	case errors.Is(err, service.ErrOnDataDisk):
		return problem.New(problem.RepositoryOnDataDisk, err.Error())
	case errors.Is(err, service.ErrUnreachable):
		return problem.New(problem.RepositoryUnreachable, err.Error())
	case errors.As(err, &aw):
		return problem.New(problem.BackupArchiveWaiting, aw.Error()).WithInstances(aw.Instances)
	case errors.Is(err, service.ErrRepositoryFull):
		return problem.New(problem.RepositoryFull, err.Error())
	case errors.Is(err, service.ErrPaused):
		return problem.New(problem.OperationInProgress, "Backups are paused while a restore is under way.")
	case errors.Is(err, task.ErrSubjectBusy):
		return problem.New(problem.OperationInProgress, "Another operation on this object is still running.")
	case errors.Is(err, jobs.ErrEngineNotRunning):
		return problem.New(problem.ServiceUnavailable, "The task engine is not running yet.").WithRetryAfter(5)
	case errors.Is(err, service.ErrIntervalTooShort):
		return problem.New(problem.ScheduleIntervalTooShort, err.Error())
	case errors.Is(err, service.ErrConflict):
		return problem.New(problem.AlreadyExists, err.Error())
	case errors.Is(err, service.ErrPlanStale):
		return problem.New(problem.PlanStale, "A backup, a restore point or the topology changed since the plan was made: plan the restore again.")
	case errors.Is(err, service.ErrRestorePromoted):
		return problem.New(problem.RestorePromoted, "The restored instance was promoted: the old data is an alternate history and a rollback cannot put it back. A way back is a new restore.")
	case errors.Is(err, service.ErrNotPaused), errors.Is(err, service.ErrNewerJournal):
		return problem.New(problem.RestoreInProgress, err.Error())
	case errors.Is(err, service.ErrRestoreInProgress):
		return problem.New(problem.RestoreInProgress, "A restore is under way; one restore runs at a time.")
	case errors.Is(err, service.ErrNewNameExists):
		return problem.New(problem.NewNameExists, err.Error())
	case errors.As(err, &sn):
		return problem.New(problem.ScratchNoRoom, sn.Error())
	case errors.As(err, &rf):
		return restoreRefusal(rf)
	case errors.As(err, &iv):
		return problem.Validation(iv.Message, problem.FieldError{Field: fieldPointer(iv.Field), Message: iv.Message, Code: "invalid"})
	case errors.As(err, &re):
		return problem.New(problem.ServerRequirementMissing, "Nothing was changed. "+re.Error())
	case errors.As(err, &we):
		return problem.New(problem.WalDeviceChoiceRequired, we.Error())
	case errors.As(err, &wt):
		return problem.New(problem.WalDeviceTooSmall, wt.Error())
	case errors.As(err, &xe):
		return xe.Problem()
	case errors.As(err, &vs):
		// several mistakes: one entry of errors for each, and the detail is the sentence of the contract for them all
		fe := make([]problem.FieldError, 0, len(vs.Items))
		for _, it := range vs.Items {
			code, msg := splitMachineCode(it.Message)
			fe = append(fe, problem.FieldError{Field: fieldPointer(it.Field), Message: msg, Code: code})
		}
		return problem.Validation("The request has "+strconv.Itoa(len(fe))+" mistakes: see errors.", fe...)
	case errors.As(err, &ve):
		code, msg := splitMachineCode(ve.Message)
		return problem.Validation(msg, problem.FieldError{Field: fieldPointer(ve.Field), Message: msg, Code: code})
	}
	return err
}

func (s *Server) getBackupOverview(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	out, err := b.Overview(r.Context())
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getBackupSettings(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	out, err := b.SettingsDocument(r.Context())
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getServerBackupSettings(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	server := pp.pathServerID("serverId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.ServerSettings(r.Context(), server)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) setServerBackupSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	server := pp.pathServerID("serverId")
	if p := pp.err(); p != nil {
		return p
	}
	if p := requireJSON(r); p != nil {
		return p
	}
	patch, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
	if rerr != nil {
		return problem.New(problem.BadRequest, "The request body could not be read.")
	}
	if !json.Valid(patch) {
		return problem.New(problem.BadRequest, "The request body is not valid JSON.")
	}
	out, err := b.SetServerSettings(r.Context(), server, patch)
	if err != nil {
		return backupProblem(err)
	}
	var names map[string]json.RawMessage
	_ = json.Unmarshal(patch, &names)
	set := make([]string, 0, len(names))
	for n := range names {
		set = append(set, n)
	}
	sort.Strings(set)
	c.addDetails(map[string]any{"serverId": server, "settings": set}) // the names that were set or removed; the values are numbers of no secret and are in the answer
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) updateBackupSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	if p := requireJSON(r); p != nil {
		return p
	}
	patch, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if rerr != nil {
		return problem.New(problem.BadRequest, "The request body could not be read.")
	}
	if !json.Valid(patch) {
		return problem.New(problem.BadRequest, "The request body is not valid JSON.")
	}
	out, err := b.UpdateSettings(r.Context(), patch)
	if err != nil {
		return backupProblem(err)
	}
	var names map[string]json.RawMessage
	_ = json.Unmarshal(patch, &names)
	groups := make([]string, 0, len(names))
	for g := range names {
		groups = append(groups, g)
	}
	c.addDetails(map[string]any{"groups": groups}) // the names of the groups that changed; never a value
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listBackupRepositories(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Repositories(r.Context(), pg.Limit, pg.Cursor)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) createBackupRepository(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	var req service.CreateRepositoryRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	out, err := b.CreateRepository(r.Context(), req, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	// the name, the kind, how it is sealed and the acknowledgements; never the path of the directory's contents and never a key
	c.addDetails(map[string]any{"name": req.Name, "kind": req.Kind, "encryption": req.Encryption})
	s.writeJSON(w, r, http.StatusCreated, out)
	return nil
}

func (s *Server) getBackupRetention(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("repositoryId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Retention(r.Context(), id)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) setBackupRetention(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("repositoryId")
	if p := pp.err(); p != nil {
		return p
	}
	var req service.RetentionRequest
	if err := s.bodyWith(w, r, &req, true, "fullCount", "fullDays", "incrementalPerFull", "archiveDays", "keepRestorePoints"); err != nil {
		return err
	}
	out, err := b.SetRetention(r.Context(), id, req, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"repositoryId": id, "fullCount": req.FullCount, "fullDays": req.FullDays, "incrementalPerFull": req.IncrementalPerFull, "archiveDays": req.ArchiveDays,
		"keepRestorePoints": req.KeepRestorePoints})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getBackupRepository(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("repositoryId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Repository(r.Context(), id)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getBackupArchive(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	out, err := b.Archive(r.Context())
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listBackupLineages(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Lineages(r.Context(), pg.Limit, pg.Cursor)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listBackups(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	f := catalog.BackupFilter{LineageID: pp.int64Query("lineageId", 1), Kind: pp.enum("kind", "full", "incremental"),
		State: pp.enum("state", "running", "complete", "failed", "expired", "verifying", "verified", "verify_failed")}
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Backups(r.Context(), f, pg.Limit, pg.Cursor)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getBackup(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("backupId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Backup(r.Context(), id)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) probeBackupRepository(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("repositoryId")
	if p := pp.err(); p != nil {
		return p
	}
	c.addDetails(map[string]any{"repositoryId": id})
	t, err := b.StartProbe(r.Context(), id, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"repositoryId": id, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

// setBackupRepositoryCredentials takes the access keys of a bucket: they go to the service and nowhere else. The audit entry holds the repository, the task and nothing of the
// body, and a failure is told without the body.
func (s *Server) setBackupRepositoryCredentials(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("repositoryId")
	if p := pp.err(); p != nil {
		return p
	}
	c.addDetails(map[string]any{"repositoryId": id})
	var req service.CredentialsRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	t, err := b.SetCredentials(r.Context(), id, req, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"repositoryId": id, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

// checkBackupKey reads the key as the recovery sheet has it, opens the canary and one object with it, and keeps nothing of it.
func (s *Server) checkBackupKey(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("repositoryId")
	if p := pp.err(); p != nil {
		return p
	}
	c.addDetails(map[string]any{"repositoryId": id})
	var req struct {
		Key string `json:"key"`
	}
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	out, err := b.CheckKey(r.Context(), id, req.Key)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) expireBackups(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("repositoryId")
	dry := pp.boolQuery("dryRun")
	if p := pp.err(); p != nil {
		return p
	}
	dryRun := dry != nil && *dry
	c.addDetails(map[string]any{"repositoryId": id, "dryRun": dryRun})
	plan, t, err := b.ExpireBackups(r.Context(), id, dryRun, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	if dryRun {
		s.writeJSON(w, r, http.StatusOK, plan)
		return nil
	}
	c.addDetails(map[string]any{"repositoryId": id, "dryRun": false, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) startBackupRun(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	var req service.RunRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	c.addDetails(map[string]any{"kind": req.Kind, "groups": req.Groups, "fallbackToFull": req.FallbackToFull})
	t, err := b.StartRun(r.Context(), req, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"kind": req.Kind, "groups": req.Groups, "fallbackToFull": req.FallbackToFull, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

// verifyLevels maps the words of the contract to the levels of the engine.
var verifyLevels = map[string]engine.VerifyLevel{"repository": engine.VerifyRepository, "restore": engine.VerifyRestore, "full": engine.VerifyCombined}

func (s *Server) verifyBackup(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("backupId")
	if p := pp.err(); p != nil {
		return p
	}
	var req struct {
		Level string `json:"level"`
	}
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	level, ok := verifyLevels[req.Level]
	if !ok {
		return problem.Validation("The level of a verification is repository, restore or full.", problem.FieldError{Field: "/level", Message: "the level of a verification is repository, restore or full", Code: "invalid"})
	}
	c.addDetails(map[string]any{"backupId": id, "level": req.Level})
	t, err := b.StartVerify(r.Context(), id, int(level), c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"backupId": id, "level": req.Level, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) listBackupSchedules(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Schedules(r.Context(), pg.Limit, pg.Cursor)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getBackupSchedule(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("scheduleId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Schedule(r.Context(), id)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) createBackupSchedule(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	var req service.ScheduleRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	out, err := b.CreateSchedule(r.Context(), req, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"name": req.Name, "kind": req.Kind})
	s.writeJSON(w, r, http.StatusCreated, out)
	return nil
}

func (s *Server) updateBackupSchedule(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("scheduleId")
	if p := pp.err(); p != nil {
		return p
	}
	var req service.ScheduleRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	out, err := b.UpdateSchedule(r.Context(), id, req, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"scheduleId": id, "name": req.Name, "kind": req.Kind})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) deleteBackupSchedule(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("scheduleId")
	if p := pp.err(); p != nil {
		return p
	}
	if err := b.DeleteSchedule(r.Context(), id); err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"scheduleId": id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) deleteBackupRepository(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("repositoryId")
	if p := pp.err(); p != nil {
		return p
	}
	if err := b.DeleteRepository(r.Context(), id, c.session.Username); err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"repositoryId": id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) listBackupRuns(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Runs(r.Context(), pg.Limit, pg.Cursor)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getBackupRun(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("runId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.Run(r.Context(), id)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listRestorePoints(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.RestorePoints(r.Context(), pg.Limit, pg.Cursor)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getRestorePoint(_ *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("restorePointId")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := b.RestorePoint(r.Context(), id)
	if err != nil {
		return backupProblem(err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) createRestorePoint(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	var req service.PointRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	c.addDetails(map[string]any{"repositoryId": req.RepositoryID})
	t, err := b.StartRestorePoint(r.Context(), req, "manual", 0, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"repositoryId": req.RepositoryID, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) rebuildBackupCatalog(c *call, w http.ResponseWriter, r *http.Request) error {
	b, err := s.needBackup()
	if err != nil {
		return err
	}
	var req service.PointRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	c.addDetails(map[string]any{"repositoryId": req.RepositoryID})
	t, err := b.StartCatalogRebuild(r.Context(), req.RepositoryID, c.session.Username)
	if err != nil {
		return backupProblem(err)
	}
	c.addDetails(map[string]any{"repositoryId": req.RepositoryID, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

// restoreRefusal maps a refusal of the planner to its problem: archive_gap and topology_changed are 409, the others 422 target_not_allowed (a request that no backup can
// serve is a target that is not allowed).
func restoreRefusal(r *restoreplan.Refusal) error {
	switch r.Code {
	case restoreplan.CodeArchiveGap:
		return problem.New(problem.ArchiveGap, r.Text)
	case restoreplan.CodeTopologyChanged:
		return problem.New(problem.TopologyChanged, r.Text)
	case restoreplan.CodeScratchNoRoom:
		return problem.New(problem.ScratchNoRoom, r.Text)
	case restoreplan.CodeEngineMajorMismatch:
		return problem.New(problem.EngineMajorMismatch, r.Text)
	}
	return problem.New(problem.TargetNotAllowed, r.Text)
}

// fieldPointer is the JSON Pointer of a body property that the service names as "confirm.word" or "s3/region" (a query parameter, which the contract names without a slash, stays as it is).
func fieldPointer(f string) string {
	switch {
	case f == "cursor" || f == "limit":
		return f
	case strings.HasPrefix(f, "/"):
		return f
	}
	return "/" + strings.ReplaceAll(f, ".", "/")
}

var machineCodeRE = regexp.MustCompile(`^([a-z][a-z0-9]*(?:_[a-z0-9]+)+):\s+`)

// splitMachineCode takes the machine code off the front of a message ("repository_plain_directory_not_acknowledged: /srv/x is not a mount point"): the code goes to the code
// of the field error and the sentence stays the message. A message that has none is "invalid".
func splitMachineCode(m string) (code, msg string) {
	if loc := machineCodeRE.FindStringSubmatchIndex(m); loc != nil {
		return m[loc[2]:loc[3]], m[loc[1]:]
	}
	return "invalid", m
}
