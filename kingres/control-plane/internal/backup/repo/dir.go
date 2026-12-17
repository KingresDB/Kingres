// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// ErrOutsideBase means the path of a directory repository, with its symbolic links resolved, is not below the one place the service may write (design 8.3).
var ErrOutsideBase = errors.New("the repository path is outside the allowed base")

// ErrOverlapsHelper means the path of a directory repository, with its symbolic links resolved, overlaps the directory where the server keeps its own backup state.
var ErrOverlapsHelper = errors.New("the repository path overlaps the helper directory")

// DirOptions are the options of a directory store.
type DirOptions struct {
	// Base, when set, is the directory the repository must lie below once every symbolic link is resolved (/var/lib/kingres in the product): a repository cannot be
	// pointed at /etc through a link. Empty means no restriction (tests).
	Base string
}

// DirStore is a store on a directory: NFS, an attached disk or any mount is used through it. An object is a file; its metadata is a sidecar file of its own
// (name + ".kmeta"). Publication is by rename after fsync of the file and of the directory, so a reader never sees a half object; an IfAbsent write is a hard link,
// which fails when the name is taken. Nothing leaves the directory: keys are validated and the root is resolved once.
type DirStore struct {
	root string
}

// NewDirStore opens the directory repository at path, which must exist and be a directory (the administrator mounts it first, design 8.3).
func NewDirStore(path string, o DirOptions) (*DirStore, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("the repository path %q is not absolute", path)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("the repository path: %w", err)
	}
	fi, err := os.Stat(resolved)
	if err != nil {
		return nil, fmt.Errorf("the repository path: %w", err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("the repository path %q is not a directory", path)
	}
	if o.Base != "" {
		base, err := filepath.EvalSymlinks(filepath.Clean(o.Base))
		if err != nil {
			return nil, fmt.Errorf("the base of the repositories: %w", err)
		}
		rel, err := filepath.Rel(base, resolved)
		if (err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))) && !UnderExtraBase(resolved) {
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrOutsideBase, path, resolved)
		}
		// The resolved root must not be, lie below or contain the directory of the server's own state (<base>/backup): the check of the request
		// compares the path it was given, and a link made later (or one that the check could not see) leads here.
		if OverlapsHelperDir(base, resolved) {
			return nil, fmt.Errorf("%w: %s resolves to %s, which is, lies below or contains %s", ErrOverlapsHelper, path, resolved, filepath.Join(base, HelperDirName))
		}
	}
	return &DirStore{root: resolved}, nil
}

// Root returns the resolved path of the repository.
func (d *DirStore) Root() string { return d.root }

// Kind implements Store.
func (d *DirStore) Kind() string { return "directory" }

type sidecar struct {
	Size   int64             `json:"size"`
	SHA256 string            `json:"sha256"`
	Meta   map[string]string `json:"meta,omitempty"`
}

func (d *DirStore) path(key string) (string, error) {
	if err := ValidKey(key); err != nil {
		return "", err
	}
	return filepath.Join(d.root, filepath.FromSlash(key)), nil
}

func (d *DirStore) prefixPath(prefix string) (string, error) {
	if err := ValidPrefix(prefix); err != nil {
		return "", err
	}
	return filepath.Join(d.root, filepath.FromSlash(strings.TrimSuffix(prefix, "/"))), nil
}

// ctxReader stops a copy when the context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func (d *DirStore) put(ctx context.Context, key string, r io.Reader, o PutOptions) (ObjectInfo, error) {
	p, err := d.path(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	dir := filepath.Dir(p)
	var tmp *os.File
	for attempt := 0; ; attempt++ {
		if err := d.mkdirAll(dir); err != nil {
			return ObjectInfo{}, err
		}
		tmp, err = os.CreateTemp(dir, TempPrefix+"*")
		if err == nil {
			break
		}
		// a Delete that removed the last object of the directory may have removed the directory between the two calls
		if attempt >= 3 || !errors.Is(err, fs.ErrNotExist) {
			return ObjectInfo{}, err
		}
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // a no-op after the rename or the link
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), ctxReader{ctx, r})
	if err == nil {
		if !o.Relaxed {
			err = tmp.Sync()
		}
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("writing %s: %w", key, err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if o.ExpectSHA256 != "" && !strings.EqualFold(o.ExpectSHA256, sum) {
		return ObjectInfo{}, fmt.Errorf("%w: %s has digest %s, expected %s", ErrChecksum, key, sum, o.ExpectSHA256)
	}
	sc, _ := json.Marshal(sidecar{Size: n, SHA256: sum, Meta: o.Meta})
	mtmp, err := os.CreateTemp(dir, TempPrefix+"*")
	if err != nil {
		return ObjectInfo{}, err
	}
	mtmpName := mtmp.Name()
	defer func() { _ = os.Remove(mtmpName) }()
	_, err = mtmp.Write(sc)
	if err == nil {
		if !o.Relaxed {
			err = mtmp.Sync()
		}
	}
	if cerr := mtmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return ObjectInfo{}, err
	}
	mp := p + MetaSuffix
	if o.IfAbsent {
		if err := d.publishIfAbsent(p, mp, tmpName, mtmpName); err != nil {
			return ObjectInfo{}, fmt.Errorf("%s: %w", key, err)
		}
	} else {
		// the sidecar first: an object that is visible always has its sidecar; a sidecar without an object is the residue of a crash and is overwritten by the next write
		if err := os.Rename(mtmpName, mp); err != nil {
			return ObjectInfo{}, err
		}
		if err := os.Rename(tmpName, p); err != nil {
			return ObjectInfo{}, err
		}
	}
	if o.Relaxed {
		// the caller flushes with SyncAll before it publishes
	} else if err := syncDir(dir); err != nil {
		return ObjectInfo{}, err
	}
	fi, err := os.Stat(p)
	if err != nil {
		return ObjectInfo{}, err
	}
	return ObjectInfo{Key: key, Size: n, Modified: fi.ModTime(), SHA256: sum, Meta: o.Meta}, nil
}

// staleSidecar is how old a sidecar without an object must be before it is taken for the residue of a crash. A younger one belongs to a writer that is publishing now, and
// is never removed under its feet.
var staleSidecar = 10 * time.Second

// removeIfOwn removes the file at path only when it is the very file that own names (a link of it): what another writer put there is never ours to remove.
func removeIfOwn(path, own string) {
	a, aerr := os.Stat(path)
	b, berr := os.Stat(own)
	if aerr == nil && berr == nil && os.SameFile(a, b) {
		_ = os.Remove(path)
	}
}

func (d *DirStore) publishIfAbsent(p, mp, tmp, mtmp string) error {
	for attempt := 0; ; attempt++ {
		err := os.Link(mtmp, mp)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		if _, serr := os.Lstat(p); serr == nil {
			return ErrExist
		}
		// a sidecar without an object: the residue of a crash, when it is old. A young one is a writer that is publishing now, and that writer wins.
		fi, serr := os.Lstat(mp)
		if serr != nil {
			if attempt > 3 {
				return ErrExist
			}
			continue // it went away meanwhile: try again
		}
		if attempt > 0 || time.Since(fi.ModTime()) < staleSidecar {
			return ErrExist
		}
		_ = os.Remove(mp)
	}
	if err := os.Link(tmp, p); err != nil {
		// only the sidecar that is ours goes: after a lost race the sidecar at mp is the winner's
		removeIfOwn(mp, mtmp)
		if errors.Is(err, fs.ErrExist) {
			return ErrExist
		}
		return err
	}
	return nil
}

func (d *DirStore) readSidecar(p string) (sidecar, bool) {
	b, err := os.ReadFile(p + MetaSuffix)
	if err != nil {
		return sidecar{}, false
	}
	var s sidecar
	if json.Unmarshal(b, &s) != nil {
		return sidecar{}, false
	}
	return s, true
}

func (d *DirStore) info(key, p string, fi fs.FileInfo) ObjectInfo {
	oi := ObjectInfo{Key: key, Size: fi.Size(), Modified: fi.ModTime()}
	if s, ok := d.readSidecar(p); ok && s.Size == fi.Size() {
		oi.SHA256, oi.Meta = s.SHA256, s.Meta
	}
	return oi
}

// ErrRepositoryGone means the root of a directory repository is not there any more (an unmounted share): a missing object then proves nothing, and it must not be
// read as "the object does not exist".
var ErrRepositoryGone = errors.New("the repository directory is not there")

func (d *DirStore) notExist(key string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		if _, rerr := os.Stat(d.root); rerr != nil {
			return fmt.Errorf("%w: %v", ErrRepositoryGone, rerr)
		}
		return fmt.Errorf("%w: %s", ErrNotExist, key)
	}
	return err
}

// Stat implements Store.
func (d *DirStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	p, err := d.path(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	if err := ctx.Err(); err != nil {
		return ObjectInfo{}, err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return ObjectInfo{}, d.notExist(key, err)
	}
	if !fi.Mode().IsRegular() {
		return ObjectInfo{}, fmt.Errorf("%w: %s", ErrNotExist, key)
	}
	return d.info(key, p, fi), nil
}

// Get implements Store.
func (d *DirStore) Get(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	oi, err := d.Stat(ctx, key)
	if err != nil {
		return nil, ObjectInfo{}, err
	}
	p, _ := d.path(key)
	f, err := os.Open(p)
	if err != nil {
		return nil, ObjectInfo{}, d.notExist(key, err)
	}
	return f, oi, nil
}

// List implements Store. Meta and SHA256 are filled by Stat and Get only: a listing does not read a sidecar of every object.
func (d *DirStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	base, err := d.prefixPath(prefix)
	if err != nil {
		return nil, err
	}
	if _, rerr := os.Stat(d.root); rerr != nil {
		return nil, fmt.Errorf("%w: %v", ErrRepositoryGone, rerr)
	}
	var out []ObjectInfo
	err = filepath.WalkDir(base, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		name := e.Name()
		if e.IsDir() {
			return nil
		}
		if strings.HasSuffix(name, MetaSuffix) || strings.HasPrefix(name, TempPrefix) || !e.Type().IsRegular() {
			return nil
		}
		fi, ierr := e.Info()
		if ierr != nil {
			if errors.Is(ierr, fs.ErrNotExist) {
				return nil
			}
			return ierr
		}
		rel, _ := filepath.Rel(d.root, path)
		out = append(out, ObjectInfo{Key: filepath.ToSlash(rel), Size: fi.Size(), Modified: fi.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// Children implements Store.
func (d *DirStore) Children(ctx context.Context, prefix string) ([]string, error) {
	base, err := d.prefixPath(prefix)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, rerr := os.Stat(d.root); rerr != nil {
		return nil, fmt.Errorf("%w: %v", ErrRepositoryGone, rerr)
	}
	es, err := os.ReadDir(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range es {
		name := e.Name()
		if strings.HasSuffix(name, MetaSuffix) || strings.HasPrefix(name, TempPrefix) {
			continue
		}
		switch {
		case e.IsDir():
			out = append(out, name+"/")
		case e.Type().IsRegular():
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Delete implements Store. The object goes first and its sidecar after it, so that the residue of a crash is a sidecar and never an object without one; the empty
// directories above it are removed, up to the root.
func (d *DirStore) Delete(ctx context.Context, key string) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Remove(p + MetaSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	d.pruneEmpty(filepath.Dir(p))
	return nil
}

// mkdirAll creates dir and its missing parents below the root, with an fsync of the parent of each directory it made.
func (d *DirStore) mkdirAll(dir string) error {
	rel, err := filepath.Rel(d.root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: %s", ErrBadKey, dir)
	}
	cur := d.root
	if rel == "." {
		return nil
	}
	for _, el := range strings.Split(rel, string(filepath.Separator)) {
		next := filepath.Join(cur, el)
		if err := os.Mkdir(next, 0o700); err == nil {
			if err := syncDir(cur); err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrExist) {
			return err
		}
		cur = next
	}
	return nil
}

// syncDir flushes a directory so that a rename in it survives a crash. Windows has no such call and the product does not run there.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) {
		return err
	}
	return nil
}

// RandomHex returns n random bytes as hex (a nonce for a probe marker or a label).
func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system source of randomness failed: nothing can be trusted
	}
	return hex.EncodeToString(b)
}

// Put implements Store. A write that failed leaves no empty directory behind.
func (d *DirStore) Put(ctx context.Context, key string, r io.Reader, o PutOptions) (ObjectInfo, error) {
	oi, err := d.put(ctx, key, r, o)
	if err != nil {
		if p, perr := d.path(key); perr == nil {
			d.pruneEmpty(filepath.Dir(p))
		}
	}
	return oi, err
}

// pruneEmpty removes dir and its parents while they are empty, up to the root.
func (d *DirStore) pruneEmpty(dir string) {
	for ; dir != d.root && strings.HasPrefix(dir, d.root); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil { // not empty (or not ours to remove): stop
			return
		}
	}
}

// SyncAll implements Syncer: one flush of the file system that holds the repository (syncfs on Linux), instead of one for every object written.
func (d *DirStore) SyncAll(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return syncFS(d.root)
}
