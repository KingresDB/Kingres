// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restorepoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// DefaultSegmentSize is the size of a WAL segment of an instance that was made with the default of initdb.
const DefaultSegmentSize = 16 << 20

// RepoArchive is the Archive over a repository: the lineage of a group is the newest one that the catalogue knows for that group in this repository.
type RepoArchive struct {
	Store        repo.Store
	RepositoryID int64
	Sys          func(ctx context.Context, f func(c *pgx.Conn) error) error
	SegSize      uint64
}

var _ Archive = RepoArchive{}

// Lineage returns the newest lineage of the group in the repository.
func (a RepoArchive) Lineage(ctx context.Context, group int) (repo.Lineage, error) {
	var out repo.Lineage
	found := false
	err := a.Sys(ctx, func(c *pgx.Conn) error {
		all, err := catalog.ListLineages(ctx, c)
		if err != nil {
			return err
		}
		for _, l := range all { // ordered by id: the last one is the newest
			if l.RepositoryID == a.RepositoryID && l.GroupID == group && l.State != "retired" {
				out, found = repo.Lineage{GroupID: l.GroupID, SystemIdentifier: l.SystemIdentifier}, true
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	if found {
		return out, nil
	}
	// a cluster that has switched archiving on and has not yet taken a backup: the archive of the group is in the repository, and the catalogue has no lineage yet
	all, err := repo.Lineages(ctx, a.Store)
	if err != nil {
		return out, err
	}
	for _, l := range all {
		if l.GroupID == group {
			out, found = l, true // sorted by system identifier: with two, the later one
		}
	}
	if !found {
		return out, fmt.Errorf("group %d has no archive in this repository: its archiving has not been set up", group)
	}
	return out, nil
}

// Archived implements Archive.
func (a RepoArchive) Archived(ctx context.Context, group, timeline int, lsn string) (bool, error) {
	l, err := a.Lineage(ctx, group)
	if err != nil {
		return false, err
	}
	v, err := repo.ParseLSN(lsn)
	if err != nil {
		return false, err
	}
	size := a.SegSize
	if size == 0 {
		size = DefaultSegmentSize
	}
	return repo.HasWAL(ctx, a.Store, l, repo.SegmentName(uint32(timeline), v, size))
}

// DBRecorder is the Recorder over the system database and the repository: the row of the point and a catalogue object beside the backups.
type DBRecorder struct {
	Sys          func(ctx context.Context, f func(c *pgx.Conn) error) error
	Store        repo.Store
	RepositoryID int64
	Actor        string
}

var _ Recorder = DBRecorder{}

// Record implements Recorder. The catalogue object is written first: the repository is the truth, and the row is a cache of it.
func (r DBRecorder) Record(ctx context.Context, p Point) error {
	if _, err := repo.WriteCatalog(ctx, r.Store, p.TakenAt, "restorepoint", p.Name, p); err != nil {
		return fmt.Errorf("writing the catalogue object of the restore point: %w", err)
	}
	nodes, _ := json.Marshal(p.Nodes)
	moves, _ := json.Marshal(p.Moves)
	prepared, _ := json.Marshal(p.Prepared)
	row := catalog.RestorePoint{Name: p.Name, TakenAt: p.TakenAt, Trigger: p.Trigger, Nodes: nodes, Moves: moves, Prepared: prepared, State: p.State, RepositoryID: &r.RepositoryID}
	if p.MapVersion != 0 {
		row.MapVersion = &p.MapVersion
	}
	if p.ScheduleID != 0 {
		row.ScheduleID = &p.ScheduleID
	}
	return r.Sys(ctx, func(c *pgx.Conn) error {
		_, err := catalog.UpsertRestorePoint(ctx, c, row, r.Actor)
		return err
	})
}

// Deps are what a server that can take restore points needs; Take assembles a Taker for one repository from them.
type Deps struct {
	// Sys runs f on a connection to the system database.
	Sys func(ctx context.Context, f func(c *pgx.Conn) error) error
	// SysConnect opens a connection to the system database for the gate, which holds its lock on it until the barrier is lowered.
	SysConnect func(ctx context.Context) (*pgx.Conn, error)
	// MapSession opens a safe session on the map group primary (the sharding extension's schema checked). The caller of Take closes it through the returned function.
	MapSession func(ctx context.Context) (*pgx.Conn, error)
	// Store opens the repository.
	Store func(ctx context.Context, repositoryID int64) (repo.Store, error)
	// Groups lists the groups whose primaries must answer.
	Groups    func(ctx context.Context) ([]int, error)
	ClusterID func() string
	Now       func() time.Time
}

// ErrNoSharding is what Take answers on a cluster that has no sharding extension to take a coordinated point with.
var ErrNoSharding = errors.New("the cluster has no sharding extension: there is no coordinated restore point to take")

// Take takes one restore point into the repository: the settings are read now, the session is opened for this point only and closed after it.
func (d Deps) Take(ctx context.Context, repositoryID int64, trigger string, scheduleID int64) (Point, error) {
	var st settings.Settings
	var n int
	if err := d.Sys(ctx, func(c *pgx.Conn) error {
		var err error
		if st, err = catalog.LoadSettings(ctx, c); err != nil {
			return err
		}
		// two points in one second get different names
		return c.QueryRow(ctx, `SELECT count(*) FROM kingres_cp.backup_restore_point WHERE taken_at > now() - interval '1 minute'`).Scan(&n)
	}); err != nil {
		return Point{}, fmt.Errorf("reading the settings: %w", err)
	}
	store, err := d.Store(ctx, repositoryID)
	if err != nil {
		return Point{}, fmt.Errorf("opening the repository: %w", err)
	}
	conn, err := d.MapSession(ctx)
	if err != nil {
		if errors.Is(err, ErrNoSharding) {
			return Point{}, err
		}
		return Point{}, fmt.Errorf("a session on the primary of the map group: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	t := &Taker{
		Session:  PgSession{C: conn},
		Archive:  RepoArchive{Store: store, RepositoryID: repositoryID, Sys: d.Sys},
		Recorder: DBRecorder{Sys: d.Sys, Store: store, RepositoryID: repositoryID, Actor: "kingresd"},
		Gate: &PgGate{Connect: d.SysConnect, Now: d.Now, CapSeconds: func(ctx context.Context, c *pgx.Conn) (int, error) {
			s, err := catalog.LoadSettings(ctx, c)
			return s.Barrier.CapSecondsPerMinute, err
		}},
		Groups: d.Groups, ClusterID: d.ClusterID(), Now: d.Now,
	}
	return t.Take(ctx, trigger, scheduleID, n+1, Settings{
		WaitForMoves: time.Duration(st.RestorePoints.WaitForMovesSeconds) * time.Second,
		Barrier:      time.Duration(st.RestorePoints.BarrierBudgetSeconds) * time.Second,
		ArchiveWait:  time.Duration(st.Archive.TimeoutSeconds) * time.Second * 2,
		PollEvery:    2 * time.Second,
	})
}

// IsReason says whether err is one of the reasons a point is not taken that is the state of the cluster and not a fault (the schedule records it and goes on).
func IsReason(err error) bool {
	return errors.Is(err, ErrMovesSwitching) || errors.Is(err, ErrGateBusy) || errors.Is(err, ErrGateCapped) || errors.Is(err, ErrNoSharding)
}

// Summary shortens the text of an error for a task detail.
func Summary(err error) string {
	s := err.Error()
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}
