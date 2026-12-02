// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// Chain returns the records of a backup and of its ancestors, oldest first (the full backup first): the order pg_combinebackup takes its directories in. A parent
// that is not in the repository makes the chain unusable (design 10.2).
func (e *Engine) Chain(ctx context.Context, lin engine.Lineage, label string) ([]repo.BackupRecord, error) {
	st, err := e.Store(lin.Repository)
	if err != nil {
		return nil, err
	}
	return chain(ctx, st, lin.Ref(), label)
}

func chain(ctx context.Context, st repo.Store, l repo.Lineage, label string) ([]repo.BackupRecord, error) {
	var out []repo.BackupRecord
	for i := 0; label != ""; i++ {
		if i > 10000 {
			return nil, fmt.Errorf("the chain of backup %s does not end", label)
		}
		rec, err := repo.ReadBackup(ctx, st, l, label)
		if err != nil {
			return nil, fmt.Errorf("the chain needs backup %s: %w", label, err)
		}
		out = append([]repo.BackupRecord{rec}, out...)
		label = rec.ParentLabel
	}
	if len(out) == 0 || out[0].Kind != repo.KindFull {
		return nil, fmt.Errorf("the chain of backup %s has no full backup at its start", label)
	}
	return out, nil
}

// FetchChain downloads a backup and its ancestors as directories below dest, one directory per backup named by its label, and returns them oldest first. They are the
// inputs of pg_combinebackup, which reads directories (design P7). Every object is read through the repository's own digest; a file that is shorter or longer than the
// record says is an error.
func (e *Engine) FetchChain(ctx context.Context, lin engine.Lineage, label, dest string) ([]string, error) {
	st, err := e.Store(lin.Repository)
	if err != nil {
		return nil, err
	}
	recs, err := chain(ctx, st, lin.Ref(), label)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, rec := range recs {
		dir := filepath.Join(dest, rec.Label)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		for _, d := range rec.Dirs {
			// a record that was written by something else must not make a directory outside the one of the backup
			clean, err := repo.CleanMemberName(d)
			if err != nil {
				return nil, fmt.Errorf("backup %s names the directory %q: %w", rec.Label, d, err)
			}
			if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(clean)), 0o700); err != nil {
				return nil, err
			}
		}
		pre := repo.BackupPrefix(lin.Ref(), rec.Label) + repo.BackupDataDir + "/"
		objs, err := st.List(ctx, strings.TrimSuffix(pre, "/"))
		if err != nil {
			return nil, err
		}
		if int64(len(objs)) != rec.Files {
			return nil, fmt.Errorf("backup %s has %d files in the repository and %d in its record", rec.Label, len(objs), rec.Files)
		}
		for _, o := range objs {
			rel := strings.TrimPrefix(o.Key, pre)
			if err := repo.ValidKey(o.Key); err != nil || path.Clean(rel) != rel {
				return nil, fmt.Errorf("backup %s holds an object with the key %q", rec.Label, o.Key)
			}
			target := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return nil, err
			}
			if err := download(ctx, st, o.Key, target); err != nil {
				return nil, err
			}
		}
		dirs = append(dirs, dir)
	}
	return dirs, nil
}

func download(ctx context.Context, st repo.Store, key, target string) error {
	rc, info, err := st.Get(ctx, key)
	if err != nil {
		return err
	}
	defer rc.Close()
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, rc)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != info.Size {
		return fmt.Errorf("%s: read %d bytes of %d", key, n, info.Size)
	}
	return nil
}
