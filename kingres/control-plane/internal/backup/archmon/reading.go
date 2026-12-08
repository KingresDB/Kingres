// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archmon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ArchiverStat is the row of pg_stat_archiver.
type ArchiverStat struct {
	LastArchivedWAL  string
	LastArchivedTime *time.Time
	LastFailedWAL    string
	LastFailedTime   *time.Time
	FailedCount      int64
}

// Failing says that the last attempt of the archiver was a failure: the last failure is newer than the last success (or there was never a success).
func (a ArchiverStat) Failing() bool {
	if a.LastFailedTime == nil {
		return false
	}
	return a.LastArchivedTime == nil || a.LastFailedTime.After(*a.LastArchivedTime)
}

// SummarizerStat is the state of the WAL summarizer of a primary.
type SummarizerStat struct {
	// Running is true when the summarizer process exists.
	Running bool
	// BehindBytes is the flush position less the summarized position.
	BehindBytes int64
}

// Reading is what a safe session says about one instance.
type Reading struct {
	// SummarizeOn is the running value of summarize_wal and ArchiveMode that of archive_mode.
	SummarizeOn bool
	ArchiveMode string
	// SegmentBytes is wal_segment_size.
	SegmentBytes int64
	Archiver     ArchiverStat
	// Summarizer is nil on an instance that is not a primary or has the summarizer off.
	Summarizer *SummarizerStat
	// PendingRestart are the settings that wait for a restart of the instance (pg_settings.pending_restart), sorted: archive_mode is among them from the switch-on
	// until the restart that an administrator takes (design 9.3).
	PendingRestart []string
}

// Reader reads one running instance. It returns ErrNotRunning for an instance that is down.
type Reader interface {
	Read(ctx context.Context, id int, primary bool) (Reading, error)
}

// ErrNotRunning is the answer of a Reader for an instance that does not run.
var ErrNotRunning = errors.New("archmon: the instance is not running")

// Querier is the part of a pgx connection that the reader uses.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PGReader reads through a safe session to the instance. Connect opens it and returns the function that closes it; it returns ErrNotRunning for an instance that is down.
type PGReader struct {
	Connect func(ctx context.Context, id int) (Querier, func(), error)
}

const readSQL = `SELECT current_setting('summarize_wal') = 'on', current_setting('archive_mode'), pg_size_bytes(current_setting('wal_segment_size'))::bigint,
	COALESCE(last_archived_wal, ''), last_archived_time, COALESCE(last_failed_wal, ''), last_failed_time, failed_count
	FROM pg_stat_archiver`

const pendingSQL = `SELECT COALESCE(array_agg(name::text ORDER BY name), ARRAY[]::text[]) FROM pg_settings WHERE pending_restart`

const summarizerSQL = `SELECT summarizer_pid IS NOT NULL, COALESCE((pg_current_wal_flush_lsn() - summarized_lsn)::bigint, 0) FROM pg_get_wal_summarizer_state()`

// Read implements Reader.
func (r *PGReader) Read(ctx context.Context, id int, primary bool) (Reading, error) {
	q, closeFn, err := r.Connect(ctx, id)
	if err != nil {
		return Reading{}, err
	}
	defer closeFn()
	var rd Reading
	a := &rd.Archiver
	if err := q.QueryRow(ctx, readSQL).Scan(&rd.SummarizeOn, &rd.ArchiveMode, &rd.SegmentBytes, &a.LastArchivedWAL, &a.LastArchivedTime, &a.LastFailedWAL, &a.LastFailedTime, &a.FailedCount); err != nil {
		return Reading{}, fmt.Errorf("reading the archiver of instance %d: %w", id, err)
	}
	if err := q.QueryRow(ctx, pendingSQL).Scan(&rd.PendingRestart); err != nil {
		return Reading{}, fmt.Errorf("reading the pending restart of instance %d: %w", id, err)
	}
	if primary && rd.SummarizeOn {
		var s SummarizerStat
		if err := q.QueryRow(ctx, summarizerSQL).Scan(&s.Running, &s.BehindBytes); err != nil {
			return Reading{}, fmt.Errorf("reading the summarizer of instance %d: %w", id, err)
		}
		rd.Summarizer = &s
	}
	return rd, nil
}

// ReadyCount counts the segments that wait to be archived: the .ready files of pg_wal/archive_status, by name and never by content.
func ReadyCount(dataDir string) (int, error) {
	ents, err := os.ReadDir(filepath.Join(dataDir, "pg_wal", "archive_status"))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".ready") {
			n++
		}
	}
	return n, nil
}

// WalDir is the directory that holds pg_wal, with a symbolic link followed, so that the file system measured is the one that would fill (a WAL directory of
// phase 20 lies on a device of its own).
func WalDir(dataDir string) (string, error) {
	return filepath.EvalSymlinks(filepath.Join(dataDir, "pg_wal"))
}
