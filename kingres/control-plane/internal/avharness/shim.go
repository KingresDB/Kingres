// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

//go:embed timeshim/kgtimeshim.c
var shimSource []byte

var (
	shimOnce sync.Once
	shimLib  string
	shimErr  error
)

// shim is the clock shim of one node: a directory of PostgreSQL programs whose pg_ctl loads kgtimeshim.so, and the
// file of offsets the library reads.
type shim struct {
	binDir  string
	offFile string
	mu      sync.Mutex
	off     [3]int64 // realtime, boottime, monotonic, nanoseconds
}

// buildShimLib compiles the library once per test process, into a directory of its own.
func buildShimLib() (string, error) {
	shimOnce.Do(func() {
		dir, err := os.MkdirTemp(os.Getenv("KINGRES_TEST_ROOT"), "kgshim-")
		if err != nil {
			shimErr = err
			return
		}
		src := filepath.Join(dir, "kgtimeshim.c")
		if shimErr = os.WriteFile(src, shimSource, 0o600); shimErr != nil {
			return
		}
		lib := filepath.Join(dir, "kgtimeshim.so")
		cc := os.Getenv("CC")
		if cc == "" {
			cc = "gcc"
		}
		if out, err := exec.Command(cc, "-shared", "-fPIC", "-O2", "-o", lib, src, "-ldl").CombinedOutput(); err != nil { //nolint:gosec // the compiler of the test machine, fixed arguments
			shimErr = fmt.Errorf("building the clock shim: %v\n%s", err, out)
			return
		}
		shimLib = lib
	})
	return shimLib, shimErr
}

// newShim makes the program directory of the node: every program of the real installation is a symbolic link,
// except pg_ctl, which is a script that loads the shim and runs the real pg_ctl (pg_ctl starts the postmaster, so the
// whole instance runs with the shim; the instance manager runs its programs with a clean environment, which is why the
// preload is set here and not by the test).
func newShim(n *clustertest.Node) (*shim, error) {
	lib, err := buildShimLib()
	if err != nil {
		return nil, err
	}
	real := pgtest.BinDir()
	s := &shim{binDir: filepath.Join(n.Dir, "pgbin"), offFile: filepath.Join(n.Dir, "timeshim.off")}
	if err := os.MkdirAll(s.binDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(s.offFile, make([]byte, 24), 0o600); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.Name() == "pg_ctl" {
			continue
		}
		if err := os.Symlink(filepath.Join(real, e.Name()), filepath.Join(s.binDir, e.Name())); err != nil {
			return nil, err
		}
	}
	script := fmt.Sprintf("#!/bin/sh\nLD_PRELOAD='%s'\nKG_TIMESHIM_FILE='%s'\nexport LD_PRELOAD KG_TIMESHIM_FILE\nexec '%s' \"$@\"\n", lib, s.offFile, filepath.Join(real, "pg_ctl"))
	if err := os.WriteFile(filepath.Join(s.binDir, "pg_ctl"), []byte(script), 0o700); err != nil { //nolint:gosec // an executable script of the test
		return nil, err
	}
	return s, nil
}

// set writes the three offsets; the library sees them at its next clock call.
func (s *shim) set(realtime, boottime, monotonic time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.off = [3]int64{int64(realtime), int64(boottime), int64(monotonic)}
	buf := make([]byte, 24)
	for i, v := range s.off {
		binary.LittleEndian.PutUint64(buf[i*8:], uint64(v)) //nolint:gosec // two's complement, as the library reads it
	}
	f, err := os.OpenFile(s.offFile, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.WriteAt(buf, 0)
	return err
}

// add moves the clocks by the given amounts from where they are.
func (s *shim) add(realtime, boottime, monotonic time.Duration) error {
	s.mu.Lock()
	cur := s.off
	s.mu.Unlock()
	return s.set(time.Duration(cur[0])+realtime, time.Duration(cur[1])+boottime, time.Duration(cur[2])+monotonic)
}
