// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package tablerestore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// Target is the live cluster that the object is loaded into. Connect opens a session as the role of the person who asked, which must be allowed to create in the target
// database (design 15.1): the restore never uses more right than that role has.
type Target interface {
	Connect(ctx context.Context, database string) (*pgx.Conn, error)
}

// Runner restores objects from backups of one lineage.
type Runner struct {
	Eng *native.Engine
	// BinDir holds the PostgreSQL programs and ScratchRoot the place of the scratch directories (a short path: the socket of the scratch lies below it).
	BinDir, ScratchRoot string
	// Timeout bounds the replay to the target (default ten minutes).
	Timeout time.Duration
}

// PickBackup chooses the backup that a restore to target starts from: the newest complete backup that ended before the target. A named point and an LSN are decided by
// the caller, who names the backup; "immediate" and "latest" take the newest.
func PickBackup(recs []repo.BackupRecord, target engine.RecoveryTarget) (repo.BackupRecord, error) {
	if len(recs) == 0 {
		return repo.BackupRecord{}, errors.New("the lineage has no complete backup")
	}
	if target.Kind == engine.TargetTime {
		t, err := time.Parse("2006-01-02 15:04:05Z07:00", strings.Replace(target.Value, "T", " ", 1))
		if err != nil {
			return repo.BackupRecord{}, fmt.Errorf("the target time %q: %w", target.Value, err)
		}
		for i := len(recs) - 1; i >= 0; i-- {
			if !recs[i].FinishedAt.After(t) {
				return recs[i], nil
			}
		}
		return repo.BackupRecord{}, fmt.Errorf("no backup ended before %s", target.Value)
	}
	return recs[len(recs)-1], nil
}

var dbName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$-]{0,62}$`)

// scratchAt restores the backup into a scratch directory at target and starts it paused; the caller removes it with Remove.
func (r *Runner) scratchAt(ctx context.Context, lin engine.Lineage, ref engine.BackupRef, target engine.RecoveryTarget) (*native.Scratch, error) {
	root := r.ScratchRoot
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	base, err := os.MkdirTemp(root, "r-")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(base, "pgdata")
	if err := r.Eng.Restore(ctx, lin, ref, target, dir, engine.RestoreOpts{BinDir: r.BinDir, Scratch: true, WorkDir: filepath.Join(base, "chain")}); err != nil {
		return nil, r.drop(ctx, base, err)
	}
	sc, err := r.Eng.StartScratch(ctx, dir, r.BinDir)
	if err != nil {
		return nil, r.drop(ctx, base, err)
	}
	timeout := r.Timeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	if err := sc.WaitPaused(ctx, timeout); err != nil {
		_ = sc.Stop(ctx)
		return nil, r.drop(ctx, base, err)
	}
	return sc, nil
}

// dropScratch removes the directory of a scratch restore that failed, or keeps it when restore.keepScratchOnFailure is set, and returns the error that says so.
func dropScratch(ctx context.Context, base string, err error) error {
	if engine.LimitsOf(ctx).KeepScratchOnFailure {
		return fmt.Errorf("%w (the scratch directory is kept at %s)", err, base)
	}
	_ = os.RemoveAll(base)
	return err
}

// drop is dropScratch, after which the state files of scratch directories that are gone go too.
func (r *Runner) drop(ctx context.Context, base string, err error) error {
	err = dropScratch(ctx, base, err)
	r.sweepStates()
	return err
}

func (r *Runner) sweepStates() {
	if d := r.Eng.DataDir(); d != "" {
		_, _ = archive.SweepRestoreStates(d, true)
	}
}

// cleanup stops the scratch instance and removes its directory. A restore that failed keeps the directory when restore.keepScratchOnFailure is set (the limits of the
// context), and the error says where it is.
func cleanup(ctx context.Context, sc *native.Scratch, failure *error) {
	_ = sc.Stop(ctx)
	if *failure != nil && engine.LimitsOf(ctx).KeepScratchOnFailure {
		*failure = fmt.Errorf("%w (the scratch directory is kept at %s)", *failure, filepath.Dir(sc.Dir))
		return
	}
	_ = os.RemoveAll(filepath.Dir(sc.Dir))
}

// RestoreTable restores the table from of database db to the point target, as the new table to of the same-named or another database of the live cluster.
func (r *Runner) RestoreTable(ctx context.Context, lin engine.Lineage, ref engine.BackupRef, target engine.RecoveryTarget, db string, from, to Object, dst Target, dstDB string) (_ Report, retErr error) {
	var rep Report
	fixedNotes(&rep)
	sc, err := r.scratchAt(ctx, lin, ref, target)
	if err != nil {
		return rep, err
	}
	defer func() { cleanup(ctx, sc, &retErr); r.sweepStates() }()
	src, err := sc.Conn(ctx, db)
	if err != nil {
		return rep, err
	}
	defer src.Close(context.WithoutCancel(ctx))
	d, err := dst.Connect(ctx, dstDB)
	if err != nil {
		return rep, err
	}
	defer d.Close(context.WithoutCancel(ctx))
	tr, notes, err := Table(ctx, src, d, from, to)
	if err != nil {
		return rep, err
	}
	rep.Tables, rep.Notes = []TableReport{tr}, append(rep.Notes, notes...)
	rep.NotRestored = append(rep.NotRestored, tr.LeftOut...)
	ledgerNote(ctx, src, &rep)
	return rep, nil
}

// ledgerNote adds the label of B-j when the database has the ledger (the extension kingres_ledger, which lives in the schema kingres): a restored ledger table is a
// plain table with no chain and no capture (design 15.5).
func ledgerNote(ctx context.Context, src *pgx.Conn, rep *Report) {
	var has bool
	if err := src.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'kingres_ledger')`).Scan(&has); err == nil && has {
		rep.Notes = append(rep.Notes, "restored as an ordinary table: not a ledger (a table that was a ledger table has no chain, no capture and no registry entry here; only a restore of the instance or of the cluster brings the chain back)")
	}
}

// RestoreDatabase restores every ordinary table of the database db at the point target into the new database newDB. The new database is made first and is dropped when
// anything fails: all or nothing by drop. A database with a distributed table is refused before anything is made.
func (r *Runner) RestoreDatabase(ctx context.Context, lin engine.Lineage, ref engine.BackupRef, target engine.RecoveryTarget, db, newDB string, dst Target) (_ Report, retErr error) {
	var rep Report
	fixedNotes(&rep)
	if !dbName.MatchString(newDB) {
		return rep, fmt.Errorf("%q is not a name for a database", newDB)
	}
	sc, err := r.scratchAt(ctx, lin, ref, target)
	if err != nil {
		return rep, err
	}
	defer func() { cleanup(ctx, sc, &retErr); r.sweepStates() }()
	src, err := sc.Conn(ctx, db)
	if err != nil {
		return rep, err
	}
	defer src.Close(context.WithoutCancel(ctx))
	tables, schemas, err := listObjects(ctx, src)
	if err != nil {
		return rep, err
	}
	admin, err := dst.Connect(ctx, "postgres")
	if err != nil {
		return rep, err
	}
	defer admin.Close(context.WithoutCancel(ctx))
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, newDB).Scan(&exists); err != nil {
		return rep, err
	}
	if exists {
		return rep, fmt.Errorf("%w: database %s", ErrExists, newDB)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{newDB}.Sanitize()); err != nil {
		return rep, fmt.Errorf("creating the database %s: %w", newDB, err)
	}
	drop := func() {
		_, _ = admin.Exec(context.WithoutCancel(ctx), "DROP DATABASE IF EXISTS "+pgx.Identifier{newDB}.Sanitize()+" WITH (FORCE)")
	}
	d, err := dst.Connect(ctx, newDB)
	if err != nil {
		drop()
		return rep, err
	}
	defer d.Close(context.WithoutCancel(ctx))
	for _, s := range schemas {
		if s == "public" {
			continue
		}
		if _, err := d.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{s}.Sanitize()); err != nil {
			_ = d.Close(ctx)
			drop()
			return Report{}, fmt.Errorf("creating the schema %s: %w", s, err)
		}
	}
	for _, o := range tables {
		tr, notes, err := load(ctx, src, d, o, o, false)
		if err != nil {
			_ = d.Close(ctx)
			drop()
			return Report{}, fmt.Errorf("restoring %s: %w", o, err)
		}
		rep.Tables, rep.Notes = append(rep.Tables, tr), append(rep.Notes, notes...)
	}
	ledgerNote(ctx, src, &rep)
	return rep, nil
}

// listObjects lists the ordinary tables and the schemas of a database that are the user's, and refuses the database when one of its tables is distributed or partitioned.
func listObjects(ctx context.Context, src *pgx.Conn) (tables []Object, schemas []string, err error) {
	rows, err := src.Query(ctx, `SELECT n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p') AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema' AND n.nspname NOT LIKE 'kingres%'
		AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = c.oid AND d.deptype = 'e') ORDER BY 1, 2`)
	if err != nil {
		return nil, nil, err
	}
	var all []Object
	for rows.Next() {
		var o Object
		if err := rows.Scan(&o.Schema, &o.Table); err != nil {
			rows.Close()
			return nil, nil, err
		}
		all = append(all, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, o := range all {
		if _, _, err := inspect(ctx, src, o); err != nil {
			return nil, nil, err
		}
		tables = append(tables, o)
		if !seen[o.Schema] {
			seen[o.Schema] = true
			schemas = append(schemas, o.Schema)
		}
	}
	return tables, schemas, nil
}
