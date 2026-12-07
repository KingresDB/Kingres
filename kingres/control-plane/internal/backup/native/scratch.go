// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// scratchGate counts the scratch instances of this process: restore.scratchPerServer of them run at once, the others wait (design 12, "one scratch instance at a time per
// server, by default"). The count is per process because the tasks that start a scratch instance run in this process.
var scratchGate = struct {
	mu     sync.Mutex
	active int
	wake   chan struct{}
}{wake: make(chan struct{})}

// acquireScratch waits until fewer than max scratch instances run and counts one more; the function it returns gives the place back (once).
func acquireScratch(ctx context.Context, max int) (func(), error) {
	if max < 1 {
		max = 1
	}
	for {
		scratchGate.mu.Lock()
		if scratchGate.active < max {
			scratchGate.active++
			scratchGate.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					scratchGate.mu.Lock()
					scratchGate.active--
					w := scratchGate.wake
					scratchGate.wake = make(chan struct{})
					scratchGate.mu.Unlock()
					close(w)
				})
			}, nil
		}
		w := scratchGate.wake
		scratchGate.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-w:
		}
	}
}

// A scratch instance (design 15.3) is a restored directory started as a paused hot standby: read-only by the instance itself, never promoted, with its own
// configuration, on a unix socket that only the service user can open (peer, mapped to the role kingresd of the restored data) and a loopback port that rejects everyone.

var plainDir = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)

// maxSocketPath is the longest path of a unix socket (107 bytes on Linux, less the name PostgreSQL gives the file).
const maxSocketPath = 107 - len("/.s.PGSQL.65535")

// Scratch is a running scratch instance.
type Scratch struct {
	Dir, SocketDir string
	Port           int
	bin            string
	// release gives the place of the instance back to the gate (see acquireScratch).
	release func()
}

// freeLoopbackPort picks a port that is free now; the start is retried when another process takes it before the bind.
func freeLoopbackPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// StartScratch starts the restored directory dir (made by Restore with Scratch set) and returns when it accepts connections. The caller waits for the target with
// WaitPaused and stops it with Stop.
func (e *Engine) StartScratch(ctx context.Context, dir, bin string) (*Scratch, error) {
	if !plainDir.MatchString(dir) {
		return nil, fmt.Errorf("the scratch directory %q is not a plain absolute path", dir)
	}
	release, err := acquireScratch(ctx, engine.LimitsOf(ctx).ScratchPerServer)
	if err != nil {
		return nil, err
	}
	sc, err := e.startScratch(ctx, dir, bin)
	if err != nil {
		release()
		return nil, err
	}
	sc.release = release
	return sc, nil
}

func (e *Engine) startScratch(ctx context.Context, dir, bin string) (*Scratch, error) {
	sock := filepath.Join(dir, "s")
	if len(sock) > maxSocketPath {
		return nil, fmt.Errorf("the scratch directory is too deep for a unix socket (%d bytes, at most %d): choose a shorter scratch root", len(sock), maxSocketPath)
	}
	if err := os.MkdirAll(sock, 0o700); err != nil {
		return nil, err
	}
	var last error
	for try := 0; try < 4; try++ {
		port, err := freeLoopbackPort()
		if err != nil {
			return nil, err
		}
		logPath := filepath.Join(dir, "scratch.log")
		opts := fmt.Sprintf("-p %d -c unix_socket_directories=%s", port, sock)
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_ctl"), "-D", dir, "-l", logPath, "-o", opts, "-w", "-t", "180", "start") //nolint:gosec // the programs of the PostgreSQL install
		// pg_ctl and the postmaster run the restore command of the repository: a test build of kingresd gives them its test settings (the same as for an instance).
		if te := instance.TestEnv(); len(te) > 0 {
			cmd.Env = append(os.Environ(), te...)
		}
		out, err := cmd.CombinedOutput()
		if err == nil {
			return &Scratch{Dir: dir, SocketDir: sock, Port: port, bin: bin}, nil
		}
		lb, _ := os.ReadFile(logPath)
		last = fmt.Errorf("starting the scratch instance: %w: %s %s", err, strings.TrimSpace(string(out)), tail(string(lb), 1500))
		if !strings.Contains(string(lb), "Address already in use") {
			break
		}
	}
	return nil, last
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// Conn opens a session to a database of the scratch instance as the role kingresd over the socket.
func (s *Scratch) Conn(ctx context.Context, db string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return nil, err
	}
	cfg.Host, cfg.Port, cfg.User, cfg.Database = s.SocketDir, uint16(s.Port), "kingresd", db
	cfg.TLSConfig = nil
	return pgx.ConnectConfig(ctx, cfg)
}

func (s *Scratch) logTail() string {
	b, _ := os.ReadFile(filepath.Join(s.Dir, "scratch.log"))
	return tail(string(b), 1500)
}

// WaitPaused waits until recovery has reached its target and paused. A scratch whose postmaster ended (a recovery that ends before its target is a FATAL) fails with
// the end of its log; a scratch that is still replaying at the timeout fails too.
func (s *Scratch) WaitPaused(ctx context.Context, timeout time.Duration) error {
	end := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(filepath.Join(s.Dir, "postmaster.pid")); err != nil {
			return fmt.Errorf("the scratch instance ended before it reached its target: %s", s.logTail())
		}
		if c, err := s.Conn(ctx, "postgres"); err == nil {
			// pg_is_wal_replay_paused() is an error outside recovery, so the two questions are asked one after the other
			var rec, paused bool
			qerr := c.QueryRow(ctx, `SELECT pg_is_in_recovery()`).Scan(&rec)
			if qerr == nil && !rec {
				_ = c.Close(context.WithoutCancel(ctx))
				return errors.New("the scratch instance left recovery without a pause: it would have been promoted")
			}
			if qerr == nil {
				qerr = c.QueryRow(ctx, `SELECT pg_is_wal_replay_paused()`).Scan(&paused)
			}
			_ = c.Close(context.WithoutCancel(ctx))
			if qerr == nil && paused {
				return nil
			}
		}
		if time.Now().After(end) {
			return fmt.Errorf("the scratch instance did not reach its target within %s: %s", timeout, s.logTail())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Stop stops the instance at once (a scratch has nothing to keep) and is safe to call when it is not running.
func (s *Scratch) Stop(ctx context.Context) error {
	if s.release != nil {
		defer s.release()
	}
	cmd := exec.CommandContext(context.WithoutCancel(ctx), filepath.Join(s.bin, "pg_ctl"), "-D", s.Dir, "-m", "immediate", "-w", "-t", "60", "stop") //nolint:gosec // the programs of the PostgreSQL install
	out, err := cmd.CombinedOutput()
	if err != nil && !strings.Contains(string(out), "does not exist") && !strings.Contains(string(out), "not running") {
		return fmt.Errorf("stopping the scratch instance: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Remove stops the instance and deletes its directory.
func (s *Scratch) Remove(ctx context.Context) error {
	err := s.Stop(ctx)
	if rerr := os.RemoveAll(s.Dir); err == nil {
		err = rerr
	}
	return err
}

var _ = strconv.Itoa
