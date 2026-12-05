// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAnExtraBaseAllowsADirectoryOutsideTheBaseAndNothingElse(t *testing.T) {
	base, shared, other := t.TempDir(), t.TempDir(), t.TempDir()
	if _, err := NewDirStore(shared, DirOptions{Base: base}); !errors.Is(err, ErrOutsideBase) {
		t.Fatalf("a directory outside the base was opened: %v", err)
	}
	if UnderExtraBase(shared) {
		t.Fatal("no extra base is registered, yet the directory is under one")
	}
	AllowExtraBase(shared)
	t.Cleanup(func() { extraMu.Lock(); extraBases = nil; extraMu.Unlock() })
	if _, err := NewDirStore(shared, DirOptions{Base: base}); err != nil {
		t.Fatalf("the directory of the extra base was refused: %v", err)
	}
	sub := filepath.Join(shared, "r")
	if err := mkdirAll(sub); err != nil {
		t.Fatal(err)
	}
	if _, err := NewDirStore(sub, DirOptions{Base: base}); err != nil {
		t.Fatalf("a directory below the extra base was refused: %v", err)
	}
	if _, err := NewDirStore(other, DirOptions{Base: base}); !errors.Is(err, ErrOutsideBase) {
		t.Fatalf("a directory outside both bases was opened: %v", err)
	}
}

func mkdirAll(p string) error { return os.MkdirAll(p, 0o700) }
