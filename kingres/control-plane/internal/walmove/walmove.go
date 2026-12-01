// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package walmove is the local part of the move of the WAL of one instance into the WAL root (phase 20, design section 17, the task wal.move): the
// state file, the phases that are written before the action they announce, the copy with the instance stopped, the swap of pg_wal for a link, and
// the local recovery that brings an interrupted move to a safe state with no leader, no task and no system database. The task of the leader that
// calls it, the guard of the manager and the exclusion triggers are built around it; this package decides nothing about roles or switches.
//
// The rule of the whole package: before the point of no return (the phase starting) the old pg_wal is never changed except by a rename that the
// recovery can reverse, and after it nothing is ever renamed back, because the instance may have written WAL into the new directory.
package walmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Phase is where a move of one instance is. The state is written before the action the phase announces.
type Phase string

// The phases, in order.
const (
	Prepared Phase = "prepared"
	Stopping Phase = "stopping"
	Stopped  Phase = "stopped"
	Copying  Phase = "copying"
	Copied   Phase = "copied"
	Swapping Phase = "swapping"
	Swapped  Phase = "swapped"
	// Starting is the point of no return.
	Starting Phase = "starting"
	Started  Phase = "started"
	Cleanup  Phase = "cleanup"
	Done     Phase = "done"
)

var order = []Phase{Prepared, Stopping, Stopped, Copying, Copied, Swapping, Swapped, Starting, Started, Cleanup, Done}

func (p Phase) index() int {
	for i, x := range order {
		if x == p {
			return i
		}
	}
	return -1
}

// PastNoReturn says that the instance may have written WAL into the new directory.
func (p Phase) PastNoReturn() bool { return p.index() >= Starting.index() }

// StateFile is the name of the state file, beside pgdata (never in it, so a base backup does not copy it).
const StateFile = "wal-move.json"

// State is the content of the state file.
type State struct {
	Task    int64  `json:"task"`
	Cluster string `json:"cluster"`
	// Instance is the directory id of the instance.
	Instance int   `json:"instance"`
	Phase    Phase `json:"phase"`
	// Source is the pg_wal the instance has now (a directory in the data directory, or the link target of an earlier move), Target the new one.
	Source         string `json:"source"`
	Target         string `json:"target"`
	Token          string `json:"token"`
	PreviousToken  string `json:"previousToken"`
	PreviousRoot   string `json:"previousWalRoot"`
	StopLSN        string `json:"stopLsn,omitempty"`
	StopCheckpoint string `json:"stopCheckpoint,omitempty"`
	OrphanMinutes  int    `json:"orphanMinutes"`
	// StopWaitMinutes is how long the stop waits for the shutdown (walMove.stopWaitMinutes) and Server the id of this server (the markers of the root name it).
	StopWaitMinutes int    `json:"stopWaitMinutes,omitempty"`
	Server          string `json:"server,omitempty"`
	PauseReason     string `json:"pauseReason,omitempty"`
	// Warning is what the checks of the phase started found wrong (the pause reason startedWithWarning); the instance runs.
	Warning string `json:"warning,omitempty"`
	// Ended is rolledBackLocally or finishedLocally once the local recovery ended the move.
	Ended string `json:"ended,omitempty"`
}

// Paths are the places of one instance.
type Paths struct {
	// Dir is the instance directory (it holds pgdata and the state file).
	Dir string
	// Data is the data directory; its pg_wal is the directory or the link that is moved.
	Data string
}

func (p Paths) stateFile() string { return filepath.Join(p.Dir, StateFile) }
func (p Paths) pgwal() string     { return filepath.Join(p.Data, "pg_wal") }
func (p Paths) moved(task int64) string {
	return filepath.Join(p.Data, fmt.Sprintf("pg_wal.kingres-moved-%d", task))
}

// Control is what pg_controldata says.
type Control struct {
	// Checkpoint is the location of the latest checkpoint (its redo location names the segment that is compared).
	Checkpoint string
	// State is "shut down" or "shut down in recovery" for an instance that was stopped cleanly.
	State string
	LSN   string
}

// Host is the instance as the move sees it. Every call that follows the stop re-checks that the instance is stopped.
type Host interface {
	// RequestStop asks for the fast shutdown and waits for the postmaster to end, without giving up while it runs (up to the limit the caller set).
	Stop(ctx context.Context) error
	// Running says that a postmaster of the instance exists (also one that is still shutting down).
	Running() bool
	Control() (Control, error)
	// Start starts the instance (a primary through the lease manager's path), taking up no staged memory change.
	Start(ctx context.Context) error
	// SetWalRoot writes the WalRoot and WalToken of the local settings (empty root: none).
	SetWalRoot(root, token string) error
	// Verify is the check of the phase started on the running instance: the data directory it reports, a WAL directory that lists files, and the
	// streaming of a standby or of the standbys of a primary. It returns the sentence of what is wrong, or "" when everything holds. A wrong answer is
	// a warning, never a rollback: the instance may have written WAL into the new directory.
	Verify(ctx context.Context) string
}

// Fault is called at the named points of the move and of the recovery; a non-nil error stops the function there (tests, and the injection of a crash).
type Fault func(point string) error

func hit(f Fault, point string) error {
	if f == nil {
		return nil
	}
	return f(point)
}

// Errors.
var (
	ErrNotStopped      = errors.New("walmove: the instance is not stopped")
	ErrControlMoved    = errors.New("walmove: the control file no longer shows the checkpoint of the stop; something started the instance")
	ErrCopyMismatch    = errors.New("walmove: the copy differs from the source")
	ErrWrongMarker     = errors.New("walmove: the marker of the target is not ours")
	ErrNeedsOperator   = errors.New("walmove: needs an operator")
	ErrUnexpectedState = errors.New("walmove: the state file does not fit the files")
	// ErrStopWaitExceeded is what Host.Stop returns when the shutdown has been requested and still runs after walMove.stopWaitMinutes. The shutdown goes
	// on by itself, so the move pauses with the state instead of failing.
	ErrStopWaitExceeded = errors.New("walmove: the shutdown of the instance did not end in time")
	// ErrPaused is what Run returns after it recorded a pause reason in the state file (stopWaitExceeded, startedWithWarning): not a failure.
	ErrPaused = errors.New("walmove: the move is paused")
)

// The pause reasons that the server records in the state file (the others, serverUnreachable and claimedByLoop, are the leader's).
const (
	PauseStopWaitExceeded   = "stopWaitExceeded"
	PauseStartedWithWarning = "startedWithWarning"
)

// Save writes the state atomically and fsyncs it and its directory.
func Save(p Paths, st State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := p.stateFile() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, p.stateFile()); err != nil {
		return err
	}
	return syncDir(p.Dir)
}

// Load reads the state; ok is false when the instance has no move.
func Load(p Paths) (State, bool, error) {
	b, err := os.ReadFile(p.stateFile())
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil || st.Phase.index() < 0 {
		return State{}, false, fmt.Errorf("walmove: the state file is not valid: %v", err)
	}
	return st, true, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// advance writes the new phase before the action it announces.
func advance(p Paths, st *State, next Phase) error {
	st.Phase = next
	return Save(p, *st)
}

// Run drives the move of one instance from the phase in the state to Done, doing only what the state says is missing, so that a run again after a
// change of leader, a crash of kingresd or a reboot is safe. It returns at the first error; the state says where it was.
func Run(ctx context.Context, p Paths, st *State, h Host, fault Fault) error {
	for st.Phase != Done {
		if err := ctx.Err(); err != nil {
			return err // the leader asked for a rollback before the point of no return: the state says where the move was
		}
		if err := hit(fault, "before:"+string(st.Phase)); err != nil {
			return err
		}
		switch st.Phase {
		case Prepared:
			if err := advance(p, st, Stopping); err != nil {
				return err
			}
		case Stopping:
			if err := h.Stop(ctx); err != nil {
				if errors.Is(err, ErrStopWaitExceeded) {
					// The shutdown goes on by itself and is never reported as "not stopped" while it runs: the task pauses with the state, and a
					// resume asks for the stop again (a stop of an instance that has ended is a no-op).
					st.PauseReason = PauseStopWaitExceeded
					if serr := Save(p, *st); serr != nil {
						return serr
					}
					return ErrPaused
				}
				return err
			}
			if err := advance(p, st, Stopped); err != nil {
				return err
			}
		case Stopped:
			if err := checkStopped(h); err != nil {
				return err
			}
			c, err := h.Control()
			if err != nil {
				return err
			}
			st.StopLSN, st.StopCheckpoint = c.LSN, c.Checkpoint
			if err := advance(p, st, Copying); err != nil {
				return err
			}
		case Copying:
			if err := checkStopped(h); err != nil {
				return err
			}
			if err := copyWAL(ctx, st, fault); err != nil {
				return err
			}
			if err := advance(p, st, Copied); err != nil {
				return err
			}
		case Copied:
			if err := advance(p, st, Swapping); err != nil {
				return err
			}
		case Swapping:
			if err := checkStopped(h); err != nil {
				return err
			}
			if err := swap(p, st, fault); err != nil {
				return err
			}
			if err := advance(p, st, Swapped); err != nil {
				return err
			}
		case Swapped:
			if err := h.SetWalRoot(filepath.Dir(st.Target), st.Token); err != nil {
				return err
			}
			// The point of no return is written before the start is issued.
			if err := advance(p, st, Starting); err != nil {
				return err
			}
		case Starting:
			if err := h.Start(ctx); err != nil {
				return err
			}
			if err := advance(p, st, Started); err != nil {
				return err
			}
		case Started:
			if w := h.Verify(ctx); w != "" {
				// A check that does not pass is a warning on the task, never a rollback. The move goes on to the cleanup at the resume, which an
				// operator (or a cancel, after which the local recovery finishes the cleanup) decides; the instance runs meanwhile.
				st.Warning, st.PauseReason = w, PauseStartedWithWarning
				if err := advance(p, st, Cleanup); err != nil {
					return err
				}
				return ErrPaused
			}
			if err := advance(p, st, Cleanup); err != nil {
				return err
			}
		case Cleanup:
			if err := cleanup(p, st); err != nil {
				return err
			}
			if err := advance(p, st, Done); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: the phase %q is not one of the move", ErrUnexpectedState, st.Phase)
		}
	}
	if err := hit(fault, "before:remove-state"); err != nil {
		return err
	}
	if err := os.Remove(p.stateFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDir(p.Dir)
}

// checkStopped is the check that every step after the stop makes: no live postmaster and a control file that says the shutdown was clean.
func checkStopped(h Host) error {
	if h.Running() {
		return ErrNotStopped
	}
	c, err := h.Control()
	if err != nil {
		return err
	}
	if c.State != "shut down" && c.State != "shut down in recovery" {
		return fmt.Errorf("%w: pg_controldata says %q", ErrNotStopped, c.State)
	}
	return nil
}

// copyWAL copies every file and directory of the source into target/pg_wal, each file to a temporary name, fsynced and renamed, then compares the
// size of every file and the bytes of the segment of the checkpoint.
func copyWAL(ctx context.Context, st *State, fault Fault) error {
	dst := filepath.Join(st.Target, "pg_wal")
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	n := 0
	err := filepath.WalkDir(st.Source, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, _ := filepath.Rel(st.Source, path)
		to := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0o700)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("walmove: %s is not a regular file", path)
		}
		if fi, err := os.Stat(to); err == nil {
			if si, err := d.Info(); err == nil && fi.Size() == si.Size() {
				return nil // copied by an earlier run of this step
			}
		}
		if err := copyFile(path, to); err != nil {
			return err
		}
		n++
		return hit(fault, fmt.Sprintf("copy:%d", n))
	})
	if err != nil {
		return err
	}
	return compare(st.Source, dst)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	tmp := to + ".kingres-tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, to); err != nil {
		return err
	}
	return syncDir(filepath.Dir(to))
}

// compare checks the name and the size of every file of the source in the copy, and the bytes of every segment (a name of 24 hex digits).
func compare(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		a, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(filepath.Join(dst, rel))
		if err != nil || len(a) != len(b) {
			return fmt.Errorf("%w: %s", ErrCopyMismatch, rel)
		}
		if isSegment(filepath.Base(path)) && string(a) != string(b) {
			return fmt.Errorf("%w: %s differs", ErrCopyMismatch, rel)
		}
		return nil
	})
}

func isSegment(n string) bool {
	if len(n) != 24 {
		return false
	}
	for _, c := range n {
		if !strings.ContainsRune("0123456789ABCDEF", c) {
			return false
		}
	}
	return true
}

// swap renames pg_wal to pg_wal.kingres-moved-<task>, links the copy in its place and syncs the data directory. A run again finds what is done.
func swap(p Paths, st *State, fault Fault) error {
	link, moved := p.pgwal(), p.moved(st.Task)
	dst := filepath.Join(st.Target, "pg_wal")
	if _, err := os.Lstat(moved); errors.Is(err, fs.ErrNotExist) {
		if err := os.Rename(link, moved); err != nil {
			return err
		}
		if err := syncDir(p.Data); err != nil {
			return err
		}
	}
	if err := hit(fault, "swap:renamed"); err != nil {
		return err
	}
	if t, err := os.Readlink(link); err != nil || t != dst {
		if err == nil {
			_ = os.Remove(link)
		}
		if err := os.Symlink(dst, link); err != nil {
			return err
		}
	}
	return syncDir(p.Data)
}

// cleanup removes the old directory (never before the point of no return has been passed: the caller runs it in the phase cleanup only).
func cleanup(p Paths, st *State) error {
	if err := os.RemoveAll(p.moved(st.Task)); err != nil {
		return err
	}
	// A move from one instance directory to another below the root also removes the old one, only when its marker is ours: the caller of the task
	// does that, because only it knows the markers; this package never removes a directory it cannot name.
	return syncDir(p.Data)
}

// Outcome is what the local recovery did.
type Outcome string

// The outcomes of Recover.
const (
	NoMove        Outcome = "noMove"
	RolledBack    Outcome = "rolledBackLocally"
	Finished      Outcome = "finishedLocally"
	NeedsOperator Outcome = "needsOperator"
	AlreadyEnded  Outcome = "alreadyEnded"
)

// Recover brings an interrupted move of one instance to a safe state, with nothing but the state file and the files (the local recovery). Before the
// point of no return it rolls back: the old pg_wal is put back and the new directory is removed; after it, it keeps the new directory and completes
// the cleanup. It never starts the instance: the caller starts a standby, and a primary goes through the lease manager's path. When something is not
// as the state says (the control file shows another checkpoint: something started the instance), it changes nothing and says needsOperator.
func Recover(p Paths, h Host, fault Fault) (Outcome, error) {
	st, ok, err := Load(p)
	if err != nil {
		return NeedsOperator, err
	}
	if !ok {
		return NoMove, nil
	}
	if st.Ended != "" {
		return AlreadyEnded, nil
	}
	if st.Phase.PastNoReturn() {
		if err := hit(fault, "recover:finish"); err != nil {
			return NeedsOperator, err
		}
		if _, err := os.Lstat(p.moved(st.Task)); err == nil || !errors.Is(err, fs.ErrNotExist) {
			if err := os.RemoveAll(p.moved(st.Task)); err != nil {
				return NeedsOperator, err
			}
		}
		st.Ended = string(Finished)
		st.Phase = Done
		if err := Save(p, st); err != nil {
			return NeedsOperator, err
		}
		return Finished, nil
	}
	// Before the point of no return: the instance must be stopped, and untouched since the stop when the stop was recorded.
	// Until the stop was recorded nothing was changed, and an instance that still runs (or is shutting down) is simply left to do so.
	if st.Phase.index() >= Stopped.index() && h.Running() {
		return NeedsOperator, ErrNotStopped
	}
	if st.StopCheckpoint != "" {
		c, err := h.Control()
		if err != nil {
			return NeedsOperator, err
		}
		if c.Checkpoint != st.StopCheckpoint {
			return NeedsOperator, ErrControlMoved
		}
	}
	if err := hit(fault, "recover:rollback"); err != nil {
		return NeedsOperator, err
	}
	if err := rollback(p, &st); err != nil {
		return NeedsOperator, err
	}
	if err := hit(fault, "recover:rollback-done"); err != nil {
		return NeedsOperator, err
	}
	if err := h.SetWalRoot(st.PreviousRoot, st.PreviousToken); err != nil {
		return NeedsOperator, err
	}
	if err := removeTarget(&st); err != nil {
		return NeedsOperator, err
	}
	st.Ended = string(RolledBack)
	if err := Save(p, st); err != nil {
		return NeedsOperator, err
	}
	return RolledBack, nil
}

// rollback puts the old pg_wal back. Only when pg_wal.kingres-moved-<task> exists is pg_wal removed, and only when it is a link at the target or a
// directory with nothing but empty archive_status and summaries (what an instance may have made at a start); anything else is never touched.
func rollback(p Paths, st *State) error {
	link, moved := p.pgwal(), p.moved(st.Task)
	if _, err := os.Lstat(moved); errors.Is(err, fs.ErrNotExist) {
		return nil // the rename never happened: pg_wal is the old one
	}
	if fi, err := os.Lstat(link); err == nil {
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			t, _ := os.Readlink(link)
			if t != filepath.Join(st.Target, "pg_wal") {
				return fmt.Errorf("%w: pg_wal is a link to %s", ErrUnexpectedState, t)
			}
			if err := os.Remove(link); err != nil {
				return err
			}
		case fi.IsDir():
			if !onlyEmptyDirs(link) {
				return fmt.Errorf("%w: pg_wal holds files", ErrUnexpectedState)
			}
			if err := os.RemoveAll(link); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%w: pg_wal is not a directory or a link", ErrUnexpectedState)
		}
	}
	if err := os.Rename(moved, link); err != nil {
		return err
	}
	return syncDir(p.Data)
}

func onlyEmptyDirs(dir string) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if !e.IsDir() || (e.Name() != "archive_status" && e.Name() != "summaries") {
			return false
		}
		if sub, err := os.ReadDir(filepath.Join(dir, e.Name())); err != nil || len(sub) != 0 {
			return false
		}
	}
	return true
}

// removeTarget removes the copy and the directory this move made below the root. The directory is removed only when it holds nothing but its marker
// and the pg_wal of the copy; a directory with anything else is left and reported by the caller.
func removeTarget(st *State) error {
	pgwal := filepath.Join(st.Target, "pg_wal")
	if err := os.RemoveAll(pgwal); err != nil {
		return err
	}
	ents, err := os.ReadDir(st.Target)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.Name() != ".kingres-wal" {
			return nil // somebody else's file: the directory stays
		}
	}
	return os.RemoveAll(st.Target)
}
