// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
)

// The cluster of the phase 8 harness is formed by code that takes a testing.TB
// (clustertest, avharness, pgtest). A chaos run is a command or a test of its
// own, so it brings its own TB: the embedded nil interface satisfies the
// unexported method of testing.TB, and the methods that the cluster code
// calls are written here. A failure stops the goroutine that called it with a
// panic that Start recovers; a failure on another goroutine is not
// recoverable (the cluster code reports from the forming goroutine only).

type fatal struct{ msg string }

type tb struct {
	testing.TB
	mu       sync.Mutex
	name     string
	cleanups []func()
	failed   bool
	dirs     []string
	log      func(string)
}

func newTB(name string, log func(string)) *tb { return &tb{name: name, log: log} }

func (t *tb) Helper()      {}
func (t *tb) Name() string { return t.name }
func (t *tb) Failed() bool { t.mu.Lock(); defer t.mu.Unlock(); return t.failed }
func (t *tb) Fail()        { t.mu.Lock(); t.failed = true; t.mu.Unlock() }
func (t *tb) FailNow()     { t.Fail(); panic(fatal{"FailNow"}) }
func (t *tb) Log(a ...any) { t.out(fmt.Sprint(a...)) }
func (t *tb) Logf(f string, a ...any) {
	t.out(fmt.Sprintf(f, a...))
}
func (t *tb) out(s string) {
	if t.log != nil {
		t.log(s)
	}
}
func (t *tb) Error(a ...any) { t.Fail(); t.Log(a...) }
func (t *tb) Errorf(f string, a ...any) {
	t.Fail()
	t.Logf(f, a...)
}
func (t *tb) Fatal(a ...any) {
	t.Fail()
	msg := fmt.Sprint(a...)
	t.out(msg)
	panic(fatal{msg})
}
func (t *tb) Fatalf(f string, a ...any) {
	t.Fail()
	msg := fmt.Sprintf(f, a...)
	t.out(msg)
	panic(fatal{msg})
}
func (t *tb) Skip(a ...any)            { panic(fatal{"skipped: " + fmt.Sprint(a...)}) }
func (t *tb) Skipf(f string, a ...any) { panic(fatal{"skipped: " + fmt.Sprintf(f, a...)}) }
func (t *tb) SkipNow()                 { panic(fatal{"skipped"}) }
func (t *tb) Skipped() bool            { return false }
func (t *tb) Setenv(k, v string)       { _ = os.Setenv(k, v) }
func (t *tb) Cleanup(f func())         { t.mu.Lock(); t.cleanups = append(t.cleanups, f); t.mu.Unlock() }
func (t *tb) TempDir() string {
	// an empty KINGRES_TEST_ROOT would make MkdirTemp use /tmp, which a Tier 0 run never does (design 5.3 rule 14): refuse (review L3)
	root := os.Getenv("KINGRES_TEST_ROOT")
	if root == "" {
		t.Fatalf("KINGRES_TEST_ROOT is empty: the temporary directories of a run belong in the budget file system")
	}
	d, err := os.MkdirTemp(root, "avworld-")
	if err != nil {
		t.Fatalf("temporary directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// runCleanups runs the registered functions, last first, once.
func (t *tb) runCleanups() {
	t.mu.Lock()
	fs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(fs) - 1; i >= 0; i-- {
		func() {
			defer func() { _ = recover() }()
			fs[i]()
		}()
	}
}

// guard runs f and turns a failure of the cluster code into an error.
func guard(f func()) (err error) {
	defer func() {
		switch r := recover().(type) {
		case nil:
		case fatal:
			err = fmt.Errorf("%s", strings.TrimSpace(r.msg))
		default:
			panic(r)
		}
	}()
	f()
	return nil
}
