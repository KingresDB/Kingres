// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// historyQuery lists and reads the timeline history files of pg_wal ("00000002.history"): PostgreSQL archives one when a standby is promoted, but only when archiving is on at that
// moment. An instance that was promoted before the archive was switched on never sends it, and a restore that follows the timeline cannot be planned without it.
const historyQuery = `SELECT f, pg_read_binary_file('pg_wal/' || f) FROM pg_ls_dir('pg_wal') AS f WHERE f ~ '^[0-9A-F]{8}\.history$' ORDER BY f`

// pushHistory puts every history file of the instance that the archive of the lineage lacks into the archive (issue 73). It returns the names it pushed. A file that is
// there already (the same content, compared by archive.Push) is left alone; one that is there with other content is not touched and is reported as an error for the caller to decide.
func (e *Engine) pushHistory(ctx context.Context, inst engine.InstanceRef, lin engine.Lineage, st repo.Store) ([]string, error) {
	conn, err := e.connect(ctx, inst)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	return pushHistoryFrom(ctx, conn, lin.Ref(), st, e.scratchRoot())
}

type historyFile struct {
	name string
	body []byte
}

func pushHistoryFrom(ctx context.Context, conn *pgx.Conn, l repo.Lineage, st repo.Store, scratch string) ([]string, error) {
	rows, err := conn.Query(ctx, historyQuery)
	if err != nil {
		return nil, err
	}
	var files []historyFile
	for rows.Next() {
		var f historyFile
		if err := rows.Scan(&f.name, &f.body); err != nil {
			rows.Close()
			return nil, err
		}
		files = append(files, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return pushHistoryFiles(ctx, files, l, st, scratch)
}

// pushHistoryFiles pushes the files through archive.Push, which compares the content: a file of the same name and the same content is left alone, and one with other content (a
// history file of another system in a reused lineage directory) is an error and is never overwritten (review of 0.5.0, L7). The name alone is not looked at.
func pushHistoryFiles(ctx context.Context, files []historyFile, l repo.Lineage, st repo.Store, scratch string) ([]string, error) {
	var pushed []string
	var tmp string
	defer func() {
		if tmp != "" {
			_ = os.RemoveAll(tmp)
		}
	}()
	for _, f := range files {
		if tmp == "" {
			var err error
			if tmp, err = os.MkdirTemp(scratch, "history-"); err != nil {
				return pushed, err
			}
		}
		p := filepath.Join(tmp, f.name)
		if err := os.WriteFile(p, f.body, 0o600); err != nil {
			return pushed, err
		}
		res, err := archive.Archive{Store: st, Lineage: l}.Push(ctx, p, f.name)
		if err != nil {
			return pushed, err
		}
		if !res.AlreadyThere {
			pushed = append(pushed, f.name)
		}
	}
	return pushed, nil
}
