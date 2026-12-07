// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stores returns every implementation of Store that this tree has, each empty: the same suite holds all of them to the same promises.
func stores(t *testing.T) map[string]Store {
	t.Helper()
	d, err := NewDirStore(t.TempDir(), DirOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]Store{"directory": d, "memory": NewMemStore()}
}

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestValidKey(t *testing.T) {
	bad := []string{"", "/a", "a//b", "a/./b", "a/../b", "../a", "a/", "a\\b", "a\x00b", "a\nb", "x" + MetaSuffix, "d/.kt-1", strings.Repeat("a", 1025)}
	for _, k := range bad {
		if err := ValidKey(k); !errors.Is(err, ErrBadKey) {
			t.Errorf("key %q was accepted: %v", k, err)
		}
	}
	for _, k := range []string{"a", "archive/1-2/00000001/000000010000000000000001.gz", "kingres/catalog/x.json", "backup/1-2/20260101T000000Z-F/data/base/1/1259"} {
		if err := ValidKey(k); err != nil {
			t.Errorf("key %q was refused: %v", k, err)
		}
	}
	if ValidPrefix("") != nil || ValidPrefix("archive/") != nil || ValidPrefix("a/../b") == nil {
		t.Error("ValidPrefix")
	}
}

func TestStoreSuite(t *testing.T) {
	for name, s := range stores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			body := []byte("hello repository")
			info, err := s.Put(ctx, "a/b/c.txt", bytes.NewReader(body), PutOptions{Meta: map[string]string{"k": "v"}})
			if err != nil || info.Size != int64(len(body)) || info.SHA256 != digest(body) {
				t.Fatalf("put: %+v %v", info, err)
			}
			rc, gi, err := s.Get(ctx, "a/b/c.txt")
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(rc)
			rc.Close()
			if !bytes.Equal(got, body) || gi.Meta["k"] != "v" || gi.SHA256 != digest(body) {
				t.Fatalf("get: %q %+v", got, gi)
			}
			if si, err := s.Stat(ctx, "a/b/c.txt"); err != nil || si.Size != int64(len(body)) || si.Meta["k"] != "v" {
				t.Fatalf("stat: %+v %v", si, err)
			}
			// absent
			if _, err := s.Stat(ctx, "a/b/none"); !errors.Is(err, ErrNotExist) {
				t.Fatalf("stat of an absent key: %v", err)
			}
			if _, _, err := s.Get(ctx, "nothing/here"); !errors.Is(err, ErrNotExist) {
				t.Fatalf("get of an absent key: %v", err)
			}
			// IfAbsent: the second write fails and the first content stays
			if _, err := s.Put(ctx, "a/b/c.txt", strings.NewReader("other"), PutOptions{IfAbsent: true}); !errors.Is(err, ErrExist) {
				t.Fatalf("a second IfAbsent write: %v", err)
			}
			rc, _, _ = s.Get(ctx, "a/b/c.txt")
			got, _ = io.ReadAll(rc)
			rc.Close()
			if !bytes.Equal(got, body) {
				t.Fatalf("the object changed after a refused IfAbsent write: %q", got)
			}
			// a wrong expected digest stores nothing
			if _, err := s.Put(ctx, "x/y", strings.NewReader("abc"), PutOptions{ExpectSHA256: digest([]byte("xyz"))}); !errors.Is(err, ErrChecksum) {
				t.Fatalf("a wrong digest: %v", err)
			}
			if _, err := s.Stat(ctx, "x/y"); !errors.Is(err, ErrNotExist) {
				t.Fatalf("an object with a wrong digest was stored: %v", err)
			}
			// overwrite without IfAbsent
			if _, err := s.Put(ctx, "a/b/c.txt", strings.NewReader("new"), PutOptions{}); err != nil {
				t.Fatal(err)
			}
			// list and children
			for _, k := range []string{"a/b/d.txt", "a/e.txt", "z"} {
				if _, err := s.Put(ctx, k, strings.NewReader(k), PutOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			objs, err := s.List(ctx, "a")
			if err != nil {
				t.Fatal(err)
			}
			var keys []string
			for _, o := range objs {
				keys = append(keys, o.Key)
			}
			if strings.Join(keys, ",") != "a/b/c.txt,a/b/d.txt,a/e.txt" {
				t.Fatalf("list a: %v", keys)
			}
			if kids, _ := s.Children(ctx, ""); strings.Join(kids, ",") != "a/,z" {
				t.Fatalf("children of the root: %v", kids)
			}
			if kids, _ := s.Children(ctx, "a/"); strings.Join(kids, ",") != "b/,e.txt" {
				t.Fatalf("children of a/: %v", kids)
			}
			if objs, err := s.List(ctx, "nothing"); err != nil || len(objs) != 0 {
				t.Fatalf("list of an absent prefix: %v %v", objs, err)
			}
			// delete: twice is fine, and the listing no longer shows it
			for i := 0; i < 2; i++ {
				if err := s.Delete(ctx, "a/b/c.txt"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.Stat(ctx, "a/b/c.txt"); !errors.Is(err, ErrNotExist) {
				t.Fatal("the object is still there after Delete")
			}
			// bad keys are refused by every operation
			if _, err := s.Put(ctx, "../x", strings.NewReader("a"), PutOptions{}); !errors.Is(err, ErrBadKey) {
				t.Fatalf("a bad key in Put: %v", err)
			}
			if _, err := s.Stat(ctx, "a/../x"); !errors.Is(err, ErrBadKey) {
				t.Fatalf("a bad key in Stat: %v", err)
			}
		})
	}
}

// The directory store leaves nothing of its own in a listing, and the residue of a crash does not show as an object.
func TestDirStoreHidesItsOwnFilesAndCrashResidue(t *testing.T) {
	root := t.TempDir()
	d, _ := NewDirStore(root, DirOptions{})
	ctx := context.Background()
	if _, err := d.Put(ctx, "a/obj", strings.NewReader("x"), PutOptions{}); err != nil {
		t.Fatal(err)
	}
	// a temporary file of a write that died, and a sidecar without its object
	_ = os.WriteFile(filepath.Join(root, "a", TempPrefix+"crash"), []byte("half"), 0o600)
	_ = os.WriteFile(filepath.Join(root, "a", "lost"+MetaSuffix), []byte(`{"size":1,"sha256":"00"}`), 0o600)
	objs, _ := d.List(ctx, "")
	if len(objs) != 1 || objs[0].Key != "a/obj" {
		t.Fatalf("listing shows %v", objs)
	}
	if kids, _ := d.Children(ctx, "a/"); strings.Join(kids, ",") != "obj" {
		t.Fatalf("children show %v", kids)
	}
	if _, err := d.Stat(ctx, "a/lost"); !errors.Is(err, ErrNotExist) {
		t.Fatalf("a sidecar without an object is an object: %v", err)
	}
	// an IfAbsent write over the residue of a crashed one succeeds (the residue is old: a young sidecar is a writer that is publishing now)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root, "a", "lost"+MetaSuffix), old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Put(ctx, "a/lost", strings.NewReader("now"), PutOptions{IfAbsent: true}); err != nil {
		t.Fatalf("an IfAbsent write over a stale sidecar: %v", err)
	}
	si, err := d.Stat(ctx, "a/lost")
	if err != nil || si.SHA256 != digest([]byte("now")) {
		t.Fatalf("%+v %v", si, err)
	}
}

func TestDirStoreDeletePrunesEmptyDirectories(t *testing.T) {
	root := t.TempDir()
	d, _ := NewDirStore(root, DirOptions{})
	ctx := context.Background()
	_, _ = d.Put(ctx, "p/q/r", strings.NewReader("x"), PutOptions{})
	_ = d.Delete(ctx, "p/q/r")
	if es, _ := os.ReadDir(root); len(es) != 0 {
		t.Fatalf("the root is not empty after the last object was deleted: %v", es)
	}
}

// A write and a delete of neighbours at the same time never lose the write (the directory that Delete prunes may be the one a Put is about to use).
func TestDirStoreConcurrentPutAndDelete(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses a rename over a file that another goroutine has open; the product runs on Linux")
	}
	d, _ := NewDirStore(t.TempDir(), DirOptions{})
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 60; j++ {
				_, _ = d.Put(ctx, "dir/a", strings.NewReader("x"), PutOptions{})
				_ = d.Delete(ctx, "dir/a")
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 60; j++ {
				if _, err := d.Put(ctx, "dir/b", strings.NewReader("y"), PutOptions{}); err != nil {
					t.Errorf("put beside a delete: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestDirStoreRootGoneIsNotAbsence(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	_ = os.Mkdir(root, 0o700)
	d, err := NewDirStore(root, DirOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _ = d.Put(ctx, "k", strings.NewReader("x"), PutOptions{})
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	// a share that is not mounted any more proves nothing about an object: it must not read as "the object does not exist"
	if _, err := d.Stat(ctx, "k"); !errors.Is(err, ErrRepositoryGone) || errors.Is(err, ErrNotExist) {
		t.Fatalf("stat with the root gone: %v", err)
	}
	if _, _, err := d.Get(ctx, "k"); !errors.Is(err, ErrRepositoryGone) {
		t.Fatalf("get with the root gone: %v", err)
	}
	if _, err := d.List(ctx, ""); !errors.Is(err, ErrRepositoryGone) {
		t.Fatalf("list with the root gone: %v", err)
	}
	if _, err := d.Children(ctx, ""); !errors.Is(err, ErrRepositoryGone) {
		t.Fatalf("children with the root gone: %v", err)
	}
}

func TestNewDirStoreChecks(t *testing.T) {
	base := t.TempDir()
	if _, err := NewDirStore("relative/path", DirOptions{}); err == nil {
		t.Error("a relative path was accepted")
	}
	if _, err := NewDirStore(filepath.Join(base, "missing"), DirOptions{}); err == nil {
		t.Error("a missing path was accepted")
	}
	f := filepath.Join(base, "file")
	_ = os.WriteFile(f, nil, 0o600)
	if _, err := NewDirStore(f, DirOptions{}); err == nil {
		t.Error("a file was accepted as a directory")
	}
	inside := filepath.Join(base, "inside")
	_ = os.Mkdir(inside, 0o700)
	if _, err := NewDirStore(inside, DirOptions{Base: base}); err != nil {
		t.Errorf("a path below the base was refused: %v", err)
	}
	if _, err := NewDirStore(base, DirOptions{Base: inside}); !errors.Is(err, ErrOutsideBase) {
		t.Errorf("a path above the base: %v", err)
	}
	// a link out of the base is resolved and refused (the repository cannot be pointed at /etc through a link)
	outside := t.TempDir()
	link := filepath.Join(inside, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symbolic links are not available here: %v", err)
	}
	if _, err := NewDirStore(link, DirOptions{Base: inside}); !errors.Is(err, ErrOutsideBase) {
		t.Errorf("a link that leaves the base: %v", err)
	}
}

type slowStore struct {
	*MemStore
	block chan struct{}
}

func (s *slowStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	<-s.block
	return s.MemStore.Stat(ctx, key)
}

// A hung mount never holds the caller: the call comes back with ErrTimeout and the call that hangs is left to its own goroutine (design 8.7).
func TestBoundedReturnsWhenTheStoreHangs(t *testing.T) {
	s := &slowStore{MemStore: NewMemStore(), block: make(chan struct{})}
	b := Bounded(s, 50*time.Millisecond)
	start := time.Now()
	if _, err := b.Stat(context.Background(), "k"); !errors.Is(err, ErrTimeout) {
		t.Fatalf("a hung stat: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the caller waited for the hung store")
	}
	close(s.block)
	if _, err := Bounded(s, time.Second).Stat(context.Background(), "k"); !errors.Is(err, ErrNotExist) {
		t.Fatalf("a stat that answers: %v", err)
	}
	if Bounded(s, 0) != Store(s) {
		t.Fatal("a zero bound must return the store itself")
	}
}

func TestMemStoreFaultHooks(t *testing.T) {
	m := NewMemStore()
	m.AfterPut = func(string) error { return errors.New("the answer was lost") }
	if _, err := m.Put(context.Background(), "k", strings.NewReader("x"), PutOptions{}); err == nil {
		t.Fatal("the lost answer was not returned")
	}
	if _, err := m.Stat(context.Background(), "k"); err != nil {
		t.Fatal("a lost answer must leave the object stored")
	}
	if !m.Corrupt("k") || m.Corrupt("none") {
		t.Fatal("Corrupt")
	}
}

// M4 of the review: a sidecar without an object that is young belongs to a writer that is publishing, and an IfAbsent write that meets it neither removes it nor wins; two
// writers of one key never leave an object with the sidecar of the other.
func TestIfAbsentNeverRemovesTheSidecarOfAWriterThatIsPublishing(t *testing.T) {
	root := t.TempDir()
	d, _ := NewDirStore(root, DirOptions{})
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	mp := filepath.Join(root, "a", "k"+MetaSuffix)
	if err := os.WriteFile(mp, []byte(`{"size":3,"sha256":"00"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Put(ctx, "a/k", strings.NewReader("new"), PutOptions{IfAbsent: true}); !errors.Is(err, ErrExist) {
		t.Fatalf("a write that meets a young sidecar: %v", err)
	}
	if b, err := os.ReadFile(mp); err != nil || !strings.Contains(string(b), `"00"`) {
		t.Fatalf("the sidecar of the other writer was removed or replaced: %v %s", err, b)
	}
	// many writers of one key: one wins, and what is stored is what the winner wrote, with its own sidecar
	var wg sync.WaitGroup
	var won atomic.Int32
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := strings.Repeat(string(rune('a'+i)), 100+i)
			if _, err := d.Put(ctx, "a/race", strings.NewReader(body), PutOptions{IfAbsent: true}); err == nil {
				won.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d writers won", won.Load())
	}
	rc, info, err := d.Get(ctx, "a/race")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if info.SHA256 != digest(b) {
		t.Fatalf("the object has the sidecar of another writer: %s != %s", info.SHA256, digest(b))
	}
}
