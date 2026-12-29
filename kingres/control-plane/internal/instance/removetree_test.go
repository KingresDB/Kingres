// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// lateWriter deletes a directory as os.RemoveAll does when another part of kingresd writes a file into it meanwhile: the first n deletions end with
// "directory not empty" and leave that file.
func lateWriter(t *testing.T, n int) (func(string) error, *int) {
	t.Helper()
	calls := 0
	return func(dir string) error {
		calls++
		if err := os.RemoveAll(dir); err != nil || calls > n {
			return err
		}
		writeFile(t, filepath.Join(dir, RoleFileName), "{}")
		return &os.PathError{Op: "unlinkat", Path: dir, Err: syscall.ENOTEMPTY}
	}, &calls
}

func TestAFileWrittenDuringTheDeletionDoesNotEndIt(t *testing.T) {
	m, dir := halfMadeDir(t, nil)
	rm, calls := lateWriter(t, 2)
	m.fsRemoveAll = rm
	if err := m.removeTree(dir); err != nil || *calls != 3 {
		t.Fatalf("%v after %d deletions", err, *calls)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the directory is still there: %v", err)
	}
}

func TestTheDeletionOfAHalfMadeStandbyIsRepeated(t *testing.T) {
	m, dir := halfMadeDir(t, nil)
	rm, calls := lateWriter(t, 1)
	m.fsRemoveAll = rm
	if _, err := m.RemoveHalfMadeStandby(101, 1); err != nil || *calls != 2 {
		t.Fatalf("%v after %d deletions", err, *calls)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the directory is still there: %v", err)
	}
}

func TestADeletionThatCannotEndIsGivenUp(t *testing.T) {
	m, dir := halfMadeDir(t, nil)
	calls := 0
	m.fsRemoveAll = func(string) error { calls++; return syscall.ENOTEMPTY }
	if err := m.removeTree(dir); !errors.Is(err, syscall.ENOTEMPTY) || calls != removeTries {
		t.Fatalf("%v after %d deletions", err, calls)
	}
	// another error is not a late file: it is returned at once
	calls = 0
	m.fsRemoveAll = func(string) error { calls++; return os.ErrPermission }
	if err := m.removeTree(dir); !errors.Is(err, os.ErrPermission) || calls != 1 {
		t.Fatalf("%v after %d deletions", err, calls)
	}
}

func TestTheDeletionOfAnInstanceIsRepeated(t *testing.T) {
	ctx := context.Background()
	e := newWalEnv(t)
	e.markRoot(t, tCluster, tServer)
	if err := e.m.Init(ctx, e.spec(1)); err != nil {
		t.Fatal(err)
	}
	dir, err := e.m.Dir(1)
	if err != nil {
		t.Fatal(err)
	}
	rm, calls := lateWriter(t, 2)
	e.m.fsRemoveAll = rm
	if err := e.m.Remove(ctx, 1); err != nil || *calls != 3 {
		t.Fatalf("%v after %d deletions", err, *calls)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the directory is still there: %v", err)
	}
}
