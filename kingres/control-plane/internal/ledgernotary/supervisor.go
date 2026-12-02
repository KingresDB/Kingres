// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"
)

// Timings of the supervision.
const (
	// RestartMin and RestartMax bound the wait before a validator that exited is started again (doubled each time it fails to stay up).
	RestartMin = time.Second
	RestartMax = time.Minute
	// StableAfter is how long a process must run before the next failure is treated as the first (the wait starts again at RestartMin).
	StableAfter = 2 * time.Minute
	// StopWait is how long a stop waits for the validator to leave after the interrupt before it is killed. CometBFT stops cleanly in a second or two.
	StopWait = 20 * time.Second
	// maxLine is the longest line of the output of the validator that is logged; a longer one is cut.
	maxLine = 2048
)

// SupervisorConfig describes the process that is kept running.
type SupervisorConfig struct {
	// Binary is the path of kingres-notary; Home its home directory (keys, configuration, data), API the address of its local API (the argument of -api).
	Binary, Home, API string
	// NoTrustPoint adds -no-trust-point: the genesis document is the only anchor of this validator (a validator that starts from the genesis).
	NoTrustPoint bool
	Log          *slog.Logger
	// Command builds the command (tests); the default is `Binary start -home Home -api API`.
	Command func(ctx context.Context) *exec.Cmd
	// Clock replaces time.Now (tests).
	Clock func() time.Time
	// Min and Max replace RestartMin and RestartMax (tests).
	Min, Max time.Duration
}

// SupervisorStatus is what the supervisor knows about the process.
type SupervisorStatus struct {
	Running  bool
	Since    time.Time
	Restarts int
	// LastExit describes how the last process ended ("exit status 2"), empty when none did; LastExitAt is when.
	LastExit   string
	LastExitAt time.Time
}

// Supervisor keeps one kingres-notary process running, like the instance manager keeps postgres: it starts it, restarts it with a growing wait
// when it exits, and stops it with an interrupt when the server stops. It never reads or writes the keys of the validator.
type Supervisor struct {
	cfg SupervisorConfig
	log *slog.Logger

	mu     sync.Mutex
	st     SupervisorStatus
	hold   bool // an operator stopped it: it is not restarted until Start
	cancel context.CancelFunc
	done   chan struct{}
}

// NewSupervisor checks the configuration.
func NewSupervisor(cfg SupervisorConfig) (*Supervisor, error) {
	if cfg.Command == nil {
		if cfg.Binary == "" || cfg.Home == "" || cfg.API == "" {
			return nil, errors.New("ledgernotary: the binary, the home directory and the API address of the notary are needed")
		}
		if _, err := CheckBase(cfg.API); err != nil {
			return nil, err
		}
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Min <= 0 {
		cfg.Min = RestartMin
	}
	if cfg.Max <= 0 {
		cfg.Max = RestartMax
	}
	return &Supervisor{cfg: cfg, log: cfg.Log}, nil
}

// listenAddr turns the base URL of the API into the host:port the process listens on.
func listenAddr(base string) string {
	b, _ := CheckBase(base)
	for _, p := range []string{"http://", "https://"} {
		if len(b) > len(p) && b[:len(p)] == p {
			return b[len(p):]
		}
	}
	return b
}

func (s *Supervisor) command(ctx context.Context) *exec.Cmd {
	if s.cfg.Command != nil {
		return s.cfg.Command(ctx)
	}
	args := []string{"start", "-home", s.cfg.Home, "-api", listenAddr(s.cfg.API)}
	if s.cfg.NoTrustPoint {
		args = append(args, "-no-trust-point")
	}
	return exec.CommandContext(ctx, s.cfg.Binary, args...) //nolint:gosec // the path is the operator's configuration, never a request
}

// Status returns the state of the process.
func (s *Supervisor) Status() SupervisorStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// Held says whether an operator stopped the process (it stays stopped until Start).
func (s *Supervisor) Held() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hold
}

// Start runs the supervision until ctx ends or Stop is called; it returns at once. A second Start while it runs does nothing.
func (s *Supervisor) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hold = false
	if s.cancel != nil {
		return
	}
	cctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.done = make(chan struct{})
	go s.loop(cctx, s.done)
}

// Stop ends the process (an interrupt, then a kill after StopWait) and keeps it from being restarted. It returns when the process has left.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.hold = true
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (s *Supervisor) loop(ctx context.Context, done chan struct{}) {
	defer close(done)
	wait := s.cfg.Min
	for ctx.Err() == nil {
		began := s.cfg.Clock()
		err := s.runOnce(ctx, began)
		ran := s.cfg.Clock().Sub(began)
		if ctx.Err() != nil {
			s.setExit(err, true)
			return
		}
		s.setExit(err, false)
		if ran >= StableAfter {
			wait = s.cfg.Min
		}
		s.log.Warn("the notary exited and is started again", "after", wait.String(), "ran", ran.Round(time.Second).String(), "exit", describe(err))
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if wait *= 2; wait > s.cfg.Max {
			wait = s.cfg.Max
		}
		s.mu.Lock()
		s.st.Restarts++
		s.mu.Unlock()
	}
}

func describe(err error) string {
	if err == nil {
		return "exit status 0"
	}
	return err.Error()
}

func (s *Supervisor) setExit(err error, stopped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Running = false
	s.st.LastExitAt = s.cfg.Clock().UTC()
	if stopped {
		s.st.LastExit = "stopped by kingresd"
	} else {
		s.st.LastExit = describe(err)
	}
}

// runOnce starts the process and waits for it. The output goes to the log line by line, cut at maxLine; the notary prints no key.
func (s *Supervisor) runOnce(ctx context.Context, began time.Time) error {
	cmd := s.command(ctx)
	if s.cfg.Command == nil {
		// the real command: a minimal environment (nothing of the environment of kingresd, which may hold tokens, reaches the validator), the home directory
		// checked, and the child tied to the life of kingresd; a test command keeps what its test gave it
		cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "TZ=UTC"}
		if err := checkHome(s.cfg.Home); err != nil {
			return err
		}
		confine(cmd)
	}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = StopWait
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("the notary did not start: %w", err)
	}
	s.mu.Lock()
	s.st.Running, s.st.Since = true, began.UTC()
	s.mu.Unlock()
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 4096), maxLine*4)
	for sc.Scan() {
		line := sc.Text()
		if len(line) > maxLine {
			line = line[:maxLine] + "..."
		}
		s.log.Info("kingres-notary", "line", line)
	}
	// a line longer than the buffer ends the scan: what follows is read and dropped, so that the process never blocks on a full pipe
	_, _ = io.Copy(io.Discard, out)
	return cmd.Wait()
}

// checkHome refuses to start a validator whose home directory other users can enter: it holds the validator key and its signing state. A home
// that does not exist is left to the notary itself to complain about (init makes it).
func checkHome(home string) error {
	st, err := os.Stat(home)
	if err != nil {
		return nil
	}
	if !st.IsDir() {
		return fmt.Errorf("the home directory of the notary %s is not a directory", home)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("the home directory of the notary %s is mode %04o: it holds the validator key, and group and others must have no access (chmod 0700)", home, st.Mode().Perm())
	}
	return nil
}
