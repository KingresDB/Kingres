// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Every function of this package that writes the recorded or the managed settings (saveSettings, WriteManaged) takes the lock of the settings of the instance, or is
// one of the listed exceptions. A writer that reads, changes and saves without the lock can erase a field that a standby, a failover or a port change wrote in between.
func TestEveryWriterOfTheSettingsHoldsTheSettingsLock(t *testing.T) {
	// The exceptions are matched by file, receiver and name. writeManagedLocked is called by writers that hold the lock (the guard checks them like any other writer).
	allowed := map[string]string{
		"manager.go|Manager|Init":               "creates the instance: nothing else knows it yet",
		"standby.go|Manager|InitStandby":        "creates the instance: nothing else knows it yet",
		"adopt.go|Manager|Adopt":                "makes the instance again in a directory that is gone (a restore): nothing else knows it yet",
		"trust.go|Manager|saveSettings":         "the primitive itself",
		"manager.go|Manager|writeManagedLocked": "its callers hold the lock; the guard checks each of them",
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var bad []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f) //nolint:gosec // a source file of this package
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var firstWrite, firstLock token.Pos
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch fun := c.Fun.(type) {
				case *ast.SelectorExpr:
					name = fun.Sel.Name
				case *ast.Ident:
					name = fun.Name
				}
				switch name {
				case "saveSettings", "WriteManaged", "writeManagedLocked":
					if firstWrite == 0 || c.Pos() < firstWrite {
						firstWrite = c.Pos()
					}
				case "settingsLock":
					if firstLock == 0 || c.Pos() < firstLock {
						firstLock = c.Pos()
					}
				}
				return true
			})
			if firstWrite != 0 && (firstLock == 0 || firstLock > firstWrite) {
				recv := ""
				if fn.Recv != nil && len(fn.Recv.List) == 1 {
					switch x := fn.Recv.List[0].Type.(type) {
					case *ast.StarExpr:
						if id, ok := x.X.(*ast.Ident); ok {
							recv = id.Name
						}
					case *ast.Ident:
						recv = x.Name
					}
				}
				if _, ok := allowed[f+"|"+recv+"|"+fn.Name.Name]; !ok {
					bad = append(bad, f+": "+recv+"."+fn.Name.Name)
				}
			}
		}
	}
	if len(bad) > 0 {
		t.Fatalf("these functions write the settings without taking the settings lock first (use changeSaved or Modify, or list the exception with its reason): %v", bad)
	}
}

// lostWhileHeld runs write (another writer that takes the settings lock, as Modify does) from the hook that runs between the read and the write of the writer under
// test. A writer that holds the lock makes it wait, and it runs on the settings the writer saved; a writer that does not hold it is overwritten by its own older copy.
func lostWhileHeld(t *testing.T, m *Manager, id int, other func()) (finish func()) {
	t.Helper()
	var wg sync.WaitGroup
	afterSettingsRead = func(int) {
		afterSettingsRead = nil
		wg.Add(1)
		go func() { defer wg.Done(); other() }()
		time.Sleep(300 * time.Millisecond) // long enough for a writer without the lock to be through
	}
	t.Cleanup(func() { afterSettingsRead = nil })
	return wg.Wait
}

func lockTestManager(t *testing.T) (*Manager, int) {
	t.Helper()
	m := newFakeManager(t, &fakeServer{})
	return m, newStandbyDir(t, m, 5433, false)
}

func TestStageKeepsAStandbyFieldWrittenMeanwhile(t *testing.T) {
	m, id := lockTestManager(t)
	finish := lostWhileHeld(t, m, id, func() {
		_ = m.Modify(id, func(s *ManagedSettings) error { s.NodeConninfo = "host=other port=5433"; return nil })
	})
	if err := m.Stage(id, MemoryState{MemoryMegabytes: 4096}, 1, "r", time.Now()); err != nil {
		t.Fatal(err)
	}
	finish()
	s, _ := m.Settings(id)
	if s.Staged == nil || s.NodeConninfo != "host=other port=5433" {
		t.Fatalf("staged=%v conninfo=%q: a writer's change was lost", s.Staged, s.NodeConninfo)
	}
}

func TestSetWalPlacementKeepsAStandbyFieldWrittenMeanwhile(t *testing.T) {
	m, id := lockTestManager(t)
	finish := lostWhileHeld(t, m, id, func() {
		_ = m.Modify(id, func(s *ManagedSettings) error { s.NodeConninfo = "host=other port=5433"; return nil })
	})
	if err := m.SetWalPlacement(id, "/var/lib/kingres/wal", "tok"); err != nil {
		t.Fatal(err)
	}
	finish()
	s, _ := m.Settings(id)
	if s.WalRoot == "" || s.NodeConninfo != "host=other port=5433" {
		t.Fatalf("root=%q conninfo=%q: a writer's change was lost", s.WalRoot, s.NodeConninfo)
	}
}

func TestTheRollbackOfAStagedChangeKeepsAFieldWrittenMeanwhile(t *testing.T) {
	m, id := lockTestManager(t)
	if err := m.Stage(id, MemoryState{MemoryMegabytes: 4096}, 1, "r", time.Now()); err != nil {
		t.Fatal(err)
	}
	// A restart whose start fails: the rollback runs with the settings of the moment, and a standby field written meanwhile stays.
	finish := lostWhileHeld(t, m, id, func() {
		_ = m.Modify(id, func(s *ManagedSettings) error { s.NodeConninfo = "host=other port=5433"; return nil })
	})
	cur, _ := m.Settings(id)
	if err := m.rollbackStaged(id, cur, nil); err != nil {
		t.Fatal(err)
	}
	finish()
	s, _ := m.Settings(id)
	if s.Staged != nil || s.NodeConninfo != "host=other port=5433" {
		t.Fatalf("staged=%v conninfo=%q after the rollback", s.Staged, s.NodeConninfo)
	}
}

var _ = filepath.Join

// The rollback must not write back the copy that the restart read before the start: a field written while the instance started stays.
func TestTheRollbackOfAStagedChangeDoesNotWriteBackAnOlderCopy(t *testing.T) {
	m, id := lockTestManager(t)
	if err := m.Stage(id, MemoryState{MemoryMegabytes: 4096}, 1, "r", time.Now()); err != nil {
		t.Fatal(err)
	}
	before, _ := m.Settings(id)
	if err := m.Modify(id, func(s *ManagedSettings) error { s.NodeConninfo = "host=other port=5433"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := m.rollbackStaged(id, before, nil); err != nil {
		t.Fatal(err)
	}
	s, _ := m.Settings(id)
	if s.Staged != nil || s.NodeConninfo != "host=other port=5433" {
		t.Fatalf("staged=%v conninfo=%q: the older copy was written back", s.Staged, s.NodeConninfo)
	}
}
