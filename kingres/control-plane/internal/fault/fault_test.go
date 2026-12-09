// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package fault

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNilHookInjectsNothing(t *testing.T) {
	var h *Hook
	if h.OutboundBlocked("a") || h.InboundBlocked("a") || h.ClockOffset() != 0 {
		t.Fatal("a nil hook must inject nothing")
	}
	if New("") != nil {
		t.Fatal("an empty directory must give a nil hook")
	}
}

func TestHookFollowsTheFile(t *testing.T) {
	dir := t.TempDir()
	h := New(dir)
	at := time.Unix(1000, 0)
	h.now = func() time.Time { return at }
	if h.OutboundBlocked("b") {
		t.Fatal("no file, no fault")
	}
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
	}
	write(`{"blockOutbound":["b"],"blockInbound":["*"],"clockOffsetMs":5000}`)
	if !h.OutboundBlocked("b") || h.OutboundBlocked("c") || !h.InboundBlocked("anyone") || h.ClockOffset() != 5*time.Second {
		t.Fatal("the file was not applied")
	}
	write(`{`) // half written
	if h.OutboundBlocked("b") {
		t.Fatal("an unreadable file means no faults")
	}
}

func TestPreloadRestartKill(t *testing.T) {
	var nilHook *Hook
	if nilHook.PreloadRestartKilled(3) {
		t.Fatal("a nil hook kills nothing")
	}
	dir := t.TempDir()
	h := New(dir)
	at := time.Unix(1000, 0)
	h.now = func() time.Time { return at }
	if h.PreloadRestartKilled(3) {
		t.Fatal("no file, no fault")
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"preloadRestartKill":[3,7]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	at = at.Add(time.Second)
	if !h.PreloadRestartKilled(3) || !h.PreloadRestartKilled(7) || h.PreloadRestartKilled(4) {
		t.Fatal("only the listed instances are cut")
	}
}

// TestTheWalMoveExitPointEndsTheProcessOnlyAtItsPoint runs the hook in a child process: the point named in the file ends it with status 137, any other
// point and a nil hook let it through.
func TestTheWalMoveExitPointEndsTheProcessOnlyAtItsPoint(t *testing.T) {
	if dir := os.Getenv("KINGRES_FAULT_CHILD_DIR"); dir != "" {
		h := New(dir)
		if os.Getenv("KINGRES_FAULT_CHILD_NIL") == "1" {
			h = nil
		}
		if err := h.WalMovePoint("before:stopped"); err != nil {
			os.Exit(3)
		}
		// the point twice (two instances of one move): the second reach is the one that ends the process when the file says skip 1
		for i := 0; i < 2; i++ {
			if err := h.WalMovePoint("copy:3"); err != nil {
				os.Exit(3)
			}
			if i == 0 {
				_, _ = os.Stdout.WriteString("first\n")
			}
		}
		os.Exit(0)
	}
	dir := t.TempDir()
	var lastOut string
	run := func(spec string, nilHook bool) int {
		if spec != "" {
			if err := os.WriteFile(filepath.Join(dir, FileName), []byte(spec), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestTheWalMoveExitPointEndsTheProcessOnlyAtItsPoint$")
		cmd.Env = append(os.Environ(), "KINGRES_FAULT_CHILD_DIR="+dir)
		if nilHook {
			cmd.Env = append(cmd.Env, "KINGRES_FAULT_CHILD_NIL=1")
		}
		out, err := cmd.Output()
		lastOut = string(out)
		if err == nil {
			return 0
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		t.Fatal(err)
		return -1
	}
	if got := run("", false); got != 0 {
		t.Fatalf("no file: exit %d, want 0", got)
	}
	if got := run(`{"walMoveExitPoint":"copy:3"}`, false); got != 137 {
		t.Fatalf("the named point: exit %d, want 137", got)
	}
	if got := run(`{"walMoveExitPoint":"copy:3","walMoveExitSkip":1}`, false); got != 137 || !strings.Contains(lastOut, "first") {
		t.Fatalf("a skipped first reach: exit %d, output %q (the first reach must pass and the second end the process)", got, lastOut)
	}
	if got := run(`{"walMoveExitPoint":"copy:3","walMoveExitSkip":2}`, false); got != 0 {
		t.Fatalf("a skip of 2 with two reaches: exit %d, want 0", got)
	}
	if got := run(`{"walMoveExitPoint":"copy:4"}`, false); got != 0 {
		t.Fatalf("another point: exit %d, want 0", got)
	}
	if got := run(`{"walMoveExitPoint":"copy:3"}`, true); got != 0 {
		t.Fatalf("a nil hook: exit %d, want 0", got)
	}
}

// The hold point stands the move still while the fault file names it and lets it go on when the file changes (the tests of the guards of an instance
// under a move run on it); a point that is not named passes at once.
func TestTheWalMoveHoldPointHoldsUntilTheFileChanges(t *testing.T) {
	dir := t.TempDir()
	h := New(dir)
	write := func(s string) {
		tmp := filepath.Join(dir, ".t")
		if err := os.WriteFile(tmp, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, FileName)); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"walMoveHoldPoint":"copy:1","walMoveHoldSkip":1}`)
	start := time.Now()
	if err := h.WalMovePoint("before:stopped"); err != nil || time.Since(start) > time.Second {
		t.Fatalf("another point was held: %v after %v", err, time.Since(start))
	}
	if err := h.WalMovePoint("copy:1"); err != nil || time.Since(start) > time.Second {
		t.Fatalf("the first reach (skipped) was held: %v after %v", err, time.Since(start))
	}
	done := make(chan time.Duration, 1)
	go func() {
		s := time.Now()
		_ = h.WalMovePoint("copy:1")
		done <- time.Since(s)
	}()
	select {
	case d := <-done:
		t.Fatalf("the named point passed after %v while the file held it", d)
	case <-time.After(700 * time.Millisecond):
	}
	write(`{}`)
	select {
	case d := <-done:
		if d < 600*time.Millisecond {
			t.Fatalf("held for only %v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the move was not let go when the file changed")
	}
}

func TestMonitorDiskUsedFollowsTheFile(t *testing.T) {
	var nilHook *Hook
	if _, ok := nilHook.MonitorDiskUsed(); ok {
		t.Fatal("a nil hook must inject nothing")
	}
	dir := t.TempDir()
	h := New(dir)
	at := time.Unix(1000, 0)
	h.now = func() time.Time { return at }
	if _, ok := h.MonitorDiskUsed(); ok {
		t.Fatal("no file, no fault")
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"monitorDiskUsedPercent":96}`), 0o600); err != nil {
		t.Fatal(err)
	}
	at = at.Add(time.Second)
	if v, ok := h.MonitorDiskUsed(); !ok || v != 96 {
		t.Fatalf("got %v %v", v, ok)
	}
}

// The closure hold point stands a closing task still while the fault file names it and lets it go on when the file changes; a point that is not named, and a nil hook,
// pass at once, and the skip lets the first reaches pass.
func TestTheClosureHoldPointHoldsUntilTheFileChanges(t *testing.T) {
	var none *Hook
	none.ClosurePoint("closure:door:after")
	dir := t.TempDir()
	h := New(dir)
	write := func(s string) {
		tmp := filepath.Join(dir, ".t")
		if err := os.WriteFile(tmp, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, FileName)); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"closureHoldPoint":"closure:copy:before","closureHoldSkip":1,"closureHoldMaxSeconds":30}`)
	start := time.Now()
	h.ClosurePoint("closure:door:after")
	h.ClosurePoint("closure:copy:before")
	if time.Since(start) > time.Second {
		t.Fatalf("another point, or the skipped reach, was held for %v", time.Since(start))
	}
	done := make(chan time.Duration, 1)
	go func() {
		s := time.Now()
		h.ClosurePoint("closure:copy:before")
		done <- time.Since(s)
	}()
	select {
	case d := <-done:
		t.Fatalf("the named point passed after %v while the file held it", d)
	case <-time.After(700 * time.Millisecond):
	}
	write(`{}`)
	select {
	case d := <-done:
		if d < 600*time.Millisecond {
			t.Fatalf("held for only %v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the closure was not let go when the file changed")
	}
}

// The hold ends by itself at ClosureHoldMaxSeconds, so a test that forgets to clear the file does not leave a database closed for ever.
func TestTheClosureHoldPointEndsAtItsLimit(t *testing.T) {
	dir := t.TempDir()
	h := New(dir)
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"closureHoldPoint":"closure:open:before","closureHoldMaxSeconds":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	h.ClosurePoint("closure:open:before")
	if d := time.Since(start); d < 900*time.Millisecond || d > 4*time.Second {
		t.Fatalf("the hold lasted %v, want about one second", d)
	}
}

// The exit point ends the process with status 137 only at its point, and only after the skipped reaches (run in a child process).
func TestTheClosureExitPointEndsTheProcessOnlyAtItsPoint(t *testing.T) {
	if os.Getenv("KINGRES_FAULT_CHILD") == "1" {
		h := New(os.Getenv("KINGRES_FAULT_DIR"))
		h.ClosurePoint("closure:door:after")
		h.ClosurePoint("closure:copy:before") // the first reach is skipped
		os.Stdout.WriteString("alive after the skipped reach\n")
		h.ClosurePoint("closure:copy:before")
		os.Stdout.WriteString("not reached\n")
		return
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"closureExitPoint":"closure:copy:before","closureExitSkip":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestTheClosureExitPointEndsTheProcessOnlyAtItsPoint$")
	cmd.Env = append(os.Environ(), "KINGRES_FAULT_CHILD=1", "KINGRES_FAULT_DIR="+dir)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 137 {
		t.Fatalf("the child did not end with 137: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "alive after the skipped reach") || strings.Contains(string(out), "not reached") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestLeaseBlackoutLastsFromTheStartOfTheProcessOnly(t *testing.T) {
	var nilHook *Hook
	if nilHook.LeaseBlackout() {
		t.Fatal("a nil hook blacks nothing out")
	}
	dir := t.TempDir()
	h := New(dir)
	at := h.started
	h.now = func() time.Time { return at }
	if h.LeaseBlackout() {
		t.Fatal("no file, no blackout")
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"leaseBlackoutSeconds":10}`), 0o600); err != nil {
		t.Fatal(err)
	}
	at = at.Add(5 * time.Second)
	if !h.LeaseBlackout() {
		t.Fatal("the process is younger than the blackout")
	}
	at = at.Add(6 * time.Second)
	if h.LeaseBlackout() {
		t.Fatal("the blackout is over after its seconds")
	}
}
