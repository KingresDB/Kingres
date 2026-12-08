// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// RetentionRequest is the body of setBackupRetention: the five numbers that a repository owns. keepVerifiedDays and abandonedBranchDays are settings of the cluster
// (retention.keepVerifiedDays, retention.abandonedBranchDays) and are shown with the policy, not changed through it.
type RetentionRequest struct {
	FullCount          int `json:"fullCount"`
	FullDays           int `json:"fullDays"`
	IncrementalPerFull int `json:"incrementalPerFull"`
	ArchiveDays        int `json:"archiveDays"`
	KeepRestorePoints  int `json:"keepRestorePoints"`
}

func retentionJSON(p settings.RetentionPolicy, own bool) map[string]any {
	return map[string]any{"fullCount": p.FullCount, "fullDays": p.FullDays, "incrementalPerFull": p.IncrementalPerFull, "archiveDays": p.ArchiveDays, "keepRestorePoints": p.KeepRestorePoints,
		"keepVerifiedDays": p.KeepVerifiedDays, "abandonedBranchDays": p.AbandonedBranchDays, "default": !own}
}

// Retention reads the retention policy of a repository (the default, laid over by what the repository's own row says).
func (s *Service) Retention(ctx context.Context, repositoryID int64) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		if _, err := catalog.GetRepository(ctx, c, repositoryID); errors.Is(err, catalog.ErrNotFound) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		p, err := catalog.GetRetention(ctx, c, repositoryID)
		if err != nil {
			return err
		}
		own, err := catalog.HasOwnRetention(ctx, c, repositoryID)
		out = retentionJSON(p, own)
		return err
	})
	return out, err
}

// SetRetention replaces the policy of a repository. It applies at the next expiry (it changes nothing that exists). A policy that keeps no full backup, or a number out of its
// range, is a ValidationError.
func (s *Service) SetRetention(ctx context.Context, repositoryID int64, req RetentionRequest, actor string) (map[string]any, error) {
	var out map[string]any
	err := s.Sys(ctx, func(c *pgx.Conn) error {
		if err := s.enabled(ctx, c); err != nil {
			return err
		}
		p := settings.RetentionPolicy{FullCount: req.FullCount, FullDays: req.FullDays, IncrementalPerFull: req.IncrementalPerFull, ArchiveDays: req.ArchiveDays, KeepRestorePoints: req.KeepRestorePoints}
		if err := catalog.SetRetention(ctx, c, repositoryID, p, actor); err != nil {
			var ve *settings.ValidationError
			switch {
			case errors.Is(err, catalog.ErrNotFound):
				return ErrNotFound
			case errors.As(err, &ve):
				return &ValidationError{"retention", err.Error()}
			}
			return err
		}
		got, err := catalog.GetRetention(ctx, c, repositoryID)
		out = retentionJSON(got, true)
		return err
	})
	return out, err
}
