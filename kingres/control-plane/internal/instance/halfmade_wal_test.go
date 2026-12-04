// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/walcheck"
)

// walManager is a manager with a WAL root of its own below the test directory, carrying the root marker of cluster c1 and server s1.
func walManager(t *testing.T) (*Manager, string) {
	t.Helper()
	root, bin, wal := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "wal")
	for _, exe := range []string{"initdb", "pg_ctl"} {
		writeFile(t, filepath.Join(bin, exe), "")
	}
	if err := os.MkdirAll(wal, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wal, walcheck.RootMarker), walcheck.MarkerText("c1", "s1"))
	m, err := New(Options{Root: root, BinDir: bin, AllowRoot: true, WalRoot: wal})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "1"), 0o700); err != nil {
		t.Fatal(err)
	}
	// the own instance of the server places its WAL below the root for cluster c1 and server s1
	if err := m.saveSettings(1, ManagedSettings{}.WithWal(wal, "c1", "s1", "")); err != nil {
		t.Fatal(err)
	}
	return m, wal
}

func leftoverWal(t *testing.T, wal string, id, cluster string, files ...string) string {
	t.Helper()
	d := filepath.Join(wal, id)
	writeFile(t, filepath.Join(d, walcheck.InstanceMarker), strings.TrimSpace(walcheck.InstanceMarkerText(cluster, atoi(id), "tok"))+"\n")
	for _, f := range files {
		writeFile(t, filepath.Join(d, "pg_wal", f), "wal")
	}
	return d
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func keepsWal(t *testing.T, m *Manager, d string) {
	t.Helper()
	before := listTree(t, d)
	removed, err := m.RemoveHalfMadeStandby(101, 1)
	if removed || !errors.Is(err, ErrNotHalfMade) || !strings.Contains(err.Error(), d) {
		t.Fatalf("RemoveHalfMadeStandby = %v, %v; want false and ErrNotHalfMade naming %s", removed, err, d)
	}
	if listTree(t, d) != before {
		t.Fatal("the WAL directory changed")
	}
}

// A creation cut off while pg_basebackup wrote into the WAL directory below the root leaves it with files; the directory of the instance is half made. Both
// go, so that the next try is not refused with "not empty". Also the case where the process ended before the instance directory was made.
func TestAHalfMadeStandbyTakesItsWalDirectoryWithIt(t *testing.T) {
	for _, withInstanceDir := range []bool{true, false} {
		m, wal := walManager(t)
		d := leftoverWal(t, wal, "101", "c1", "000000010000000000000001", "archive_status/x")
		other := leftoverWal(t, wal, "102", "c1", "keep") // another standby's directory is not touched
		if withInstanceDir {
			dir, _ := m.Dir(101)
			writeFile(t, filepath.Join(dir, "pgdata", "base", "1", "1259"), "x")
			if err := m.MarkCopyUnfinished(101); err != nil {
				t.Fatal(err)
			}
		}
		removed, err := m.RemoveHalfMadeStandby(101, 1)
		if err != nil || removed != withInstanceDir {
			t.Fatalf("withInstanceDir=%v: = %v, %v", withInstanceDir, removed, err)
		}
		if _, err := os.Lstat(d); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the WAL directory is still there: %v", err)
		}
		if _, err := os.Lstat(other); err != nil {
			t.Fatalf("the directory of another instance went: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(wal, walcheck.RootMarker)); err != nil {
			t.Fatal("the root marker went")
		}
	}
}

// A directory made before its marker was written and still empty is the leftover of the same try.
func TestAnEmptyWalDirectoryWithoutAMarkerIsRemoved(t *testing.T) {
	m, wal := walManager(t)
	d := filepath.Join(wal, "101")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RemoveHalfMadeStandby(101, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(d); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("still there")
	}
}

// A WAL directory that another instance's pg_wal links into belongs to a running or complete instance and is kept.
func TestAWalDirectoryLinkedFromAnInstanceIsKept(t *testing.T) {
	m, wal := walManager(t)
	d := leftoverWal(t, wal, "101", "c1", "000000010000000000000001")
	dir, _ := m.Dir(1)
	writeFile(t, filepath.Join(dir, "pgdata", "PG_VERSION"), "18")
	if err := os.Symlink(filepath.Join(d, "pg_wal"), filepath.Join(dir, "pgdata", "pg_wal")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	keepsWal(t, m, d)
}

// A complete instance of the id has a valid marker, and its pg_wal is linked into the directory: neither is removed.
func TestAWalDirectoryOfACompleteInstanceIsKept(t *testing.T) {
	m, wal := walManager(t)
	d := leftoverWal(t, wal, "101", "c1", "000000010000000000000001")
	dir, _ := m.Dir(101)
	writeFile(t, filepath.Join(dir, MarkerName), goodMarker(101))
	if removed, err := m.RemoveHalfMadeStandby(101, 1); removed || !errors.Is(err, ErrNotHalfMade) {
		t.Fatalf("= %v, %v", removed, err)
	}
	if _, err := os.Lstat(filepath.Join(d, "pg_wal", "000000010000000000000001")); err != nil {
		t.Fatal("the WAL went")
	}
}

// Another cluster's directory, a directory without our marker that holds files, and a missing root marker are not proved: kept, and the error names the path.
func TestAWalDirectoryThatIsNotProvedToBeOursIsKept(t *testing.T) {
	t.Run("another cluster", func(t *testing.T) {
		m, wal := walManager(t)
		keepsWal(t, m, leftoverWal(t, wal, "101", "c2", "a"))
	})
	t.Run("no marker, not empty", func(t *testing.T) {
		m, wal := walManager(t)
		d := filepath.Join(wal, "101")
		writeFile(t, filepath.Join(d, "pg_wal", "a"), "x")
		keepsWal(t, m, d)
	})
	t.Run("marker names another instance", func(t *testing.T) {
		m, wal := walManager(t)
		d := leftoverWal(t, wal, "101", "c1", "a")
		writeFile(t, filepath.Join(d, walcheck.InstanceMarker), strings.TrimSpace(walcheck.InstanceMarkerText("c1", 7, "tok"))+"\n")
		keepsWal(t, m, d)
	})
	t.Run("no root marker", func(t *testing.T) {
		m, wal := walManager(t)
		d := leftoverWal(t, wal, "101", "c1", "a")
		if err := os.Remove(filepath.Join(wal, walcheck.RootMarker)); err != nil {
			t.Fatal(err)
		}
		keepsWal(t, m, d)
	})
}

// A WAL directory that is a link (to a place outside the root) is never followed or removed, and neither is a pg_wal that is a link.
func TestAWalDirectoryThatIsALinkIsKept(t *testing.T) {
	t.Run("directory is a link", func(t *testing.T) {
		m, wal := walManager(t)
		outside := t.TempDir()
		writeFile(t, filepath.Join(outside, "precious"), "data")
		d := filepath.Join(wal, "101")
		if err := os.Symlink(outside, d); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
		removed, err := m.RemoveHalfMadeStandby(101, 1)
		if removed || !errors.Is(err, ErrNotHalfMade) || !strings.Contains(err.Error(), d) {
			t.Fatalf("= %v, %v", removed, err)
		}
		if _, err := os.Stat(filepath.Join(outside, "precious")); err != nil {
			t.Fatal("the target of the link was touched")
		}
	})
	t.Run("pg_wal is a link", func(t *testing.T) {
		m, wal := walManager(t)
		outside := t.TempDir()
		writeFile(t, filepath.Join(outside, "precious"), "data")
		d := leftoverWal(t, wal, "101", "c1")
		if err := os.Symlink(outside, filepath.Join(d, "pg_wal")); err != nil {
			t.Skipf("no symbolic links here: %v", err)
		}
		keepsWal(t, m, d)
		if _, err := os.Stat(filepath.Join(outside, "precious")); err != nil {
			t.Fatal("the target of the link was touched")
		}
	})
}

// A leftover outside the root cannot be named by an id: the directory is always <root>/<id>; a pg_wal link of a half-made instance that points elsewhere keeps
// the instance directory too.
func TestAHalfMadeInstanceWhosePgWalPointsOutsideTheRootIsKept(t *testing.T) {
	m, _ := walManager(t)
	outside := t.TempDir()
	dir, _ := m.Dir(101)
	if err := os.MkdirAll(filepath.Join(dir, "pgdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "pgdata", "pg_wal")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if err := m.MarkCopyUnfinished(101); err != nil {
		t.Fatal(err)
	}
	if removed, err := m.RemoveHalfMadeStandby(101, 1); removed || !errors.Is(err, ErrNotHalfMade) {
		t.Fatalf("= %v, %v", removed, err)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatal("the instance directory went")
	}
}

// The root marker has to name this server, not only a cluster: the check is the one of the start of an instance (checkRootMarker).
func TestAWalRootThatNamesAnotherServerIsNotProved(t *testing.T) {
	m, wal := walManager(t)
	d := leftoverWal(t, wal, "101", "c1", "a")
	writeFile(t, filepath.Join(wal, walcheck.RootMarker), walcheck.MarkerText("c1", "s2"))
	keepsWal(t, m, d)
	writeFile(t, filepath.Join(wal, walcheck.RootMarker), walcheck.MarkerText("c2", "s1"))
	keepsWal(t, m, d)
}

// The own instance has to place its WAL below this root; otherwise nothing is proved.
func TestAWalDirectoryIsKeptWhenTheOwnInstanceHasNoWalSettings(t *testing.T) {
	m, wal := walManager(t)
	d := leftoverWal(t, wal, "101", "c1", "a")
	if err := m.saveSettings(1, ManagedSettings{}); err != nil {
		t.Fatal(err)
	}
	keepsWal(t, m, d)
}

// An error that is not "does not exist" refuses: the instance directory that cannot be examined may be a live one, and a list of the instances that cannot be
// read cannot show that no live instance uses the WAL directory.
func TestAWalDirectoryIsKeptWhenAProofCannotBeRead(t *testing.T) {
	t.Run("lstat of the instance directory fails (EACCES)", func(t *testing.T) {
		m, wal := walManager(t)
		d := leftoverWal(t, wal, "101", "c1", "a")
		own, _ := m.Dir(101)
		m.fsLstat = func(p string) (os.FileInfo, error) {
			if p == own {
				return nil, &os.PathError{Op: "lstat", Path: p, Err: os.ErrPermission}
			}
			return os.Lstat(p)
		}
		keepsWal(t, m, d)
	})
	t.Run("the instance directories cannot be listed", func(t *testing.T) {
		m, wal := walManager(t)
		d := leftoverWal(t, wal, "101", "c1", "a")
		m.fsReadDir = func(p string) ([]os.DirEntry, error) {
			if p == m.root {
				return nil, &os.PathError{Op: "open", Path: p, Err: os.ErrPermission}
			}
			return os.ReadDir(p)
		}
		keepsWal(t, m, d)
	})
}

// A link with a relative target is read against the directory of the link.
func TestARelativeLinkIntoTheWalDirectoryIsDetected(t *testing.T) {
	m, wal := walManager(t)
	d := leftoverWal(t, wal, "101", "c1", "a")
	dir, _ := m.Dir(1)
	writeFile(t, filepath.Join(dir, "pgdata", "PG_VERSION"), "18")
	rel, err := filepath.Rel(filepath.Join(dir, "pgdata"), filepath.Join(d, "pg_wal"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, filepath.Join(dir, "pgdata", "pg_wal")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	keepsWal(t, m, d)
}

func TestLinkTargetResolvesARelativeTarget(t *testing.T) {
	m := &Manager{}
	base := t.TempDir()
	link := filepath.Join(base, "a", "b", "pg_wal")
	got := m.linkTarget(link, filepath.Join("..", "..", "c", "pg_wal"))
	if want := m.absPath(filepath.Join(base, "c", "pg_wal")); got != want {
		t.Fatalf("linkTarget = %s, want %s", got, want)
	}
	if abs := m.absPath(base); m.linkTarget(link, base) != abs {
		t.Fatal("an absolute target is only cleaned")
	}
}

// A pg_wal of another instance that cannot be read (EACCES, EIO) is not "not a link": the WAL directory is kept. A missing one or one that is not a link
// (EINVAL) does not point here and does not hold the removal back.
func TestAWalDirectoryIsKeptWhenAPgWalCannotBeRead(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		kept bool
	}{
		"permission denied": {os.ErrPermission, true},
		"io error":          {syscall.EIO, true},
		"not a link":        {syscall.EINVAL, false},
		"missing":           {os.ErrNotExist, false},
	} {
		t.Run(name, func(t *testing.T) {
			m, wal := walManager(t)
			d := leftoverWal(t, wal, "101", "c1", "a")
			m.fsReadlink = func(p string) (string, error) { return "", &os.PathError{Op: "readlink", Path: p, Err: tc.err} }
			if tc.kept {
				keepsWal(t, m, d)
				return
			}
			if _, err := m.RemoveHalfMadeStandby(101, 1); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(d); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("not removed")
			}
		})
	}
}
