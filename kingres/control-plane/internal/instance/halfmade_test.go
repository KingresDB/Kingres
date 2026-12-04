// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// halfMadeDir makes the directory of standby id 101 as a test needs it and returns it with the manager.
func halfMadeDir(t *testing.T, setup func(m *Manager, dir string)) (*Manager, string) {
	t.Helper()
	m := newTestManager(t)
	dir, err := m.Dir(101)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if setup != nil {
		setup(m, dir)
	}
	return m, dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func goodMarker(id int) string {
	b, _ := json.Marshal(Marker{NodeID: id, Port: 5433, CreatedAt: time.Now().UTC(), Magic: markerMagic})
	return string(b)
}

// A creation that ended in the middle (the kill of kingresd) leaves a directory without a valid marker. Each of these states is one the creation passes through,
// and the leftover is removed so that the next try can make the standby.
func TestAnInterruptedStandbyCreationIsRemoved(t *testing.T) {
	standby := Role{Group: 1, Role: RoleStandby, Origin: OriginCopy}
	cases := map[string]func(m *Manager, dir string){
		"empty directory": nil,
		"cut-off marker": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, MarkerName), `{"nodeId":10`)
		},
		"empty marker": func(m *Manager, dir string) { writeFile(t, filepath.Join(dir, MarkerName), "") },
		"temporary marker only": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, MarkerName+".tmp"), goodMarker(101))
		},
		"unfinished mark, no data directory": func(m *Manager, dir string) {
			if err := m.MarkCopyUnfinished(101); err != nil {
				t.Fatal(err)
			}
			if err := m.WriteRole(101, standby); err != nil {
				t.Fatal(err)
			}
		},
		"unfinished mark and half a data directory": func(m *Manager, dir string) {
			if err := m.MarkCopyUnfinished(101); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "pgdata", "base", "1", "1259"), "x")
		},
		"standby whose removal was cut off": func(m *Manager, dir string) {
			if err := m.WriteRole(101, standby); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "pgdata", "PG_VERSION"), "18")
			writeFile(t, filepath.Join(dir, "pgdata", "standby.signal"), "")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			m, dir := halfMadeDir(t, setup)
			removed, err := m.RemoveHalfMadeStandby(101, 1)
			if err != nil || !removed {
				t.Fatalf("RemoveHalfMadeStandby = %v, %v; want true, nil", removed, err)
			}
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the directory is still there: %v", err)
			}
		})
	}
}

// No directory is not an error and removes nothing.
func TestAMissingStandbyDirectoryIsNothingToRemove(t *testing.T) {
	m := newTestManager(t)
	if removed, err := m.RemoveHalfMadeStandby(101, 1); err != nil || removed {
		t.Fatalf("= %v, %v; want false, nil", removed, err)
	}
}

// A complete instance, a registered one and a directory whose state is not known are never removed: the call refuses with ErrNotHalfMade and leaves every file.
func TestAnythingThatIsNotProvedHalfMadeIsKept(t *testing.T) {
	standby := Role{Group: 1, Role: RoleStandby, Origin: OriginCopy}
	cases := map[string]func(m *Manager, dir string){
		"complete instance (valid marker)": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, MarkerName), goodMarker(101))
			writeFile(t, filepath.Join(dir, "pgdata", "PG_VERSION"), "18")
			writeFile(t, filepath.Join(dir, "pgdata", "standby.signal"), "")
		},
		"valid marker and the unfinished mark": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, MarkerName), goodMarker(101))
			if err := m.MarkCopyUnfinished(101); err != nil {
				t.Fatal(err)
			}
		},
		"marker of another node": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, MarkerName), goodMarker(7))
			if err := m.MarkCopyUnfinished(101); err != nil {
				t.Fatal(err)
			}
		},
		"marker that parses but is not ours": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, MarkerName), `{}`)
		},
		"running instance (postmaster.pid), no marker": func(m *Manager, dir string) {
			if err := m.MarkCopyUnfinished(101); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "pgdata", "postmaster.pid"), "1234\n")
		},
		"promoted standby (role primary), no marker": func(m *Manager, dir string) {
			if err := m.WriteRole(101, Role{Group: 1, Role: RolePrimary, Origin: OriginCopy, Term: 2}); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "pgdata", "PG_VERSION"), "18")
		},
		"broken role file": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, RoleFileName), "{not json")
		},
		"data with no mark, no role, no standby.signal": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, "pgdata", "PG_VERSION"), "18")
		},
		"data with a standby role but no standby.signal": func(m *Manager, dir string) {
			if err := m.WriteRole(101, standby); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "pgdata", "PG_VERSION"), "18")
		},
		"data with standby.signal but no role": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, "pgdata", "PG_VERSION"), "18")
			writeFile(t, filepath.Join(dir, "pgdata", "standby.signal"), "")
		},
		"marker that is a directory": func(m *Manager, dir string) {
			if err := os.Mkdir(filepath.Join(dir, MarkerName), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"data directory that is a file": func(m *Manager, dir string) {
			writeFile(t, filepath.Join(dir, "pgdata"), "x")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			m, dir := halfMadeDir(t, setup)
			before := listTree(t, dir)
			removed, err := m.RemoveHalfMadeStandby(101, 1)
			if removed || !errors.Is(err, ErrNotHalfMade) {
				t.Fatalf("RemoveHalfMadeStandby = %v, %v; want false, ErrNotHalfMade", removed, err)
			}
			if after := listTree(t, dir); after != before {
				t.Fatalf("the directory changed:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

// The primary of the server (id 1) and any id below the standby ids are not standby directories: never removed through this call.
func TestAPrimaryDirectoryIsNeverRemovedAsAHalfMadeStandby(t *testing.T) {
	m := newTestManager(t)
	dir, _ := m.Dir(1)
	writeFile(t, filepath.Join(dir, "pgdata", "PG_VERSION"), "18")
	if removed, err := m.RemoveHalfMadeStandby(1, 1); removed || !errors.Is(err, ErrNotHalfMade) {
		t.Fatalf("= %v, %v; want false, ErrNotHalfMade", removed, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pgdata", "PG_VERSION")); err != nil {
		t.Fatal(err)
	}
}

func listTree(t *testing.T, root string) string {
	t.Helper()
	out := ""
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out += rel + "|"
		if !d.IsDir() {
			b, _ := os.ReadFile(p) //nolint:gosec // a test file
			out += string(b)
		}
		out += "\n"
		return nil
	})
	return out
}

// With no data directory the directory is removed only when it holds names that InitStandby writes; the first other entry keeps all of it.
func TestADirectoryWithAnUnknownEntryIsKept(t *testing.T) {
	for _, name := range []string{"notes.txt", "backup", "kingres-standby.json", "postgresql.conf"} {
		t.Run(name, func(t *testing.T) {
			m, dir := halfMadeDir(t, func(m *Manager, dir string) {
				if err := m.MarkCopyUnfinished(101); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(dir, name), "x")
			})
			before := listTree(t, dir)
			removed, err := m.RemoveHalfMadeStandby(101, 1)
			if removed || !errors.Is(err, ErrNotHalfMade) || !strings.Contains(err.Error(), filepath.Join(dir, name)) {
				t.Fatalf("= %v, %v; want false and ErrNotHalfMade naming %s", removed, err, filepath.Join(dir, name))
			}
			if listTree(t, dir) != before {
				t.Fatal("the directory changed")
			}
		})
	}
}

// Every name the creation writes before the data directory is allowed.
func TestTheEntriesOfACreationAreAllowed(t *testing.T) {
	m, dir := halfMadeDir(t, func(m *Manager, dir string) {
		for _, f := range []string{MarkerName + ".tmp", RoleFileName, TrustFile, CopyUnfinishedMarker, NeverStartedMarker, ".pki-123"} {
			writeFile(t, filepath.Join(dir, f), "")
		}
		if err := os.Mkdir(filepath.Join(dir, "run"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, RoleFileName), `{"group":1,"role":"standby","origin":"copy"}`)
	})
	if removed, err := m.RemoveHalfMadeStandby(101, 1); err != nil || !removed {
		t.Fatalf("= %v, %v", removed, err)
	}
	_ = dir
}
