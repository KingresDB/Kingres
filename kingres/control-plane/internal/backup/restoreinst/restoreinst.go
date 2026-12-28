// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package restoreinst restores one instance of a group from the repository onto the server that hosts it (design 13.2 steps 6 to 9 and 12, and 14). It is the library
// under the tasks backup.restore.instance and backup.restore.cluster: they stop the instance, fence the group, call Prepare, Swap, StartPaused, Promote and Settle in
// that order and keep their own journal; this package keeps no state of its own but what it needs to repeat a step, in one small file beside the data directory.
//
// The old data directory is never started and never changed: Swap renames it (side by side, B-n), Rollback renames it back and Cleanup removes it, only when asked.
// Everything the host does (stopping, starting with options, the archive state, a session) is behind Host, so that the steps are the same in the task and in a test.
package restoreinst

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// Host is what the restore needs of the server that hosts the instance.
type Host interface {
	// DataDir is the data directory (pgdata) of the instance.
	DataDir(id int) (string, error)
	// Stop stops the instance with a fast shutdown; an instance that is not running is not an error.
	Stop(ctx context.Context, id int) error
	// Running says whether the postmaster of the instance runs.
	Running(ctx context.Context, id int) (bool, error)
	// Start starts the instance and waits until it accepts connections. options are postmaster settings as name=value, for this run only and never written to a file.
	Start(ctx context.Context, id int, options []string) error
	// Conn opens a session of the service role to the database postgres of the instance.
	Conn(ctx context.Context, id int) (*pgx.Conn, error)
	// StageArchive writes the archive of the instance for the state given (archive.StateHold or archive.StateActive): the state file and the managed block with
	// summarize_wal as summarize says, and renders the managed file from the settings saved beside the data directory, so that the restored directory carries the managed
	// settings of this server and not those that its backup was taken with.
	StageArchive(ctx context.Context, id int, lin repo.Lineage, state string, summarize bool) error
}

// accessPreparer is a Host that writes the access rules that a restored directory lacks.
type accessPreparer interface {
	PrepareAccess(ctx context.Context, id int) error
}

// Params are what every step needs; the task keeps them in its input.
type Params struct {
	// InstanceID is the instance directory id; RestoreID the id of the restore (the names of the side directories and of the state file of the restore command).
	InstanceID int `json:"instanceId"`
	RestoreID  int `json:"restoreId"`
	// Backup names the chain to restore (its last label) in its lineage.
	Backup engine.BackupRef `json:"-"`
	// Target is where recovery ends: a restore point by name (a cluster restore) or the end of the archive (an instance restore). Timeline is the numeric timeline.
	Target engine.RecoveryTarget `json:"-"`
	// WantLSN is the LSN that the replay must have reached before the instance is promoted: the restore LSN of the point of the group. An explicit LSN target and the
	// end of the archive give their own and WantLSN may be left empty.
	WantLSN string `json:"wantLsn,omitempty"`
	// BinDir holds the programs of the major of the backup.
	BinDir string `json:"-"`
	// ExtraOptions are start options the caller adds to those below (a cluster restore turns the apply workers off, 13.5).
	ExtraOptions []string `json:"extraOptions,omitempty"`
	// PausedTimeout bounds the wait for the target; 0 means 30 minutes.
	PausedTimeout time.Duration `json:"-"`
}

// Restorer runs the steps.
type Restorer struct {
	// AuthWait is how long the wait for the pause bears a refused login before it gives up; 0 means 30 seconds.
	AuthWait time.Duration
	Engine   engine.Engine
	Host     Host
}

// Errors of the steps.
var (
	// ErrNotStopped is returned by Swap and Rollback for an instance that still runs: nothing is renamed under a running postmaster.
	ErrNotStopped = errors.New("the instance is running: stop it before the directories are swapped")
	// ErrNotPrepared means Swap found neither the restored directory nor the old one that a finished swap leaves.
	ErrNotPrepared = errors.New("there is no restored directory to swap in")
	// ErrPromoted is returned by Rollback after the instance was promoted: its old data directory is an alternate history and a way back is a new restore (design 13.2).
	ErrPromoted = errors.New("the restored instance was promoted: the old data is an alternate history and cannot be put back by a rollback")
	// ErrShortOfTarget is the failure of StartPaused for an instance that stopped before its target or never reached the LSN that was asked.
	ErrShortOfTarget = errors.New("the recovery stopped short of its target")
)

// state is the small file that lets a step be repeated after a crash. It lies beside the data directory (in the instance directory), is named by the restore and holds
// no secret.
type state struct {
	Options  []string `json:"options"`
	WantLSN  string   `json:"wantLsn,omitempty"`
	Timeline uint32   `json:"timeline,omitempty"`
	Promoted bool     `json:"promoted,omitempty"`
	// NewTimeline is the timeline that the promotion made.
	NewTimeline uint32 `json:"newTimeline,omitempty"`
	// NoOld is true when the swap found no old data directory (an instance directory that was made again for the restore, or a lost data directory): the restored directory is
	// the only one, and a rollback has nothing to put back, so it moves the restored one aside and leaves the instance with no data directory.
	NoOld bool `json:"noOld,omitempty"`
}

func (r *Restorer) paths(p Params) (data, restoring, before, statePath string, err error) {
	data, err = r.Host.DataDir(p.InstanceID)
	if err != nil {
		return "", "", "", "", err
	}
	id := strconv.Itoa(p.RestoreID)
	return data, data + ".restore-" + id, data + ".before-restore-" + id, filepath.Join(filepath.Dir(data), "restore-"+id+".json"), nil
}

func readState(path string) (state, error) {
	var s state
	b, err := os.ReadFile(path) //nolint:gosec // beside the data directory of a managed instance
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

func writeState(path string, s state) error {
	b, _ := json.MarshalIndent(s, "", "  ")
	// a temporary file of its own name, synced before it is renamed: two writers never share one, and a crash leaves the old state or the new, never a cut one
	tf, err := os.CreateTemp(filepath.Dir(path), ".restore-state-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tf.Name()) }()
	if _, err := tf.Write(b); err != nil {
		_ = tf.Close()
		return err
	}
	if err := tf.Sync(); err != nil {
		_ = tf.Close()
		return err
	}
	if err := tf.Close(); err != nil {
		return err
	}
	return os.Rename(tf.Name(), path)
}

var lsnOption = regexp.MustCompile(`^recovery_target_lsn=([0-9A-Fa-f]+/[0-9A-Fa-f]+)$`)

// Prepare is step 6: it restores the chain of the backup into pgdata.restore-<id> beside the data directory and writes down what the later steps need. The old directory
// is untouched. It refuses to run when the directory exists (a repeated step removes the half-made one first: only a directory that this restore made, by its name).
func (r *Restorer) Prepare(ctx context.Context, p Params) error {
	_, restoring, _, sp, err := r.paths(p)
	if err != nil {
		return err
	}
	if _, err := os.Stat(restoring); err == nil {
		// made by an earlier try of this very step, interrupted; the restore command never wrote into it twice
		if err := os.RemoveAll(restoring); err != nil {
			return fmt.Errorf("removing the half-made %s: %w", filepath.Base(restoring), err)
		}
	}
	var opts []string
	ro := engine.RestoreOpts{BinDir: p.BinDir, RestoreID: p.RestoreID, StateInstance: p.InstanceID, Instance: true, StartOptions: &opts}
	if err := r.Engine.Restore(ctx, p.Backup.Lineage, p.Backup, p.Target, restoring, ro); err != nil {
		return err
	}
	// the settings of design 13.2 step 6 that are not the target: archiving on and held (the helper keeps the files of the new timeline back), no summarizer (so that the
	// promotion waits for none), no recovery worker and no deadlock worker (the other groups are still paused)
	opts = append(opts, "archive_mode=always", "summarize_wal=off", "kingres_shard.recovery_interval=0", "kingres_shard.deadlock_check_interval=0")
	opts = append(opts, p.ExtraOptions...)
	st := state{Options: opts, WantLSN: p.WantLSN, Timeline: p.Target.Timeline}
	for _, o := range opts {
		if m := lsnOption.FindStringSubmatch(o); m != nil && st.WantLSN == "" {
			st.WantLSN = m[1]
		}
	}
	if err := writeState(sp, st); err != nil {
		_ = os.RemoveAll(restoring)
		return err
	}
	return nil
}

// Swap is step 7: the data directory becomes pgdata.before-restore-<id> and the restored one the data directory; then the archive of the instance is staged held. The
// instance must be stopped. A swap that already happened is recognised by the directories and only the staging is repeated.
func (r *Restorer) Swap(ctx context.Context, p Params, lin repo.Lineage) error {
	data, restoring, before, sp, err := r.paths(p)
	if err != nil {
		return err
	}
	up, err := r.Host.Running(ctx, p.InstanceID)
	if err != nil {
		return err
	}
	if up {
		return ErrNotStopped
	}
	_, restErr := os.Stat(restoring)
	_, beforeErr := os.Stat(before)
	noOld := false
	switch {
	case restErr == nil && beforeErr == nil:
		if _, derr := os.Stat(data); derr == nil {
			return fmt.Errorf("%s, %s and the data directory all exist: a swap that was cut short is not repeated by guess", filepath.Base(restoring), filepath.Base(before))
		}
		// the old directory was moved aside and the restored one was not moved in yet: the swap is finished
		if err := os.Rename(restoring, data); err != nil {
			return err
		}
	case restErr == nil:
		if _, derr := os.Stat(data); derr == nil {
			if err := os.Rename(data, before); err != nil {
				return err
			}
		} else {
			noOld = true
			// written before the restored directory is moved in, so that a rollback after a stop at any point knows there is no old directory to put back
			if err := markNoOld(sp); err != nil {
				return err
			}
		}
		if err := os.Rename(restoring, data); err != nil {
			return err
		}
	case beforeErr == nil:
		// swapped already
	default:
		if _, derr := os.Stat(data); derr == nil {
			// no old directory was ever there (an instance that was lost): the restored one is in place already
			break
		}
		return ErrNotPrepared
	}
	_ = noOld
	return r.Host.StageArchive(ctx, p.InstanceID, lin, archive.StateHold, false)
}

// StartPaused is step 8: the restored instance is started with the recovery options, replays to its target and pauses. It returns when the replay has reached the LSN
// that was asked; an instance that ended, or paused before it, fails with ErrShortOfTarget naming what was reached.
func (r *Restorer) StartPaused(ctx context.Context, p Params) (reached string, err error) {
	_, _, _, sp, err := r.paths(p)
	if err != nil {
		return "", err
	}
	st, err := readState(sp)
	if err != nil {
		return "", fmt.Errorf("the state of restore %d: %w", p.RestoreID, err)
	}
	if st.Promoted {
		// a run that goes on after a kingresd was started again: the instance is the restored primary and only has to run
		up, err := r.Host.Running(ctx, p.InstanceID)
		if err == nil && !up {
			err = r.Host.Start(ctx, p.InstanceID, st.Options)
		}
		return "promoted", err
	}
	// the restored directory has the access files of the instance as it was when the backup was taken: they are made right before it serves
	if h, ok := r.Host.(accessPreparer); ok {
		if err := h.PrepareAccess(ctx, p.InstanceID); err != nil {
			return "", fmt.Errorf("the access rules of the restored instance %d: %w", p.InstanceID, err)
		}
	}
	if up, err := r.Host.Running(ctx, p.InstanceID); err != nil {
		return "", err
	} else if !up {
		if err := r.Host.Start(ctx, p.InstanceID, st.Options); err != nil {
			return "", err
		}
	}
	timeout := p.PausedTimeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	return r.waitPaused(ctx, p.InstanceID, st.WantLSN, timeout)
}

func (r *Restorer) waitPaused(ctx context.Context, id int, want string, timeout time.Duration) (string, error) {
	end := time.Now().Add(timeout)
	refuses := r.AuthWait
	if refuses <= 0 {
		refuses = 30 * time.Second
	}
	var refusedSince time.Time
	var lastErr error
	for {
		if up, err := r.Host.Running(ctx, id); err != nil {
			return "", err
		} else if !up {
			return "", fmt.Errorf("%w: the instance ended while it replayed", ErrShortOfTarget)
		}
		c, err := r.Host.Conn(ctx, id)
		var pe *pgconn.PgError
		switch {
		case errors.As(err, &pe) && (pe.Code == "28P01" || pe.Code == "28000"):
			if refusedSince.IsZero() {
				refusedSince = time.Now()
			} else if time.Since(refusedSince) > refuses {
				return "", fmt.Errorf("the restored instance %d refuses the login of kingresd (see its pg_hba.conf and pg_ident.conf): %w", id, err)
			}
			lastErr = err
		case err != nil:
			refusedSince, lastErr = time.Time{}, err
		default:
			refusedSince = time.Time{}
		}
		if err == nil {
			var rec, paused bool
			var lsn string
			qerr := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&rec)
			if qerr == nil && !rec {
				_ = c.Close(context.WithoutCancel(ctx))
				return "", errors.New("the restored instance left recovery without a pause: it was promoted by its own settings")
			}
			if qerr == nil {
				qerr = c.QueryRow(ctx, `SELECT pg_is_wal_replay_paused(), coalesce(pg_last_wal_replay_lsn()::text, '')`).Scan(&paused, &lsn)
			}
			if qerr == nil && paused {
				ok := true
				if want != "" {
					ok, qerr = false, nil
					qerr = c.QueryRow(ctx, `SELECT pg_last_wal_replay_lsn() >= $1::pg_lsn`, want).Scan(&ok)
				}
				_ = c.Close(context.WithoutCancel(ctx))
				if qerr != nil {
					return "", qerr
				}
				if !ok {
					return "", fmt.Errorf("%w: the replay paused at %s, before %s", ErrShortOfTarget, lsn, want)
				}
				return lsn, nil
			}
			if qerr != nil {
				lastErr = qerr
			}
			_ = c.Close(context.WithoutCancel(ctx))
		}
		if time.Now().After(end) {
			if lastErr != nil {
				return "", fmt.Errorf("%w: no pause within %s; the last error was: %w", ErrShortOfTarget, timeout, lastErr)
			}
			return "", fmt.Errorf("%w: no pause within %s", ErrShortOfTarget, timeout)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Promote is step 9 for this instance: pg_promote() once the replay is paused at its target, and the number of the new timeline. Repeating it after it happened returns the
// same timeline.
func (r *Restorer) Promote(ctx context.Context, p Params) (timeline uint32, err error) {
	_, _, _, sp, err := r.paths(p)
	if err != nil {
		return 0, err
	}
	st, err := readState(sp)
	if err != nil {
		return 0, fmt.Errorf("the state of restore %d: %w", p.RestoreID, err)
	}
	if st.Promoted {
		return st.NewTimeline, nil
	}
	c, err := r.Host.Conn(ctx, p.InstanceID)
	if err != nil {
		return 0, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	var rec, paused bool
	if err := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&rec); err != nil {
		return 0, err
	}
	if rec {
		if err := c.QueryRow(ctx, `SELECT pg_is_wal_replay_paused()`).Scan(&paused); err != nil {
			return 0, err
		}
		if !paused {
			return 0, errors.New("the restored instance is still replaying: it is promoted only after its pause at the target")
		}
		var ok bool
		if err := c.QueryRow(ctx, `SELECT pg_promote(true, 120)`).Scan(&ok); err != nil {
			return 0, err
		}
		if !ok {
			return 0, errors.New("pg_promote did not finish within its time")
		}
	}
	// the timeline of the WAL that is written now: the control file names the new one only after the checkpoint of the end of recovery
	var tli int64
	if err := c.QueryRow(ctx, `SELECT ('x' || substr(pg_walfile_name(pg_current_wal_lsn()), 1, 8))::bit(32)::int`).Scan(&tli); err != nil {
		return 0, err
	}
	st.Promoted, st.NewTimeline = true, uint32(tli) //nolint:gosec // a timeline id is a small positive number
	if err := writeState(sp, st); err != nil {
		return 0, err
	}
	return st.NewTimeline, nil
}

// Settle is the part of step 12 that belongs to one instance: the temporary start options go (the instance is stopped and started once more with the managed settings
// only), the archive is released so that the held history file and the segments of the new timeline are pushed in order, and summarize_wal is turned on when summarize
// is set (the primary of its group).
func (r *Restorer) Settle(ctx context.Context, p Params, lin repo.Lineage, summarize bool) error {
	_, _, _, sp, err := r.paths(p)
	if err != nil {
		return err
	}
	st, err := readState(sp)
	if err != nil {
		return fmt.Errorf("the state of restore %d: %w", p.RestoreID, err)
	}
	if !st.Promoted {
		return errors.New("the instance was not promoted: there is nothing to settle")
	}
	if err := r.Host.Stop(ctx, p.InstanceID); err != nil {
		return err
	}
	if err := r.Host.StageArchive(ctx, p.InstanceID, lin, archive.StateActive, summarize); err != nil {
		return err
	}
	return r.Host.Start(ctx, p.InstanceID, nil)
}

// Rollback puts the old data directory back: the instance is stopped, the restored directory is moved aside as pgdata.failed-restore-<id> (kept for the inspection of the
// failure, removed with the old one by Cleanup) and the old one is renamed back. It is valid until Promote; after it the old data is an alternate history (ErrPromoted).
func (r *Restorer) Rollback(ctx context.Context, p Params, lin repo.Lineage, summarize bool) error {
	data, restoring, before, sp, err := r.paths(p)
	if err != nil {
		return err
	}
	st, stErr := readState(sp)
	if stErr == nil && st.Promoted {
		return ErrPromoted
	}
	if err := r.Host.Stop(ctx, p.InstanceID); err != nil {
		return err
	}
	if up, err := r.Host.Running(ctx, p.InstanceID); err != nil {
		return err
	} else if up {
		return ErrNotStopped
	}
	if stErr == nil && st.NoOld {
		// the instance directory was made for the restore: there is no old data directory to put back, so the restored one is moved aside and the instance has none, as it had
		// none before the swap
		if _, err := os.Stat(data); err == nil {
			if err := os.Rename(data, data+".failed-restore-"+strconv.Itoa(p.RestoreID)); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := os.Stat(before); err != nil {
		// nothing was swapped, or an earlier run put the old directory back: the data directory is the old one
		_ = os.RemoveAll(restoring)
		return r.ReleaseHeldArchive(ctx, p, lin, summarize)
	}
	if _, err := os.Stat(data); err == nil {
		if err := os.Rename(data, data+".failed-restore-"+strconv.Itoa(p.RestoreID)); err != nil {
			return err
		}
	}
	if err := os.Rename(before, data); err != nil {
		return err
	}
	// the archive of the old instance is what it was before the swap held it
	return r.Host.StageArchive(ctx, p.InstanceID, lin, archive.StateActive, summarize)
}

// archiveHolder is a Host that can say whether the archive of an instance is held (the state file says hold).
type archiveHolder interface {
	ArchiveHeld(id int) (bool, error)
}

// ReleaseHeldArchive stages the archive of an instance active again when its state file says hold. A rollback that was cut short after the old directory was back but before the
// archive was released is run again on a data directory that is the old one already, and without this the archive of the instance would stay held for ever.
func (r *Restorer) ReleaseHeldArchive(ctx context.Context, p Params, lin repo.Lineage, summarize bool) error {
	h, ok := r.Host.(archiveHolder)
	if !ok {
		return nil
	}
	held, err := h.ArchiveHeld(p.InstanceID)
	if err != nil || !held {
		return err
	}
	return r.Host.StageArchive(ctx, p.InstanceID, lin, archive.StateActive, summarize)
}

// Cleanup removes what a restore leaves: the old data directory, the directory of a rolled-back try and the state of the restore. It is called only on the
// administrator's typed request (backup.restore.cleanup), never by a timer.
func (r *Restorer) Cleanup(ctx context.Context, p Params) error {
	data, restoring, before, sp, err := r.paths(p)
	if err != nil {
		return err
	}
	for _, d := range []string{before, restoring, data + ".failed-restore-" + strconv.Itoa(p.RestoreID)} {
		if !strings.HasPrefix(filepath.Base(d), filepath.Base(data)+".") {
			return fmt.Errorf("refusing to remove %s", d)
		}
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	if err := os.Remove(sp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// OldSize is the size in bytes of what a cleanup would remove (the old data directory), for the report and the plan.
func (r *Restorer) OldSize(p Params) (int64, error) {
	_, _, before, _, err := r.paths(p)
	if err != nil {
		return 0, err
	}
	var n int64
	err = filepath.WalkDir(before, func(_ string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.Type().IsRegular() {
			if fi, ierr := d.Info(); ierr == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	return n, err
}

// markNoOld records in the state of the restore that the instance had no data directory before it, once.
func markNoOld(sp string) error {
	st, err := readState(sp)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || st.NoOld {
		return err
	}
	st.NoOld = true
	return writeState(sp, st)
}
