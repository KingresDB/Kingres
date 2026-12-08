// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestHelperNotary is not a test: it is the process the supervisor starts in the tests (the test binary itself). KINGRES_NOTARY_HELPER names what it does:
// "exit N" ends with the status N after printing a line, "run" prints a line and runs until it is interrupted, "long" prints a line longer than the
// buffer of the supervisor and then runs.
func TestHelperNotary(t *testing.T) {
	mode := os.Getenv("KINGRES_NOTARY_HELPER")
	if mode == "" {
		t.Skip("a helper process of the supervisor tests")
	}
	if log := os.Getenv("KINGRES_NOTARY_HELPER_LOG"); log != "" {
		f, _ := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		fmt.Fprintf(f, "start %s\n", strings.Join(os.Args[len(os.Args)-1:], " "))
		f.Close()
	}
	fmt.Println("kingres-notary helper started")
	switch {
	case strings.HasPrefix(mode, "exit "):
		var n int
		fmt.Sscan(strings.TrimPrefix(mode, "exit "), &n)
		os.Exit(n)
	case mode == "long":
		fmt.Println(strings.Repeat("x", 64<<10))
		fallthrough
	default:
		time.Sleep(time.Minute)
	}
	os.Exit(0)
}

func helperCommand(mode, log string) func(ctx context.Context) *exec.Cmd {
	return func(ctx context.Context) *exec.Cmd {
		c := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperNotary$")
		c.Env = append(os.Environ(), "KINGRES_NOTARY_HELPER="+mode, "KINGRES_NOTARY_HELPER_LOG="+log)
		return c
	}
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func starts(t *testing.T, log string) int {
	b, _ := os.ReadFile(log)
	return strings.Count(string(b), "start")
}

func TestSupervisorRestartsAProcessThatExitsAndReportsHow(t *testing.T) {
	log := filepath.Join(t.TempDir(), "starts")
	s, err := NewSupervisor(SupervisorConfig{Command: helperCommand("exit 3", log), Min: 10 * time.Millisecond, Max: 40 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, "three starts", func() bool { return starts(t, log) >= 3 })
	st := s.Status()
	if st.Restarts < 2 || !strings.Contains(st.LastExit, "exit status 3") || st.LastExitAt.IsZero() {
		t.Fatalf("%+v", st)
	}
	s.Stop()
	if s.Status().Running || !s.Held() {
		t.Fatalf("after Stop: %+v held %v", s.Status(), s.Held())
	}
	n := starts(t, log)
	time.Sleep(150 * time.Millisecond)
	if starts(t, log) != n {
		t.Fatal("a process was started after Stop")
	}
}

func TestSupervisorStopInterruptsAndStartRunsItAgain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the interrupt of a process is a unix signal; on windows the supervisor falls back to the kill after StopWait")
	}
	log := filepath.Join(t.TempDir(), "starts")
	s, err := NewSupervisor(SupervisorConfig{Command: helperCommand("run", log), Min: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, "the process", func() bool { return s.Status().Running })
	s.Start(ctx) // a second Start does nothing
	time.Sleep(100 * time.Millisecond)
	if starts(t, log) != 1 {
		t.Fatalf("%d processes after two Starts", starts(t, log))
	}
	began := time.Now()
	s.Stop()
	if time.Since(began) > 10*time.Second {
		t.Fatal("Stop waited for the kill")
	}
	if st := s.Status(); st.Running || st.LastExit != "stopped by kingresd" {
		t.Fatalf("%+v", st)
	}
	s.Start(ctx)
	waitFor(t, "the second process", func() bool { return starts(t, log) == 2 && s.Status().Running })
	if s.Held() {
		t.Fatal("still held after Start")
	}
	s.Stop()
}

func TestSupervisorSurvivesAnOutputLineLongerThanItsBuffer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("see above")
	}
	log := filepath.Join(t.TempDir(), "starts")
	s, err := NewSupervisor(SupervisorConfig{Command: helperCommand("long", log), Min: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, "the process", func() bool { return s.Status().Running })
	time.Sleep(300 * time.Millisecond)
	if st := s.Status(); !st.Running || st.Restarts != 0 {
		t.Fatalf("the process stopped or was restarted over a long line: %+v", st)
	}
	s.Stop()
}

func TestSupervisorCommandAndConfiguration(t *testing.T) {
	if _, err := NewSupervisor(SupervisorConfig{}); err == nil {
		t.Error("an empty configuration was accepted")
	}
	if _, err := NewSupervisor(SupervisorConfig{Binary: "/b", Home: "/h", API: "127.0.0.1:1"}); err == nil {
		t.Error("an API address without a scheme was accepted")
	}
	s, err := NewSupervisor(SupervisorConfig{Binary: "/opt/kingres/bin/kingres-notary", Home: "/var/lib/kingres/notary", API: "http://127.0.0.1:26658", NoTrustPoint: true})
	if err != nil {
		t.Fatal(err)
	}
	cmd := s.command(context.Background())
	want := []string{"/opt/kingres/bin/kingres-notary", "start", "-home", "/var/lib/kingres/notary", "-api", "127.0.0.1:26658", "-no-trust-point"}
	if strings.Join(cmd.Args, " ") != strings.Join(want, " ") {
		t.Fatalf("%v", cmd.Args)
	}
	s2, _ := NewSupervisor(SupervisorConfig{Binary: "/b", Home: "/h", API: "http://127.0.0.1:26658"})
	if got := s2.command(context.Background()).Args; strings.Contains(strings.Join(got, " "), "-no-trust-point") {
		t.Fatalf("the genesis-only anchor is on without being asked for: %v", got)
	}
}
