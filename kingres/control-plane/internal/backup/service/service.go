// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package service answers the operations of the Backup tag that read the catalogue and change the settings and the repositories (contract 0.49.0): the overview, the
// settings, the repositories, the archive, the lineages and the backups. It runs on the server that holds the system database, takes its connection from a function, and
// returns plain values that the HTTP layer writes as the contract says. The operations that start a task (probe, expire, run) are not here.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
)

// Errors that the HTTP layer maps to problems.
var (
	// ErrDisabled is 409 backup_disabled: the feature is off.
	ErrDisabled = errors.New("backup is not switched on")
	// ErrNotFound is 404.
	ErrNotFound = errors.New("not found")
	// ErrUnsupported is 422 unsupported_operation.
	ErrUnsupported = errors.New("not available in this release")
	// ErrOnDataDisk is 409 repository_on_data_disk: the repository is on the file system of the instances and the administrator did not acknowledge it.
	ErrOnDataDisk = errors.New("the repository is on the file system of the instances")
	// ErrConflict is 409 already_exists.
	ErrConflict = errors.New("already exists")
	// ErrRepositoryFull is 409 repository_full: the room of a directory repository is under repository.fullPercentFree, so no new backup is started (the archive is not
	// refused: it is what must not be lost).
	ErrRepositoryFull = errors.New("the repository is full")
)

// ArchiveWaitingError is 409 backup_archive_waiting: a backup run was asked for while instances still wait for the restart that switches archive_mode on. A run in that state
// would copy the data and then wait for WAL segments that no instance can archive (until its own deadline, which ends it as wal_missing), so none is started (issue 114).
type ArchiveWaitingError struct{ Instances []restartcard.Step }

func (e *ArchiveWaitingError) Error() string {
	parts := make([]string, len(e.Instances))
	for i, st := range e.Instances {
		parts[i] = fmt.Sprintf("instance %d (%s, group %d) on server %s", st.Instance, st.Role, st.Group, st.ServerID)
	}
	return "WAL archiving is waiting for a restart of " + strings.Join(parts, ", ") + ": a backup needs the archive, so restart them first (Backup page, restart card, or POST /api/v1/config/restarts with restartPendingInstances), then start the backup"
}

// waitingInstances are the instances of the card whose archive_mode still waits for a restart.
func waitingInstances(card restartcard.Card) []restartcard.Step {
	out := []restartcard.Step{}
	for _, st := range card.Steps {
		if st.ArchiveWaiting {
			out = append(out, st)
		}
	}
	return out
}

// RunReadiness is "runReadiness" of the overview: whether a backup run can be started now and, when it cannot, why. Today the one reason is archiveWaitingForRestart.
func RunReadiness(card restartcard.Card) map[string]any {
	w := waitingInstances(card)
	if !card.Needed || len(w) == 0 {
		return map[string]any{"ready": true, "instances": []restartcard.Step{}}
	}
	return map[string]any{"ready": false, "reason": "archiveWaitingForRestart", "detail": (&ArchiveWaitingError{Instances: w}).Error(), "instances": w}
}

// archiveWaiting reads the restart card from the readings that are fresh and returns the error that a run is refused with while an instance waits for the archive restart.
func archiveWaiting(ctx context.Context, c *pgx.Conn) error {
	readings, err := catalog.LoadReadings(ctx, c)
	if err != nil {
		return err
	}
	card := restartcard.Build(catalog.CurrentItems(readings, time.Now()))
	if w := waitingInstances(card); card.Needed && len(w) > 0 {
		return &ArchiveWaitingError{Instances: w}
	}
	return nil
}

// ValidationError is 400 validation_failed with one message.
type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

// ValidationErrors is 400 validation_failed with a message for each field that is wrong, so that a request is corrected once and not once for each of its mistakes. A request
// with one mistake is the ValidationError itself (see validationOf).
type ValidationErrors struct{ Items []*ValidationError }

func (e *ValidationErrors) Error() string {
	parts := make([]string, len(e.Items))
	for i, it := range e.Items {
		parts[i] = it.Error()
	}
	return strings.Join(parts, "; ")
}

// validationOf is nil for no mistake, the ValidationError for one, and the ValidationErrors for several.
func validationOf(items []*ValidationError) error {
	switch len(items) {
	case 0:
		return nil
	case 1:
		return items[0]
	}
	return &ValidationErrors{Items: items}
}

// asValidation returns the mistakes that err holds when it is a ValidationError or ValidationErrors; for any other error it returns nil and false.
func asValidation(err error) ([]*ValidationError, bool) {
	var vs *ValidationErrors
	if errors.As(err, &vs) {
		return vs.Items, true
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		return []*ValidationError{ve}, true
	}
	return nil, false
}

// Service is the read and settings side of backup and restore.
type Service struct {
	// Sys runs f on a connection to the system database.
	Sys func(ctx context.Context, f func(c *pgx.Conn) error) error
	// Engine reads the archive of a repository.
	Engine *native.Engine
	// ClusterID is written in the identity file of a new repository; DataDir is the data directory of kingresd, below which a directory repository must lie.
	ClusterID func() string
	DataDir   string
	// Tasks starts the tasks of the operations that start one (probe, expire, run, verify); Topology says which servers there are and where the primaries run. Both are
	// nil on a server that cannot start tasks, and the operations then answer unsupported_operation.
	Tasks    TaskStarter
	Topology jobs.Topology
	// Switch asks every server to check, stage and switch off the archive (the switch-on and the switch-off); nil on a server that cannot.
	Switch jobs.SwitchPeers
	// Live reads the live cluster for the checks of a restore (a name that is taken); ServerID names this server in a plan.
	Live     Live
	ServerID string
	// Distributed lists the distributed tables ("schema.table") that a database has now; nil on a server that cannot tell. It lets the plan of a table or a database restore
	// refuse what the run would refuse (a distributed table is not restored by a logical load). A database that is gone or cannot be read gives none.
	Distributed func(ctx context.Context, database string) ([]string, error)
	// ClusterName gives the name of the cluster that a cluster restore asks to be typed (nil: not checked).
	ClusterName func() string
	// RestorePeers reaches the other servers for the takeover of a restore (the journals they hold); nil on a server that cannot.
	RestorePeers jobs.RestorePeers
	// LeaderTerm is the term of this server as the manager leader, which fences the calls of a takeover (the servers take them from the leader with its fence only).
	LeaderTerm func() (int64, bool)
	// OnSettings is called after a change of the settings was committed (the compression, the deadline of the helper, the push parallelism and the floor of free room reach
	// the servers through it); nil does nothing. A failure is the caller's to log: the settings are saved whatever it does.
	OnSettings func(ctx context.Context, st settings.Settings)
	// Creds writes the keys of the repositories to every server through the shared credential store (the leader only: the operations that write forward there); Source reads them
	// on this server with the binding of the place they are used for. Both are nil on a server without the store.
	Creds  Secrets
	Source repocreds.Source
}

// Page is a page of items and the cursor of the next one ("" when there is none).
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"nextCursor"`
}

func page[T any](all []T, limit int, cursor string) (Page[T], error) {
	off := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return Page[T]{}, &ValidationError{"cursor", "the cursor is not one that this server gave"}
		}
		off = n
	}
	if limit <= 0 {
		limit = 50
	}
	if off > len(all) {
		off = len(all)
	}
	end := off + limit
	p := Page[T]{Items: []T{}}
	if end < len(all) {
		next := strconv.Itoa(end)
		p.NextCursor = &next
	} else {
		end = len(all)
	}
	p.Items = append(p.Items, all[off:end]...)
	return p, nil
}

func (s *Service) enabled(ctx context.Context, c *pgx.Conn) error {
	on, err := catalog.Enabled(ctx, c)
	if err != nil {
		return err
	}
	if !on {
		return ErrDisabled
	}
	return nil
}

// Overview is the answer of getBackupOverview: while the feature is off only the two flags.
func (s *Service) Overview(ctx context.Context) (map[string]any, error) {
	out := map[string]any{"enabled": false, "paused": false}
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		on, err := catalog.Enabled(ctx, c)
		if err != nil {
			return err
		}
		if !on {
			return nil
		}
		paused, err := catalog.Paused(ctx, c)
		if err != nil {
			return err
		}
		repos, err := catalog.ListRepositories(ctx, c)
		if err != nil {
			return err
		}
		items := []map[string]any{}
		for _, r := range repos {
			items = append(items, map[string]any{"id": r.ID, "name": r.Name, "state": r.State})
		}
		// what the instances wait for, as the servers last said it (design 9.3): the card is made from the readings that are fresh
		readings, err := catalog.LoadReadings(ctx, c)
		if err != nil {
			return err
		}
		card := restartcard.Build(catalog.CurrentItems(readings, time.Now()))
		state := "active"
		if card.Needed {
			state = "waitingForRestart"
		}
		out["enabled"], out["paused"], out["repositories"] = true, paused, items
		out["archiving"] = map[string]any{"state": state, "restart": card}
		out["runReadiness"] = RunReadiness(card)
		return nil
	})
	return out, err
}

// Settings reads the document of the settings (it works while the feature is off).
func (s *Service) Settings(ctx context.Context) (settings.Settings, error) {
	var st settings.Settings
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		st, err = catalog.LoadSettings(ctx, c)
		return err
	})
	return st, err
}

// UpdateSettings applies a partial document and returns the document after the change. A value out of its range, an unknown name or a combination that is not allowed is
// a ValidationError.
func (s *Service) UpdateSettings(ctx context.Context, patch []byte) (settings.Settings, error) {
	var st settings.Settings
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		st, err = catalog.RepairSettings(ctx, tx, patch)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if err == nil && s.OnSettings != nil {
		s.OnSettings(ctx, st)
	}
	return st, settingsValidation(err)
}

// settingsValidation turns what the settings say about a refused document into the ValidationError of the request: every refused value is a mistake of its own, named by
// its setting; an unknown name is one mistake. Any other error is returned as it is.
func settingsValidation(err error) error {
	if errors.Is(err, catalog.ErrStoredSettingsInvalid) {
		return err // the stored document is wrong, not the request: the handler answers 422 backup_setting_conflict
	}
	var ve *settings.ValidationError
	if errors.As(err, &ve) {
		items := make([]*ValidationError, 0, len(ve.Problems))
		for _, p := range ve.Problems {
			items = append(items, &ValidationError{p.Field, p.Reason})
		}
		if len(items) == 0 {
			items = append(items, &ValidationError{"settings", err.Error()})
		}
		return validationOf(items)
	}
	if errors.Is(err, settings.ErrUnknownField) {
		return &ValidationError{"settings", err.Error()}
	}
	return err
}

// repositoryJSON is the shape of BackupRepository: no field holds a secret.
func repositoryJSON(r catalog.Repository) map[string]any {
	out := map[string]any{"id": r.ID, "name": r.Name, "kind": r.Kind, "state": r.State, "encryption": "none"}
	var cfg struct {
		Directory string              `json:"directory"`
		Warnings  []string            `json:"warnings"`
		S3        *storeopen.S3Config `json:"s3"`
	}
	_ = json.Unmarshal(r.Config, &cfg)
	if cfg.Directory != "" {
		out["directory"] = cfg.Directory
	}
	if cfg.S3 != nil {
		out["s3"] = cfg.S3
	}
	if len(cfg.Warnings) > 0 {
		out["warnings"] = cfg.Warnings
	}
	var enc struct {
		Mode string `json:"mode"`
	}
	if json.Unmarshal(r.Encryption, &enc) == nil && enc.Mode != "" {
		out["encryption"] = enc.Mode
	}
	if r.Kind == "s3" || out["encryption"] != "none" {
		out["credentials"], out["credentialsMissing"] = credentialsJSON(r)
	}
	if out["encryption"] == engine.EncryptionPublicKey {
		w, _ := out["warnings"].([]string)
		out["warnings"] = append(append([]string(nil), w...), "It is "+publicKeyNotice+".")
	}
	if r.KeySheetCheckedAt != nil {
		out["keySheetCheckedAt"] = r.KeySheetCheckedAt.UTC().Format(time.RFC3339)
	}
	if r.StateDetail != "" {
		out["stateDetail"] = r.StateDetail
	}
	if r.Identity != "" {
		out["identity"] = r.Identity
	}
	if r.LastProbeAt != nil {
		out["lastProbeAt"] = r.LastProbeAt.UTC().Format(time.RFC3339)
	}
	if probe := lastProbeJSON(r.LastProbe); probe != nil {
		out["lastProbe"] = probe
	}
	return out
}

// lastProbeJSON is the "lastProbe" of BackupRepository: an array with one entry per server (serverId, ok, steps and the measured rates). The catalog keeps the whole
// probe document ({at, ok, servers: [...]}) in last_probe; the answer is the list of its servers, as the contract says (the console iterated the document and failed).
// nil when nothing was recorded.
func lastProbeJSON(raw json.RawMessage) []map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var doc struct {
		Servers []struct {
			Server           string          `json:"server"`
			OK               bool            `json:"ok"`
			Steps            json.RawMessage `json:"steps"`
			WriteBytesPerSec float64         `json:"writeBytesPerSec"`
			ReadBytesPerSec  float64         `json:"readBytesPerSec"`
		} `json:"servers"`
	}
	if json.Unmarshal(raw, &doc) != nil || len(doc.Servers) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(doc.Servers))
	for _, s := range doc.Servers {
		steps := []any{}
		if len(s.Steps) > 0 {
			_ = json.Unmarshal(s.Steps, &steps)
		}
		e := map[string]any{"serverId": s.Server, "ok": s.OK, "steps": steps}
		if s.WriteBytesPerSec > 0 {
			e["writeBytesPerSecond"] = s.WriteBytesPerSec
		}
		if s.ReadBytesPerSec > 0 {
			e["readBytesPerSecond"] = s.ReadBytesPerSec
		}
		out = append(out, e)
	}
	return out
}

// credentialsJSON is what the repository shows of its keys: the number of changes, who changed them and when, and what each server holds as the last
// task that sent them found it; and whether any server lacks them (no server list yet, or one that is not ok, or no keys at all for a repository that needs them).
func credentialsJSON(r catalog.Repository) (map[string]any, bool) {
	servers := []map[string]any{}
	var held []jobs.CredentialServer
	_ = json.Unmarshal(r.CredServers, &held)
	missing := r.CredGeneration == 0 || len(held) == 0
	for _, h := range held {
		servers = append(servers, map[string]any{"serverId": h.ServerID, "state": h.State})
		if h.State != "ok" {
			missing = true
		}
	}
	out := map[string]any{"generation": r.CredGeneration, "servers": servers}
	if r.CredChangedBy != "" {
		out["changedBy"] = r.CredChangedBy
	}
	if r.CredChangedAt != nil {
		out["changedAt"] = r.CredChangedAt.UTC().Format(time.RFC3339)
	}
	return out, missing
}

// Repositories lists the repositories.
func (s *Service) Repositories(ctx context.Context, limit int, cursor string) (Page[map[string]any], error) {
	var all []map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		repos, err := catalog.ListRepositories(ctx, c)
		for _, r := range repos {
			all = append(all, repositoryJSON(r))
		}
		return err
	})
	if err != nil {
		return Page[map[string]any]{}, err
	}
	return page(all, limit, cursor)
}

// Repository reads one repository.
func (s *Service) Repository(ctx context.Context, id int64) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		r, err := catalog.GetRepository(ctx, c, id)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		out = repositoryJSON(r)
		return err
	})
	return out, err
}

// Lineages lists the lineages.
func (s *Service) Lineages(ctx context.Context, limit int, cursor string) (Page[map[string]any], error) {
	var all []map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		ls, err := catalog.ListLineages(ctx, c)
		for _, l := range ls {
			all = append(all, map[string]any{"id": l.ID, "repositoryId": l.RepositoryID, "groupId": l.GroupID, "systemIdentifier": l.SystemIdentifier, "state": l.State})
		}
		return err
	})
	if err != nil {
		return Page[map[string]any]{}, err
	}
	return page(all, limit, cursor)
}

func backupJSON(b catalog.Backup) map[string]any {
	out := map[string]any{"id": b.ID, "lineageId": b.LineageID, "label": b.Label, "kind": b.Kind, "state": b.State, "pgMajor": b.PGMajor, "sizeBytes": b.SizeBytes,
		"storedBytes": b.StoredBytes, "files": b.Files, "runId": b.RunID, "parentLabel": b.ParentLabel, "timeline": b.Timeline, "startLsn": b.StartLSN, "endLsn": b.EndLSN}
	return out
}

// Backups lists the backups, newest first.
func (s *Service) Backups(ctx context.Context, f catalog.BackupFilter, limit int, cursor string) (Page[map[string]any], error) {
	var all []map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		bs, err := catalog.ListAllBackups(ctx, c, f)
		for _, b := range bs {
			all = append(all, backupJSON(b))
		}
		return err
	})
	if err != nil {
		return Page[map[string]any]{}, err
	}
	return page(all, limit, cursor)
}

// Backup reads one backup.
func (s *Service) Backup(ctx context.Context, id int64) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		b, err := catalog.GetBackup(ctx, c, id)
		if errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		}
		out = backupJSON(b)
		return err
	})
	return out, err
}

// lineageOf is the lineage as this server's engine opens it: the repository comes from engineRepo, so an S3 repository keeps its endpoint, region, bucket and the
// references of its secrets (issue 74: a rebuild from the directory alone made the archive status refuse every S3 repository).
func (s *Service) lineageOf(r catalog.Repository, l catalog.Lineage) (engine.Lineage, error) {
	er, err := s.engineRepo(r)
	if err != nil {
		return engine.Lineage{}, err
	}
	return engine.Lineage{Repository: er, GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier}, nil
}

// Archive reads, for every lineage, what the archive of its repository holds.
func (s *Service) Archive(ctx context.Context) (map[string]any, error) {
	lineages := []map[string]any{}
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		ls, err := catalog.ListLineages(ctx, c)
		if err != nil {
			return err
		}
		repos, err := catalog.ListRepositories(ctx, c)
		if err != nil {
			return err
		}
		byID := map[int64]catalog.Repository{}
		for _, r := range repos {
			byID[r.ID] = r
		}
		for _, l := range ls {
			r, ok := byID[l.RepositoryID]
			if !ok {
				continue
			}
			lin, err := s.lineageOf(r, l)
			if err != nil {
				return fmt.Errorf("the archive of lineage %d: %w", l.ID, err)
			}
			st, err := s.Engine.ArchiveStatus(ctx, lin)
			if err != nil {
				return fmt.Errorf("the archive of lineage %d: %w", l.ID, err)
			}
			tls := []map[string]any{}
			for _, t := range st.Timelines {
				tl := map[string]any{"timeline": t.Timeline, "first": t.First, "last": t.Last, "count": t.Count}
				if len(t.Gaps) > 0 {
					tl["gaps"] = t.Gaps
				}
				tls = append(tls, tl)
			}
			e := map[string]any{"lineageId": l.ID, "groupId": l.GroupID, "hasGap": st.HasGap, "timelines": tls}
			if st.LastArchived != "" {
				e["lastArchived"] = st.LastArchived
			}
			lineages = append(lineages, e)
		}
		return nil
	})
	return map[string]any{"lineages": lineages}, err
}

// DataDiskRule is the rule of design 8.3: a repository on the file system of the instances is a copy beside the original, no backup against the loss of the disk, so it is
// refused unless the administrator acknowledged it; the warning stays on the repository and is shown in red. The directory must lie below the data directory (the only
// place the service may write), and that is why the file system is compared and not the path.
func DataDiskRule(w []repo.Warning, acknowledged bool) ([]string, error) {
	var out []string
	for _, x := range w {
		out = append(out, x.Code)
		if x.Code == repo.WarnOnDataDisk && !acknowledged {
			return nil, fmt.Errorf("%w: confirm with acknowledgePlainDirectory that a copy beside the original is understood", ErrOnDataDisk)
		}
	}
	return out, nil
}
