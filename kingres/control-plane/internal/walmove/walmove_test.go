// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package walmove

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A fake instance: a flag for the postmaster, the control file, and the settings that the move writes.
type fakeHost struct {
	running    bool
	control    Control
	startErr   error
	walRoot    string
	walToken   string
	starts     int
	stopLeaves bool // the stop leaves the postmaster running (a shutdown that has not ended)
	verify     string
	stopWait   bool // the stop returns ErrStopWaitExceeded
}

func (h *fakeHost) Stop(context.Context) error {
	if h.stopWait {
		return fmt.Errorf("the instance is still shutting down: %w", ErrStopWaitExceeded)
	}
	if !h.stopLeaves {
		h.running = false
		h.control.State = "shut down"
	}
	return nil
}
func (h *fakeHost) Running() bool             { return h.running }
func (h *fakeHost) Control() (Control, error) { return h.control, nil }
func (h *fakeHost) Start(context.Context) error {
	if h.startErr != nil {
		return h.startErr
	}
	h.running = true
	h.starts++
	h.control.State = "in production"
	return nil
}
func (h *fakeHost) Verify(context.Context) string { return h.verify }
func (h *fakeHost) SetWalRoot(root, token string) error {
	h.walRoot, h.walToken = root, token
	return nil
}

var segs = map[string]string{
	"000000010000000000000001":         strings.Repeat("a", 4096),
	"000000010000000000000002":         strings.Repeat("b", 4096),
	"000000010000000000000003.partial": "p",
}

type rig struct {
	t      *testing.T
	p      Paths
	st     State
	h      *fakeHost
	root   string
	target string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	base := t.TempDir()
	r := &rig{t: t, root: filepath.Join(base, "walroot"), h: &fakeHost{running: true, control: Control{State: "in production", Checkpoint: "0/1000028", LSN: "0/2000000"}, walRoot: "", walToken: ""}}
	r.p = Paths{Dir: filepath.Join(base, "1"), Data: filepath.Join(base, "1", "pgdata")}
	must(t, os.MkdirAll(filepath.Join(r.p.Data, "pg_wal", "archive_status"), 0o700))
	for n, c := range segs {
		must(t, os.WriteFile(filepath.Join(r.p.Data, "pg_wal", n), []byte(c), 0o600))
	}
	must(t, os.WriteFile(filepath.Join(r.p.Data, "pg_wal", "archive_status", "000000010000000000000001.done"), nil, 0o600))
	r.target = filepath.Join(r.root, "1")
	must(t, os.MkdirAll(r.target, 0o700))
	must(t, os.WriteFile(filepath.Join(r.target, ".kingres-wal"), []byte("marker"), 0o600))
	r.st = State{Task: 7, Cluster: "c1", Instance: 1, Phase: Prepared, Source: filepath.Join(r.p.Data, "pg_wal"), Target: r.target, Token: "new", PreviousToken: "old", PreviousRoot: "", OrphanMinutes: 10}
	must(t, Save(r.p, r.st))
	return r
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// contentOK says that pg_wal of the data directory (the directory itself or through a link) holds every file of the original, byte for byte.
func (r *rig) contentOK() error {
	dir := filepath.Join(r.p.Data, "pg_wal")
	for n, c := range segs {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil || !bytes.Equal(b, []byte(c)) {
			return fmt.Errorf("%s is lost or changed: %v", n, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "archive_status", "000000010000000000000001.done")); err != nil {
		return err
	}
	return nil
}

func (r *rig) isLink() bool {
	fi, err := os.Lstat(filepath.Join(r.p.Data, "pg_wal"))
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestAMoveRunsToTheEndAndLeavesTheLinkAndTheState(t *testing.T) {
	r := newRig(t)
	must(t, Run(context.Background(), r.p, &r.st, r.h, nil))
	if !r.isLink() || r.contentOK() != nil {
		t.Fatalf("link %v, content %v", r.isLink(), r.contentOK())
	}
	if exists(r.p.moved(7)) || exists(r.p.stateFile()) {
		t.Error("the old directory or the state file is left")
	}
	if r.h.walRoot != r.root || r.h.walToken != "new" || r.h.starts != 1 || !r.h.running {
		t.Errorf("host %+v", r.h)
	}
}

// Every point of the move is a crash: the local recovery brings the instance to a safe state with nothing but the files, and a run again also gets to
// the end. Before the point of no return the recovery puts the old directory back and removes the copy; after it the new directory stays.
func TestEveryFaultPointEndsSafelyByRecoveryAndByARunAgain(t *testing.T) {
	// The points are found by a run that records them.
	var points []string
	probe := newRig(t)
	must(t, Run(context.Background(), probe.p, &probe.st, probe.h, func(pt string) error { points = append(points, pt); return nil }))
	if len(points) < 15 {
		t.Fatalf("points %v", points)
	}
	for i, pt := range points {
		pt := pt
		t.Run(fmt.Sprintf("%02d-%s", i, pt), func(t *testing.T) {
			// A crash at the point, then the recovery.
			r := newRig(t)
			err := Run(context.Background(), r.p, &r.st, r.h, func(p string) error {
				if p == pt {
					return errors.New("crash")
				}
				return nil
			})
			if err == nil && pt != "before:remove-state" {
				t.Fatalf("no crash at %s", pt)
			}
			if exists(r.p.stateFile()) {
				past := r.st.Phase.PastNoReturn()
				out, rerr := Recover(r.p, r.h, nil)
				if rerr != nil {
					t.Fatalf("recover: %v (%s)", rerr, out)
				}
				if err := r.contentOK(); err != nil {
					t.Fatalf("after the recovery: %v", err)
				}
				switch {
				case past && (out != Finished || !r.isLink() || exists(r.p.moved(7))):
					t.Errorf("past the point: %s, link %v", out, r.isLink())
				case !past && (out != RolledBack || r.isLink() || exists(r.p.moved(7)) || exists(r.target+"/pg_wal") || r.h.walToken != "old"):
					t.Errorf("before the point: %s, link %v, target %v, token %q", out, r.isLink(), exists(r.target+"/pg_wal"), r.h.walToken)
				}
				// The recovery is idempotent.
				if out2, err := Recover(r.p, r.h, nil); err != nil || out2 != AlreadyEnded {
					t.Errorf("second recovery: %s %v", out2, err)
				}
			}
			// A run again from the same crash reaches the end with the content intact.
			r2 := newRig(t)
			_ = Run(context.Background(), r2.p, &r2.st, r2.h, func(p string) error {
				if p == pt {
					return errors.New("crash")
				}
				return nil
			})
			if exists(r2.p.stateFile()) {
				st, _, err := Load(r2.p)
				must(t, err)
				must(t, Run(context.Background(), r2.p, &st, r2.h, nil))
				if !r2.isLink() || r2.contentOK() != nil || exists(r2.p.moved(7)) {
					t.Errorf("a run again: link %v, content %v", r2.isLink(), r2.contentOK())
				}
			}
		})
	}
}

// The recovery will not roll back an instance that something started after the stop: the control file shows another checkpoint.
func TestTheRecoveryRefusesAnInstanceThatWasStartedAgainstTheRules(t *testing.T) {
	r := newRig(t)
	_ = Run(context.Background(), r.p, &r.st, r.h, func(p string) error {
		if p == "before:swapped" {
			return errors.New("crash")
		}
		return nil
	})
	r.h.control.Checkpoint = "0/9999999"
	out, err := Recover(r.p, r.h, nil)
	if !errors.Is(err, ErrControlMoved) || out != NeedsOperator {
		t.Fatalf("%s %v", out, err)
	}
	if !r.isLink() && !exists(r.p.moved(7)) {
		t.Error("files changed by a refused recovery")
	}
	st, _, _ := Load(r.p)
	if st.Ended != "" {
		t.Error("a refused recovery ended the move")
	}
}

func TestTheRecoveryRefusesARunningInstance(t *testing.T) {
	r := newRig(t)
	_ = Run(context.Background(), r.p, &r.st, r.h, func(p string) error {
		if p == "before:copying" {
			return errors.New("crash")
		}
		return nil
	})
	r.h.running = true
	if out, err := Recover(r.p, r.h, nil); !errors.Is(err, ErrNotStopped) || out != NeedsOperator {
		t.Fatalf("%s %v", out, err)
	}
}

// A stop that has not ended is not a stop: no step after it goes on.
func TestNoStepFollowsAStopThatHasNotEnded(t *testing.T) {
	r := newRig(t)
	r.h.stopLeaves = true
	err := Run(context.Background(), r.p, &r.st, r.h, nil)
	if !errors.Is(err, ErrNotStopped) || r.st.Phase != Stopped {
		t.Fatalf("%v at %s", err, r.st.Phase)
	}
	if exists(r.target + "/pg_wal") {
		t.Error("a copy was started")
	}
}

// A copy that differs from the source is refused before the swap; the old directory is untouched and the phase stays copying.
func TestACorruptCopyIsRefusedBeforeTheSwap(t *testing.T) {
	r := newRig(t)
	must(t, os.MkdirAll(filepath.Join(r.target, "pg_wal"), 0o700))
	// A segment of the right size and the wrong bytes under its final name (a bit that flipped on the device).
	must(t, os.WriteFile(filepath.Join(r.target, "pg_wal", "000000010000000000000001"), []byte(strings.Repeat("z", 4096)), 0o600))
	err := Run(context.Background(), r.p, &r.st, r.h, nil)
	if !errors.Is(err, ErrCopyMismatch) || r.st.Phase != Copying {
		t.Fatalf("%v at %s", err, r.st.Phase)
	}
	if r.isLink() || exists(r.p.moved(7)) || r.contentOK() != nil {
		t.Error("the old directory was touched")
	}
}

// The rollback never removes a pg_wal it did not make: a link elsewhere, or a directory with files, stops it.
func TestTheRollbackTouchesOnlyWhatItMade(t *testing.T) {
	r := newRig(t)
	_ = Run(context.Background(), r.p, &r.st, r.h, func(p string) error {
		if p == "before:swapped" {
			return errors.New("crash")
		}
		return nil
	})
	must(t, os.Remove(r.p.pgwal()))
	must(t, os.Symlink("/somewhere/else", r.p.pgwal()))
	if out, err := Recover(r.p, r.h, nil); !errors.Is(err, ErrUnexpectedState) || out != NeedsOperator {
		t.Fatalf("a foreign link: %s %v", out, err)
	}
	must(t, os.Remove(r.p.pgwal()))
	must(t, os.MkdirAll(r.p.pgwal(), 0o700))
	must(t, os.WriteFile(filepath.Join(r.p.pgwal(), "000000010000000000000009"), []byte("x"), 0o600))
	if _, err := Recover(r.p, r.h, nil); !errors.Is(err, ErrUnexpectedState) {
		t.Fatalf("a directory with files: %v", err)
	}
	if !exists(filepath.Join(r.p.pgwal(), "000000010000000000000009")) {
		t.Error("a file of a directory that was not made by the move was removed")
	}
}

// A directory below the root that holds anything but the marker and the copy is left in place by the rollback.
func TestTheRollbackLeavesADirectoryWithForeignFiles(t *testing.T) {
	r := newRig(t)
	must(t, os.WriteFile(filepath.Join(r.target, "other"), []byte("x"), 0o600))
	_ = Run(context.Background(), r.p, &r.st, r.h, func(p string) error {
		if p == "before:copied" {
			return errors.New("crash")
		}
		return nil
	})
	if out, err := Recover(r.p, r.h, nil); err != nil || out != RolledBack {
		t.Fatalf("%s %v", out, err)
	}
	if !exists(filepath.Join(r.target, "other")) || exists(filepath.Join(r.target, "pg_wal")) {
		t.Error("the directory with a foreign file was removed, or the copy stayed")
	}
}

func TestAnInstanceWithoutAMoveHasNothingToRecover(t *testing.T) {
	r := newRig(t)
	must(t, os.Remove(r.p.stateFile()))
	if out, err := Recover(r.p, r.h, nil); err != nil || out != NoMove {
		t.Fatalf("%s %v", out, err)
	}
}

// The point of no return is the phase starting, and no other.
func TestThePointOfNoReturnIsStarting(t *testing.T) {
	for _, p := range order {
		want := p == Starting || p == Started || p == Cleanup || p == Done
		if p.PastNoReturn() != want {
			t.Errorf("%s: %v", p, p.PastNoReturn())
		}
	}
}

// Every step that follows the stop checks again that the instance is stopped: a postmaster that appears before the swap ends the step.
func TestTheSwapIsRefusedWhenSomethingStartedTheInstance(t *testing.T) {
	r := newRig(t)
	err := Run(context.Background(), r.p, &r.st, r.h, func(p string) error {
		if p == "before:swapping" {
			r.h.running = true
		}
		return nil
	})
	if !errors.Is(err, ErrNotStopped) || r.isLink() || exists(r.p.moved(7)) {
		t.Fatalf("%v, link %v", err, r.isLink())
	}
}

// A shutdown that is still running after walMove.stopWaitMinutes pauses the move with the state and nothing else: no copy, no rollback, the old pg_wal
// untouched. A run again (the resume) asks for the stop again and goes to the end.
func TestAShutdownThatOutlastsTheWaitPausesTheMoveAndKeepsTheState(t *testing.T) {
	r := newRig(t)
	r.h.stopWait = true
	err := Run(context.Background(), r.p, &r.st, r.h, nil)
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("want ErrPaused, got %v", err)
	}
	st, ok, lerr := Load(r.p)
	if lerr != nil || !ok || st.Phase != Stopping || st.PauseReason != PauseStopWaitExceeded {
		t.Fatalf("the state after the pause: %+v ok %v err %v", st, ok, lerr)
	}
	if exists(r.target+"/pg_wal") || r.isLink() || r.contentOK() != nil {
		t.Error("the files were touched by a move that is paused at the stop")
	}
	r.h.stopWait = false
	st.PauseReason = ""
	must(t, Run(context.Background(), r.p, &st, r.h, nil))
	if !r.isLink() || r.contentOK() != nil || r.h.starts != 1 {
		t.Fatalf("the resume did not finish: link %v content %v starts %d", r.isLink(), r.contentOK(), r.h.starts)
	}
}

// A check of the phase started that fails is a warning: the move pauses with the reason, the instance runs on the new directory, and the resume
// finishes the cleanup without asking the check again.
func TestAFailedCheckAfterTheStartIsAWarningNeverARollback(t *testing.T) {
	r := newRig(t)
	r.h.verify = "the standby does not stream"
	err := Run(context.Background(), r.p, &r.st, r.h, nil)
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("want ErrPaused, got %v", err)
	}
	st, _, _ := Load(r.p)
	if st.Phase != Cleanup || st.PauseReason != PauseStartedWithWarning || st.Warning == "" {
		t.Fatalf("state: %+v", st)
	}
	if !r.isLink() || !r.h.running || r.h.starts != 1 {
		t.Error("the instance does not run on the new directory")
	}
	if !exists(r.p.moved(7)) {
		t.Error("the old directory is removed before an operator looked at the warning")
	}
	// The local recovery of a move in this state keeps the new directory (after the point of no return nothing is renamed back).
	if out, err := Recover(r.p, r.h, nil); err != nil || out != Finished || !r.isLink() || r.contentOK() != nil {
		t.Fatalf("recover: %s %v", out, err)
	}
}

func TestAFailedCheckThenResumeEndsTheMove(t *testing.T) {
	r := newRig(t)
	r.h.verify = "pg_ls_waldir lists nothing"
	_ = Run(context.Background(), r.p, &r.st, r.h, nil)
	st, _, _ := Load(r.p)
	st.PauseReason = ""
	r.h.verify = "" // the second run does not look again: the phase is cleanup
	must(t, Run(context.Background(), r.p, &st, r.h, nil))
	if exists(r.p.moved(7)) || exists(r.p.stateFile()) {
		t.Error("the resume did not clean up")
	}
}

// A cancel of the run before the point of no return stops the copy and leaves the state for the recovery.
func TestACanceledRunStopsBeforeTheCopyAndTheStateStaysForTheRecovery(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	err := Run(ctx, r.p, &r.st, r.h, func(p string) error {
		if p == "before:copying" {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if out, err := Recover(r.p, r.h, nil); err != nil || out != RolledBack || r.isLink() || r.contentOK() != nil {
		t.Fatalf("recover: %s %v", out, err)
	}
}

// The check at the top of every phase: a cancel that arrives while a phase that does not look at the context runs is seen before the next phase begins,
// so the copy is not even started (no directory is made below the root).
func TestACancelIsSeenBeforeTheNextPhaseBegins(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	err := Run(ctx, r.p, &r.st, r.h, func(p string) error {
		if p == "before:stopped" {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if r.st.Phase != Copying {
		t.Fatalf("the move went on to %s", r.st.Phase)
	}
	if exists(r.target + "/pg_wal") {
		t.Error("the copy was started after the cancel")
	}
}

// A state that is not there must not make a resume loop for ever: the move of an instance with no state file has nothing to run.
func TestARunWithAnEmptyStateEndsAtOnce(t *testing.T) {
	r := newRig(t)
	st := State{}
	done := make(chan error, 1)
	go func() { done <- Run(context.Background(), r.p, &st, r.h, nil) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a run of a state with no phase must not succeed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a run of a state with no phase loops")
	}
}
