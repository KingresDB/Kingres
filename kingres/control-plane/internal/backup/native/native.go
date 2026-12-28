// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package native is the engine of the backup feature (design: backup-restore-phase22.md, B-a): PostgreSQL's own incremental backup (pg_basebackup --incremental, the WAL
// summaries, pg_combinebackup) and the project's repository layer (internal/backup/repo). It implements engine.Engine; the calls of the later steps (expiry, restore,
// verification) return engine.ErrNotImplemented.
package native

import (
	"context"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
)

// DefaultHelper is the path of the helper in a package.
const DefaultHelper = "/opt/kingres/bin/kingres-backup"

// DefaultWALSegmentSize is the segment size of an instance made with the defaults, used when a call needs it before it has asked the instance.
const DefaultWALSegmentSize = 16 << 20

// Options configure the engine.
type Options struct {
	// Helper is the path of kingres-backup that the archive line names (DefaultHelper when empty) and DataDir the data directory of kingresd that the helper reads its
	// state from ("" lets the helper use its default).
	Helper  string
	DataDir string
	// BinDir holds the PostgreSQL programs of the major this server runs (pg_combinebackup, pg_verifybackup, pg_waldump, pg_ctl): a verification needs them without
	// being given an instance. ScratchRoot is where the scratch directories of a verification and of a restore of a table are made (default <DataDir>/restore-scratch).
	BinDir, ScratchRoot string
	// ProbeTimeout bounds every call of a directory repository that does not stream a body (design 8.7); 0 means 30 seconds.
	CallTimeout time.Duration
	// Creds opens the secrets of the repositories in the shared credential store (nil: none are available, a repository that needs keys fails with repocreds.ErrMissing).
	Creds repocreds.Source
}

// Engine is the native engine.
type Engine struct {
	opts Options
}

var _ engine.Engine = (*Engine)(nil)

// New returns the native engine.
func New(o Options) *Engine {
	if o.Helper == "" {
		o.Helper = DefaultHelper
	}
	if o.CallTimeout == 0 {
		o.CallTimeout = 30 * time.Second
	}
	return &Engine{opts: o}
}

// Store opens the store of a repository: a directory or an S3 bucket, sealed when the repository is encrypted. The credentials and the keys are those that this server holds
// in the shared credential store (internal/backup/repocreds); a server that has none fails with repocreds.ErrMissing.
func (e *Engine) Store(r engine.Repository) (repo.Store, error) {
	switch r.Encryption {
	case "", engine.EncryptionNone, engine.EncryptionSharedKey, engine.EncryptionPublicKey:
	default:
		return nil, fmt.Errorf("%w: mode %q", engine.ErrEncryptionUnsupported, r.Encryption)
	}
	return storeopen.Open(storeopen.Params{Kind: r.Kind, Directory: r.Directory, Base: r.Base, S3: r.S3, RepositoryID: r.ID, Encryption: r.Encryption, PrivateKey: r.PrivateKey,
		Creds: e.opts.Creds, Refs: r.Refs, CallTimeout: e.opts.CallTimeout})
}

// RepositoryInit implements engine.Engine.
func (e *Engine) RepositoryInit(ctx context.Context, r engine.Repository, ident engine.Identity) error {
	st, err := e.Store(r)
	if err != nil {
		return err
	}
	cid := ident.ClusterID
	if cid == "" {
		cid = r.ClusterID
	}
	_, err = repo.Adopt(ctx, st, cid, ident.KeyID)
	return err
}

// RepositoryProbe implements engine.Engine: the checks of a directory (design 8.3) that one server can make alone, then the steps of the probe (8.2). The error is
// non-nil only when the probe could not be run; a failed step is in the result.
func (e *Engine) RepositoryProbe(ctx context.Context, r engine.Repository, o repo.ProbeOptions) (engine.ProbeResult, error) {
	var res engine.ProbeResult
	if r.Kind == "directory" {
		rep, err := repo.CheckDirectory(repo.DirCheck{Path: r.Directory, Base: r.Base, DataPaths: r.DataPaths, AcknowledgePlainDirectory: r.AcknowledgePlainDirectory})
		res.Warnings = rep.Warnings
		if err != nil {
			res.Server = o.Server
			res.Steps = []repo.ProbeStep{{Name: "directory", Error: err.Error()}}
			return res, nil
		}
	}
	st, err := e.Store(r)
	if err != nil {
		return res, err
	}
	if o.ClusterID == "" {
		o.ClusterID = r.ClusterID
	}
	res.ProbeResult = repo.Probe(ctx, st, o)
	return res, nil
}

// ArchiveCommand implements engine.Engine. An id or a path that cannot be put in a command line safely gives two empty lines, which a caller must refuse.
func (e *Engine) ArchiveCommand(inst engine.InstanceRef, lin engine.Lineage) (archive, restore string) {
	a, r, ok := engine.ArchiveCommandLines(e.opts.Helper, e.opts.DataDir, inst.ID)
	if !ok {
		return "", ""
	}
	return a, r
}

// ArchiveStatus implements engine.Engine.
func (e *Engine) ArchiveStatus(ctx context.Context, lin engine.Lineage) (engine.ArchiveState, error) {
	st, err := e.Store(lin.Repository)
	if err != nil {
		return engine.ArchiveState{}, err
	}
	return archiveState(ctx, st, lin.Ref(), DefaultWALSegmentSize)
}

func archiveState(ctx context.Context, st repo.Store, l repo.Lineage, segSize uint64) (engine.ArchiveState, error) {
	tls, err := repo.InspectArchive(ctx, st, l, segSize)
	if err != nil {
		return engine.ArchiveState{}, err
	}
	out := engine.ArchiveState{Timelines: tls}
	for _, t := range tls {
		if len(t.Gaps) > 0 {
			out.HasGap = true
		}
	}
	if len(tls) > 0 {
		out.LastArchived = tls[len(tls)-1].Last
	}
	return out, nil
}

// List implements engine.Engine.
func (e *Engine) List(ctx context.Context, lin engine.Lineage) ([]repo.BackupRecord, error) {
	st, err := e.Store(lin.Repository)
	if err != nil {
		return nil, err
	}
	recs, _, err := repo.ListBackups(ctx, st, lin.Ref())
	return recs, err
}

// Helper is the path of kingres-backup that the archive line names.
func (e *Engine) Helper() string { return e.opts.Helper }

// DataDir is the data directory of kingresd, below which the state files of the restores are.
func (e *Engine) DataDir() string { return e.opts.DataDir }
