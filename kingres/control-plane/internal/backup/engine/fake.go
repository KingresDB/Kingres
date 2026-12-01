// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package engine

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// Fake is an Engine in memory for the unit tests of what is written against the interface (the tasks, the planner): every repository is a repo.MemStore, a backup is a
// record without files, and the calls are recorded. It keeps the promises of the real one that a caller relies on: the identity of a repository is checked, a label is
// unique, an incremental needs a parent, and a backup is listed only when it is complete.
type Fake struct {
	mu     sync.Mutex
	stores map[string]*repo.MemStore
	// Calls is the list of calls made, as "name(args)".
	Calls []string
	// Err, when set, is returned by the next call named in FailOn.
	FailOn map[string]error
	// Clock is the clock of the labels (time.Now when nil).
	Clock func() time.Time
	// Helper is the path used in ArchiveCommand.
	Helper string
}

// NewFake returns a fake with no repository.
func NewFake() *Fake {
	return &Fake{stores: map[string]*repo.MemStore{}, FailOn: map[string]error{}, Helper: "/opt/kingres/bin/kingres-backup"}
}

var _ Engine = (*Fake)(nil)

// Store returns the in-memory store of a repository, made on first use.
func (f *Fake) Store(r Repository) *repo.MemStore {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Kind + ":" + r.Directory + ":" + r.Name
	if f.stores[key] == nil {
		f.stores[key] = repo.NewMemStore()
	}
	return f.stores[key]
}

func (f *Fake) call(format string, a ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := fmt.Sprintf(format, a...)
	f.Calls = append(f.Calls, name)
	for n, err := range f.FailOn {
		if len(name) >= len(n) && name[:len(n)] == n && err != nil {
			delete(f.FailOn, n)
			return err
		}
	}
	return nil
}

// RepositoryInit implements Engine.
func (f *Fake) RepositoryInit(ctx context.Context, r Repository, ident Identity) error {
	if err := f.call("RepositoryInit(%s)", r.Name); err != nil {
		return err
	}
	cid := ident.ClusterID
	if cid == "" {
		cid = r.ClusterID
	}
	_, err := repo.Adopt(ctx, f.Store(r), cid, ident.KeyID)
	return err
}

// RepositoryProbe implements Engine.
func (f *Fake) RepositoryProbe(ctx context.Context, r Repository, o repo.ProbeOptions) (ProbeResult, error) {
	if err := f.call("RepositoryProbe(%s)", r.Name); err != nil {
		return ProbeResult{}, err
	}
	o.SkipThroughput = true
	return ProbeResult{ProbeResult: repo.Probe(ctx, f.Store(r), o)}, nil
}

// ArchiveCommand implements Engine.
func (f *Fake) ArchiveCommand(inst InstanceRef, lin Lineage) (archive, restore string) {
	a, r, _ := ArchiveCommandLines(f.Helper, "", inst.ID)
	return a, r
}

// ArchiveStatus implements Engine.
func (f *Fake) ArchiveStatus(ctx context.Context, lin Lineage) (ArchiveState, error) {
	if err := f.call("ArchiveStatus(%d)", lin.GroupID); err != nil {
		return ArchiveState{}, err
	}
	tls, err := repo.InspectArchive(ctx, f.Store(lin.Repository), lin.Ref(), 16<<20)
	if err != nil {
		return ArchiveState{}, err
	}
	st := ArchiveState{Timelines: tls}
	for _, t := range tls {
		st.HasGap = st.HasGap || len(t.Gaps) > 0
	}
	if len(tls) > 0 {
		st.LastArchived = tls[len(tls)-1].Last
	}
	return st, nil
}

// Backup implements Engine: it writes a complete record without files.
func (f *Fake) Backup(ctx context.Context, inst InstanceRef, lin Lineage, kind BackupKind, opts BackupOpts) (BackupRef, error) {
	if err := f.call("Backup(%d,%s)", lin.GroupID, kind); err != nil {
		return BackupRef{}, err
	}
	st := f.Store(lin.Repository)
	if _, err := repo.ReadIdentity(ctx, st); err != nil {
		return BackupRef{}, Errorf(CodeRepositoryNotReady, "%v", err)
	}
	recs, _, err := repo.ListBackups(ctx, st, lin.Ref())
	if err != nil {
		return BackupRef{}, err
	}
	// the LSNs are fixed and valid: a caller that records the backup in the catalogue needs values that PostgreSQL reads as pg_lsn
	rec := repo.BackupRecord{Lineage: lin.Ref(), Kind: string(kind), PGMajor: 18, Timeline: 1, SourceInstance: inst.ID, SourceRole: inst.Role, StartLSN: "0/4000028", EndLSN: "0/4000100",
		WALSegmentSize: 16 << 20, WALRanges: []repo.WALRange{{Timeline: 1, StartLSN: "0/4000028", EndLSN: "0/4000100"}}, Files: 1}
	if kind == Incremental {
		if len(recs) == 0 {
			return BackupRef{}, Errorf(CodeNoParent, "no parent")
		}
		rec.ParentLabel = recs[len(recs)-1].Label
	}
	clock := f.Clock
	if clock == nil {
		clock = time.Now
	}
	t := clock()
	for {
		rec.Label = repo.NewLabel(t, kind == Incremental)
		if _, err := repo.ReadBackup(ctx, st, lin.Ref(), rec.Label); err != nil {
			break
		}
		t = t.Add(time.Second)
	}
	rec.StartedAt, rec.FinishedAt = t.UTC(), t.UTC()
	if err := repo.WriteBackupComplete(ctx, st, rec); err != nil {
		return BackupRef{}, err
	}
	return BackupRef{Lineage: lin, Label: rec.Label}, nil
}

// List implements Engine.
func (f *Fake) List(ctx context.Context, lin Lineage) ([]repo.BackupRecord, error) {
	if err := f.call("List(%d)", lin.GroupID); err != nil {
		return nil, err
	}
	recs, _, err := repo.ListBackups(ctx, f.Store(lin.Repository), lin.Ref())
	return recs, err
}

// Expire implements Engine.
func (f *Fake) Expire(context.Context, Lineage, RetentionPlan) (ExpireResult, error) {
	return ExpireResult{}, ErrNotImplemented
}

// Restore implements Engine.
func (f *Fake) Restore(context.Context, Lineage, BackupRef, RecoveryTarget, string, RestoreOpts) error {
	return ErrNotImplemented
}

// Verify implements Engine.
func (f *Fake) Verify(context.Context, Lineage, BackupRef, VerifyLevel) (VerifyResult, error) {
	return VerifyResult{}, ErrNotImplemented
}

// Sweep implements Engine.
func (f *Fake) Sweep(ctx context.Context, r Repository, olderThan time.Time) ([]Swept, error) {
	if err := f.call("Sweep()"); err != nil {
		return nil, err
	}
	st := f.Store(r)
	lins, err := repo.Lineages(ctx, st)
	if err != nil {
		return nil, err
	}
	var out []Swept
	for _, l := range lins {
		gone, _, err := repo.SweepIncompleteBefore(ctx, st, l, nil, olderThan)
		if err != nil {
			return out, err
		}
		for _, g := range gone {
			out = append(out, Swept{GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier, Label: g})
		}
	}
	return out, nil
}

// WriteObject implements Engine.
func (f *Fake) WriteObject(ctx context.Context, r Repository, key string, body io.Reader) error {
	if err := f.call("WriteObject(%s)", key); err != nil {
		return err
	}
	_, err := f.Store(r).Put(ctx, key, body, repo.PutOptions{})
	return err
}

// OpenStore implements Engine.
func (f *Fake) OpenStore(r Repository) (repo.Store, error) { return f.Store(r), nil }

// SwitchWAL implements Engine.
func (f *Fake) SwitchWAL(_ context.Context, inst InstanceRef) error {
	return f.call("SwitchWAL(%d)", inst.ID)
}
