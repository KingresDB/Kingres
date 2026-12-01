// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package service answers the operations of the Backup tag that read the catalogue and change the settings and the repositories (contract 0.42.0): the overview, the
// settings, the repositories, the archive, the lineages and the backups. It runs on the server that holds the system database, takes its connection from a function, and
// returns plain values that the HTTP layer writes as the contract says. The operations that start a task (probe, expire, run) are not here.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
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
)

// ValidationError is 400 validation_failed with one message.
type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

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
	// ClusterName gives the name of the cluster that a cluster restore asks to be typed (nil: not checked).
	ClusterName func() string
	// RestorePeers reaches the other servers for the takeover of a restore (the journals they hold); nil on a server that cannot.
	RestorePeers jobs.RestorePeers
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
		st, err = catalog.PatchSettings(ctx, tx, patch)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	var ve *settings.ValidationError
	if errors.As(err, &ve) || errors.Is(err, settings.ErrUnknownField) {
		return st, &ValidationError{"settings", err.Error()}
	}
	return st, err
}

// repositoryJSON is the shape of BackupRepository: no field holds a secret.
func repositoryJSON(r catalog.Repository) map[string]any {
	out := map[string]any{"id": r.ID, "name": r.Name, "kind": r.Kind, "state": r.State, "encryption": "none"}
	var cfg struct {
		Directory string   `json:"directory"`
		Warnings  []string `json:"warnings"`
	}
	_ = json.Unmarshal(r.Config, &cfg)
	if cfg.Directory != "" {
		out["directory"] = cfg.Directory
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
	if r.StateDetail != "" {
		out["stateDetail"] = r.StateDetail
	}
	if r.Identity != "" {
		out["identity"] = r.Identity
	}
	if r.LastProbeAt != nil {
		out["lastProbeAt"] = r.LastProbeAt.UTC().Format(time.RFC3339)
	}
	if len(r.LastProbe) > 0 {
		var probe any
		if json.Unmarshal(r.LastProbe, &probe) == nil && probe != nil {
			out["lastProbe"] = probe
		}
	}
	return out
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

// CreateRepositoryRequest is the body of createBackupRepository.
type CreateRepositoryRequest struct {
	Name                      string `json:"name"`
	Kind                      string `json:"kind"`
	Directory                 string `json:"directory"`
	AcknowledgePlainDirectory bool   `json:"acknowledgePlainDirectory"`
	Encryption                string `json:"encryption"`
}

// CreateRepository adds a repository of the kind directory: the directory must lie below the data directory (the only place the service may write, K5), is checked as
// a directory (design 8.3) and gets its identity file, which names this cluster (R5). The repository is `new` until it has been probed.
func (s *Service) CreateRepository(ctx context.Context, req CreateRepositoryRequest, actor string) (map[string]any, error) {
	if req.Kind == "s3" {
		return nil, fmt.Errorf("%w: an S3 repository", ErrUnsupported)
	}
	if req.Kind != "directory" {
		return nil, &ValidationError{"kind", "the kind of a repository is directory in this release"}
	}
	if req.Encryption != "" && req.Encryption != engine.EncryptionNone {
		return nil, fmt.Errorf("%w: encryption %q", ErrUnsupported, req.Encryption)
	}
	dir := filepath.Clean(req.Directory)
	if !filepath.IsAbs(dir) || strings.Contains(req.Directory, "..") {
		return nil, &ValidationError{"directory", "the directory is not an absolute path without .."}
	}
	rel, err := filepath.Rel(filepath.Clean(s.DataDir), dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return nil, &ValidationError{"directory", "the directory must lie below the data directory of kingresd, the only place the service may write"}
	}
	var out map[string]any
	err = s.Sys(ctx, func(c *pgx.Conn) error {
		eng := engine.Repository{Name: req.Name, Kind: "directory", Directory: dir, Base: filepath.Clean(s.DataDir), AcknowledgePlainDirectory: req.AcknowledgePlainDirectory,
			ClusterID: s.ClusterID(), Encryption: engine.EncryptionNone, DataPaths: []string{filepath.Join(s.DataDir, "instances")}}
		rep, err := repo.CheckDirectory(repo.DirCheck{Path: dir, Base: eng.Base, DataPaths: eng.DataPaths, AcknowledgePlainDirectory: req.AcknowledgePlainDirectory})
		if err != nil {
			return &ValidationError{"directory", err.Error()}
		}
		warnings, err := DataDiskRule(rep.Warnings, req.AcknowledgePlainDirectory)
		if err != nil {
			return err
		}
		if err := s.Engine.RepositoryInit(ctx, eng, engine.Identity{ClusterID: s.ClusterID()}); err != nil {
			return &ValidationError{"directory", err.Error()}
		}
		cfg, _ := json.Marshal(map[string]any{"directory": dir, "base": eng.Base, "warnings": warnings, "acknowledgePlainDirectory": req.AcknowledgePlainDirectory})
		r, err := catalog.CreateRepository(ctx, c, req.Name, "directory", cfg, nil, s.ClusterID(), actor)
		if err != nil {
			if strings.Contains(err.Error(), "backup_repository_name") || strings.Contains(err.Error(), "23505") {
				return fmt.Errorf("%w: a repository is called %s", ErrConflict, req.Name)
			}
			return err
		}
		out = repositoryJSON(r)
		return nil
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
			var cfg struct{ Directory, Base string }
			_ = json.Unmarshal(r.Config, &cfg)
			lin := engine.Lineage{Repository: engine.Repository{ID: r.ID, Name: r.Name, Kind: r.Kind, Directory: cfg.Directory, Base: cfg.Base}, GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier}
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
