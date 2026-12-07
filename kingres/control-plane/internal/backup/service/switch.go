// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/walallowance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The switch-on and the switch-off (contract 0.49.0: enableBackup and disableBackup). The service checks what it can answer at once, with the servers asked for what they need,
// and starts the task; the task checks the same again before it writes anything, because time has passed.

// RequirementError is 409 server_requirement_missing: a server lacks what the feature needs; nothing was written.
type RequirementError struct{ Problems []string }

func (e *RequirementError) Error() string {
	return "a server cannot take part: " + strings.Join(e.Problems, "; ")
}

// WalChoiceError is 409 wal_device_choice_required: the servers whose WAL is on the shared device and for which no choice was made.
type WalChoiceError struct{ Servers []string }

func (e *WalChoiceError) Error() string {
	return "the WAL of " + strings.Join(e.Servers, ", ") + " is on the shared WAL device: choose an exit level or acknowledge the risk for each of them"
}

// WalTooSmallError is 409 wal_device_too_small: the shared WAL device of a server has not the room for the archive backlog (design 9.4a, rule 1).
type WalTooSmallError struct{ Shortfalls []walallowance.Shortfall }

func (e *WalTooSmallError) Error() string {
	return "the shared WAL device is too small for the archive backlog: " + jobs.WalShortfallText(e.Shortfalls)
}

// WalDevicePolicy is the choice for one server whose WAL is on the shared WAL device.
type WalDevicePolicy struct {
	ServerID                string `json:"serverId"`
	AutoAbandonPercent      *int   `json:"autoAbandonPercent"`
	AcknowledgeSharedDevice bool   `json:"acknowledgeSharedDevice"`
}

// EnableRequest is the body of enableBackup.
type EnableRequest struct {
	RepositoryID         *int64                   `json:"repositoryId"`
	AcknowledgeReload    bool                     `json:"acknowledgeReload"`
	RestorePointSchedule *jobs.RestorePointChoice `json:"restorePointSchedule"`
	WalDevicePolicy      []WalDevicePolicy        `json:"walDevicePolicy"`
}

// DisableRequest is the body of disableBackup.
type DisableRequest struct {
	Confirm               string `json:"confirm"`
	AcknowledgeChainBreak bool   `json:"acknowledgeChainBreak"`
}

func (s *Service) needSwitch() error {
	if err := s.needTasks(); err != nil {
		return err
	}
	if s.Switch == nil {
		return fmt.Errorf("%w: this server cannot reach the other servers", ErrUnsupported)
	}
	return nil
}

// chooseRepository is the repository named, else the default, else the only one. Unlike a run it accepts a repository that is not ready: the switch-on probes it.
func chooseRepository(ctx context.Context, c *pgx.Conn, id *int64) (catalog.Repository, error) {
	repos, err := catalog.ListRepositories(ctx, c)
	if err != nil {
		return catalog.Repository{}, err
	}
	var live []catalog.Repository
	for _, r := range repos {
		if r.State != "retired" {
			live = append(live, r)
		}
	}
	if id != nil {
		for _, r := range live {
			if r.ID == *id {
				return r, nil
			}
		}
		return catalog.Repository{}, ErrNotFound
	}
	for _, r := range live {
		if r.ClusterDefault {
			return r, nil
		}
	}
	if len(live) == 1 {
		return live[0], nil
	}
	return catalog.Repository{}, &ValidationError{"repositoryId", "the cluster has no default repository: name one (a repository is made first, createBackupRepository)"}
}

// ValidateEnable checks the body of enableBackup that needs no server and returns the restore point choice and the level of the automatic exit (0 when none is chosen) and
// the choices by server.
func ValidateEnable(req EnableRequest) (jobs.RestorePointChoice, int, map[string]WalDevicePolicy, error) {
	if !req.AcknowledgeReload {
		return jobs.RestorePointChoice{}, 0, nil, &ValidationError{"acknowledgeReload", "acknowledgeReload must be true: every instance is reloaded (none is restarted)"}
	}
	if req.RestorePointSchedule == nil {
		return jobs.RestorePointChoice{}, 0, nil, &ValidationError{"restorePointSchedule", "the restore points the site wants are chosen at the switch-on (aroundBackupsOnly or interval): there is no default"}
	}
	rp := *req.RestorePointSchedule
	switch rp.Mode {
	case "aroundBackupsOnly":
		if rp.EveryMinutes != 0 {
			return rp, 0, nil, &ValidationError{"restorePointSchedule.everyMinutes", "everyMinutes belongs to the mode interval"}
		}
	case "interval":
		if _, err := jobs.CronOfInterval(rp.EveryMinutes); err != nil {
			return rp, 0, nil, &ValidationError{"restorePointSchedule.everyMinutes", err.Error()}
		}
	default:
		return rp, 0, nil, &ValidationError{"restorePointSchedule.mode", "the mode is aroundBackupsOnly or interval"}
	}
	policy := map[string]WalDevicePolicy{}
	level := 0
	for i, p := range req.WalDevicePolicy {
		field := fmt.Sprintf("walDevicePolicy[%d]", i)
		if p.ServerID == "" {
			return rp, 0, nil, &ValidationError{field + ".serverId", "name the server"}
		}
		if _, dup := policy[p.ServerID]; dup {
			return rp, 0, nil, &ValidationError{field + ".serverId", "one choice for each server"}
		}
		if (p.AutoAbandonPercent != nil) == p.AcknowledgeSharedDevice {
			return rp, 0, nil, &ValidationError{field, "give either autoAbandonPercent or acknowledgeSharedDevice true"}
		}
		if p.AutoAbandonPercent != nil {
			if *p.AutoAbandonPercent < 50 || *p.AutoAbandonPercent > 95 {
				return rp, 0, nil, &ValidationError{field + ".autoAbandonPercent", "the level is 50 to 95 percent of the WAL device"}
			}
			if level == 0 || *p.AutoAbandonPercent < level {
				level = *p.AutoAbandonPercent
			}
		}
		policy[p.ServerID] = p
	}
	return rp, level, policy, nil
}

// StartEnable validates the request, asks every server whether it can take part and starts the task backup.enable. It may be called again after a task that failed half way:
// every step of the task can be repeated.
func (s *Service) StartEnable(ctx context.Context, req EnableRequest, actor string) (task.Task, error) {
	rp, level, policy, err := ValidateEnable(req)
	if err != nil {
		return task.Task{}, err
	}
	if err := s.needSwitch(); err != nil {
		return task.Task{}, err
	}
	var repoID int64
	if err := s.Sys(ctx, func(c *pgx.Conn) error {
		r, err := chooseRepository(ctx, c, req.RepositoryID)
		repoID = r.ID
		if err == nil && r.SheetUnchecked() {
			return fmt.Errorf("%w: %s holds the key of the repository, and after the loss of the cluster the printed sheet is the only copy: check it (checkBackupKey) before backup is switched on", ErrKeySheetUnchecked, r.Name)
		}
		return err
	}); err != nil {
		return task.Task{}, err
	}
	servers, err := s.Topology.Servers(ctx)
	if err != nil {
		return task.Task{}, fmt.Errorf("reading the servers of the cluster: %w", err)
	}
	checks, err := jobs.CheckServers(ctx, s.Switch, servers)
	if err != nil {
		return task.Task{}, err
	}
	if probs := jobs.RequirementProblems(checks); len(probs) > 0 {
		return task.Task{}, &RequirementError{Problems: probs}
	}
	var segments int
	if err := s.Sys(ctx, func(c *pgx.Conn) error {
		st, err := catalog.LoadSettings(ctx, c)
		segments = st.Archive.WalAllowanceSegment
		return err
	}); err != nil {
		return task.Task{}, err
	}
	if short := jobs.WalShortfalls(checks, segments); len(short) > 0 {
		return task.Task{}, &WalTooSmallError{Shortfalls: short}
	}
	var need []string
	for _, c := range checks {
		if _, ok := policy[c.Server]; c.SharedWALDevice && !ok {
			need = append(need, c.Server)
		}
	}
	if len(need) > 0 {
		sort.Strings(need)
		return task.Task{}, &WalChoiceError{Servers: need}
	}
	in := jobs.EnableInput{RepositoryID: repoID, RestorePoints: rp, AutoAbandonPercent: level}
	return s.Tasks.Start(ctx, jobs.KindEnable, jobs.SubjectSwitch, jobs.SwitchSubjectID, in, actor)
}

// StartDisable starts the task backup.disable.
func (s *Service) StartDisable(ctx context.Context, req DisableRequest, actor string) (task.Task, error) {
	if req.Confirm != "disable" {
		return task.Task{}, &ValidationError{"confirm", "type disable to confirm"}
	}
	if !req.AcknowledgeChainBreak {
		return task.Task{}, &ValidationError{"acknowledgeChainBreak", "acknowledgeChainBreak must be true: the chain of every lineage is broken and the next backup is a full one"}
	}
	if err := s.needSwitch(); err != nil {
		return task.Task{}, err
	}
	if err := s.Sys(ctx, func(c *pgx.Conn) error { return s.enabled(ctx, c) }); err != nil {
		return task.Task{}, err
	}
	return s.Tasks.Start(ctx, jobs.KindDisable, jobs.SubjectSwitch, jobs.SwitchSubjectID, struct{}{}, actor)
}
