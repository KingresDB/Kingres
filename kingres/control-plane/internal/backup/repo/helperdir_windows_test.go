// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// shortPath returns the 8.3 form of an existing path (the same path when the volume makes no short names).
func shortPath(t *testing.T, p string) string {
	t.Helper()
	u, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, 1024)
	n, err := syscall.GetShortPathName(u, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return p
	}
	return syscall.UTF16ToString(buf[:n])
}

// The same directory has a short and a long name on Windows (C:\Users\S6A5F~1.SER and C:\Users\s.servatjoo): the overlap with the helper directory is judged on the
// resolved form of both sides, so one spelling of the base cannot hide a repository given in the other.
func TestTheOverlapWithTheHelperDirectoryIsTheSameForTheShortAndTheLongNameOfAPath(t *testing.T) {
	long, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(long, HelperDirName, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	short := shortPath(t, long)
	if short == long {
		t.Log("this volume has no short names: the test only runs the long form")
	}
	for _, base := range []string{long, short} {
		for _, dir := range []string{long, short, filepath.Join(long, HelperDirName), filepath.Join(short, HelperDirName), filepath.Join(short, HelperDirName, "x"), filepath.Join(short, HelperDirName, "new")} {
			if !OverlapsHelperDir(base, dir) {
				t.Errorf("base %s, directory %s: the overlap was not seen", base, dir)
			}
		}
	}
	other := filepath.Join(long, "repositories")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{long, short} {
		if OverlapsHelperDir(base, other) || OverlapsHelperDir(base, filepath.Join(shortPath(t, other), "r")) {
			t.Errorf("base %s: a repository next to the helper directory was refused", base)
		}
		if _, err := NewDirStore(filepath.Join(short, HelperDirName), DirOptions{Base: base}); !errors.Is(err, ErrOverlapsHelper) {
			t.Errorf("base %s: the helper directory was opened as a repository: %v", base, err)
		}
		if _, err := NewDirStore(other, DirOptions{Base: base}); err != nil {
			t.Errorf("base %s: %v", base, err)
		}
	}
}
