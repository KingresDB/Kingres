// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradestore

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limits of the store (design section 4).
const (
	// MaxFile is the largest file: the limit of the helper.
	MaxFile = 1 << 30
	// MaxManifest is the largest manifest.
	MaxManifest = 256 << 10
	// DefaultQuota is the default size of the store on a server.
	DefaultQuota = 8 << 30
)

var (
	versionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})$`)
	// ErrQuota: the file does not fit the quota of the store.
	ErrQuota = errors.New("the file does not fit the quota of the upgrade store")
	// ErrExists: the file is in the store already; a release is never written over.
	ErrExists = errors.New("the file is in the upgrade store already")
)

// Store keeps the files of releases under Root: <Root>/<version>-pg<major>/<plain name>, directories 0700 and files 0600. It never follows a link and takes a plain name only.
// A file is written to a temporary name and linked to its final name, which fails when the name exists (a release is never written over, whoever races); the quota is
// reserved under a lock before a byte is copied, so parallel writes cannot together pass it; a release that a fetch or a run holds is never removed by the janitor.
type Store struct {
	Root  string
	Quota int64
	// Reserve is the space that must stay free on the volume of the store after a write: a store on the volume of the data of the instances never fills it (0: not checked).
	Reserve int64
	// Free reads the free space of the volume of a path (nil: FreeBytes); tests give their own.
	Free func(path string) (int64, bool)

	mu       sync.Mutex
	reserved int64
	held     map[string]int
}

// ErrHeld: the release is held by a fetch or a run and is not removed.
var ErrHeld = errors.New("the release is in use")

// tempMaxAge is how old a temporary file must be before the janitor removes it: a copy of a 1 GiB file does not take that long, a copy that died does not come back.
const tempMaxAge = time.Hour

func (s *Store) quota() int64 {
	if s.Quota > 0 {
		return s.Quota
	}
	return DefaultQuota
}

// Dir is the directory of a release of a major.
func (s *Store) Dir(version string, major int) (string, error) {
	if !versionRE.MatchString(version) || (major != 18 && major != 19) {
		return "", fmt.Errorf("%q on PostgreSQL %d is not a release of the store", version, major)
	}
	return filepath.Join(s.Root, version+"-pg"+strconv.Itoa(major)), nil
}

func holdKey(version string, major int) string { return version + "-pg" + strconv.Itoa(major) }

// Held says whether a fetch, a run or a receive holds the release now.
func (s *Store) Held(version string, major int) bool { return s.isHeld(version, major) }

// Hold marks a release as in use (a fetch is writing it, a run reads it) until the returned function is called. The janitor and Delete leave a held release alone.
func (s *Store) Hold(version string, major int) func() {
	k := holdKey(version, major)
	s.mu.Lock()
	if s.held == nil {
		s.held = map[string]int{}
	}
	s.held[k]++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		if s.held[k]--; s.held[k] <= 0 {
			delete(s.held, k)
		}
		s.mu.Unlock()
	}
}

func (s *Store) isHeld(version string, major int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[holdKey(version, major)] > 0
}

// reserve grants room for a write: size when it is known (ErrQuota when it does not fit), else what is left up to MaxFile. The room counts against every other write until
// the returned function is called.
// volumePath is the nearest directory of the store that exists (the root may not be made yet).
func (s *Store) volumePath() string {
	p := s.Root
	for p != "" {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	return "."
}

// reservation is the room that a write holds until it is settled or released.
type reservation struct {
	s     *Store
	grant int64
	done  bool
}

// release gives the room back; it may be called again (the deferred call of a write that was settled).
func (r *reservation) release() {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	r.giveBack()
}

func (r *reservation) giveBack() {
	if !r.done {
		r.done = true
		r.s.reserved -= r.grant
	}
}

// settle makes the file final and gives the room back in one critical section: a write that reads the size of the store (reserve) sees either the room or the file, never both
// (counted twice it would be refused with room left) and never neither.
func (r *reservation) settle(link func() error) error {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	defer r.giveBack()
	return link()
}

func (s *Store) reserve(size int64) (int64, *reservation, error) {
	// The size of the store is read under the lock: a snapshot taken before the lock may predate a write that finished and released its reservation, and the bytes of that write
	// would then be counted nowhere.
	s.mu.Lock()
	defer s.mu.Unlock()
	used, err := s.Usage()
	if err != nil {
		return 0, nil, err
	}
	if s.Reserve > 0 {
		freeFn := s.Free
		if freeFn == nil {
			freeFn = FreeBytes
		}
		if vol, ok := freeFn(s.volumePath()); ok {
			// a write of unknown size (a package that streams from GitHub) may take up to the largest file: the volume must have the room for that and the reserve,
			// or one write can leave the volume 1 GiB below its reserve
			need := size
			if need < 0 {
				need = MaxFile
			}
			if vol-s.reserved-need < s.Reserve {
				return 0, nil, ErrQuota
			}
		}
	}
	free := s.quota() - used - s.reserved
	if free <= 0 || (size >= 0 && size > free) {
		return 0, nil, ErrQuota
	}
	grant := int64(MaxFile)
	if size >= 0 {
		grant = size
	}
	if grant > free {
		grant = free
	}
	s.reserved += grant
	return grant, &reservation{s: s, grant: grant}, nil
}

// Put stores a file under its plain name. The bytes are written to a temporary name, checked against size (when size >= 0) and the quota, and linked into place; a file that
// exists is not replaced (ErrExists). The hash of what was written is returned.
func (s *Store) Put(version string, major int, name string, r io.Reader, size int64) ([sha256.Size]byte, error) {
	return s.put(version, major, name, r, size, nil)
}

// PutChecked is Put that keeps the file only when its SHA-256 is want: a file with another hash is never in the store, not even for a moment under its name.
func (s *Store) PutChecked(version string, major int, name string, r io.Reader, size int64, want [sha256.Size]byte) ([sha256.Size]byte, error) {
	return s.put(version, major, name, r, size, &want)
}

var ErrHash = errors.New("the SHA-256 of the file is not the one in the signed sums")

func (s *Store) put(version string, major int, name string, r io.Reader, size int64, want *[sha256.Size]byte) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	dir, err := s.Dir(version, major)
	if err != nil {
		return sum, err
	}
	if !ValidName(name) || strings.HasPrefix(name, ".tmp-") {
		return sum, fmt.Errorf("%q is not a plain file name", name)
	}
	if size > MaxFile {
		return sum, fmt.Errorf("%s is larger than %d bytes", name, MaxFile)
	}
	limit, room, err := s.reserve(size)
	if err != nil {
		return sum, err
	}
	defer room.release()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return sum, err
	}
	final := filepath.Join(dir, name)
	if _, err := os.Lstat(final); err == nil {
		return sum, ErrExists
	}
	tmp, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return sum, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, limit+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return sum, err
	}
	if size >= 0 && n > size {
		return sum, fmt.Errorf("%s has more bytes than the %d that were announced", name, size)
	}
	if n > limit {
		return sum, ErrQuota
	}
	if size >= 0 && n != size {
		return sum, fmt.Errorf("%s has %d bytes, %d were announced", name, n, size)
	}
	copy(sum[:], h.Sum(nil))
	if want != nil && sum != *want {
		return sum, ErrHash
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return sum, err
	}
	// a hard link fails when the name exists, so two writers of one name cannot replace each other (a rename would)
	if err := room.settle(func() error { return os.Link(tmp.Name(), final) }); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return sum, ErrExists
		}
		return sum, err
	}
	return sum, nil
}

// Verify reports whether the stored file has the hash want. A missing file is fs.ErrNotExist, another hash is ErrHash.
func (s *Store) Verify(version string, major int, name string, want [sha256.Size]byte) error {
	f, err := s.Open(version, major, name)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, MaxFile+1)); err != nil {
		return err
	}
	var got [sha256.Size]byte
	copy(got[:], h.Sum(nil))
	if got != want {
		return ErrHash
	}
	return nil
}

// Remove removes one stored file (what a call that wrote it takes back when it fails).
func (s *Store) Remove(version string, major int, name string) error {
	dir, err := s.Dir(version, major)
	if err != nil {
		return err
	}
	if !ValidName(name) {
		return fmt.Errorf("%q is not a plain file name", name)
	}
	err = os.Remove(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		_ = os.Remove(dir) // only when it is empty
	}
	return err
}

// Open opens a stored file for reading. A name that is not plain, a link and anything that is not a regular file are refused.
func (s *Store) Open(version string, major int, name string) (*os.File, error) {
	dir, err := s.Dir(version, major)
	if err != nil {
		return nil, err
	}
	if !ValidName(name) {
		return nil, fmt.Errorf("%q is not a plain file name", name)
	}
	p := filepath.Join(dir, name)
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	return os.Open(p)
}

// List returns the names of the files of a release, sorted.
func (s *Store) List(version string, major int) ([]string, error) {
	dir, err := s.Dir(version, major)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && ValidName(e.Name()) && !strings.HasPrefix(e.Name(), ".tmp-") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// Delete removes a release of a major; a release that is held is ErrHeld.
func (s *Store) Delete(version string, major int) error {
	dir, err := s.Dir(version, major)
	if err != nil {
		return err
	}
	// the check and the removal are one step under the lock: a hold that begins between them would lose its files
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[holdKey(version, major)] > 0 {
		return ErrHeld
	}
	return os.RemoveAll(dir)
}

// Usage is the number of bytes of the regular files of the store.
func (s *Store) Usage() (int64, error) {
	var n int64
	err := filepath.WalkDir(s.Root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		// a temporary file is not counted: the reservation of the write that makes it covers it, and the hard link that makes it final would count it twice
		if d.Type().IsRegular() && !strings.HasPrefix(d.Name(), ".tmp-") {
			if fi, e := d.Info(); e == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n, err
}

// Janitor removes the releases that keep says no unfinished task uses, and the temporary files of a copy that died. It never removes a release that is held (a fetch is
// writing it, a run reads it) and removes a temporary file only when it is older than tempMaxAge. keep must say true for the releases of every unfinished task of the
// kinds upgrade.fetch and cluster.upgrade, and for every release while the cluster is mixed (a cancel followed by a new run, and an air-gapped cluster, need the files).
func (s *Store) Janitor(keep func(version string, major int) bool) (removed []string, err error) {
	ents, err := os.ReadDir(s.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		name := e.Name()
		i := strings.LastIndex(name, "-pg")
		if !e.IsDir() || i < 0 {
			continue
		}
		major, merr := strconv.Atoi(name[i+3:])
		version := name[:i]
		if merr != nil || !versionRE.MatchString(version) {
			continue
		}
		dir := filepath.Join(s.Root, name)
		if sub, _ := os.ReadDir(dir); sub != nil {
			for _, f := range sub {
				if !strings.HasPrefix(f.Name(), ".tmp-") {
					continue
				}
				if fi, err := f.Info(); err == nil && time.Since(fi.ModTime()) > tempMaxAge {
					_ = os.Remove(filepath.Join(dir, f.Name()))
				}
			}
		}
		if s.isHeld(version, major) || (keep != nil && keep(version, major)) {
			continue
		}
		if err := s.Delete(version, major); err != nil {
			if errors.Is(err, ErrHeld) {
				continue
			}
			return removed, err
		}
		removed = append(removed, name)
	}
	return removed, nil
}

// Manifest is the part of the upgrade manifest that the control plane reads (the format is kingres/verifier/internal/upgrade/manifest.go, format 1). A member that this
// version does not know is an error, and a format that it does not know says that the release needs the manual procedure.
type Manifest struct {
	Format          int                                    `json:"format"`
	Version         string                                 `json:"version"`
	MinFrom         string                                 `json:"min_from"`
	Packages        map[string]map[string]ManifestPlatform `json:"packages"`
	SysdbVersion    int                                    `json:"sysdb_version"`
	InternalVersion string                                 `json:"internal_version"`
	Extensions      map[string]ManifestExtension           `json:"extensions"`
	RoutingSettings []string                               `json:"routing_settings"`
	PreloadChanges  bool                                   `json:"preload_changes"`
	ConffileChanges struct {
		Removed      []string          `json:"removed"`
		Renamed      map[string]string `json:"renamed"`
		NewMandatory []string          `json:"new_mandatory"`
	} `json:"conffile_changes"`
	NotesURL string `json:"notes_url"`
	// BuildCommit is optional and not read yet (the release after the one that ships the image run writes it; design kubernetes-upgrade-image-run.md, Q3).
	BuildCommit *string `json:"build_commit,omitempty"`
}

// ManifestPlatform is what a platform of a major installs.
type ManifestPlatform struct {
	Main     string   `json:"main"`
	Optional []string `json:"optional,omitempty"`
	System   []string `json:"system,omitempty"`
}

// ManifestExtension is one extension of the release.
type ManifestExtension struct {
	DefaultVersion string `json:"default_version"`
	UpdatesFrom    string `json:"updates_from"`
}

// ErrManifestFormat: the manifest has a format version this program does not know.
var ErrManifestFormat = errors.New("the manifest has a format version this program does not know: the release needs the manual procedure")

// ManifestName is the file name of the manifest of a release.
func ManifestName(version string) string { return "kingres-upgrade-" + version + ".json" }

// ParseManifest reads a manifest that was already checked against the signed sums (CheckManifest does both).
func ParseManifest(data []byte) (Manifest, error) {
	var m Manifest
	if len(data) > MaxManifest {
		return m, errors.New("the manifest is too large")
	}
	var head struct {
		Format *int `json:"format"`
	}
	if err := json.Unmarshal(data, &head); err != nil || head.Format == nil {
		return m, errors.New("the manifest is not a JSON object with a format member")
	}
	if *head.Format != 1 {
		return m, ErrManifestFormat
	}
	// a JSON null is not an absent member: build_commit is a commit id or it is not there
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err == nil {
		if raw, ok := probe["build_commit"]; ok && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return Manifest{}, errors.New("the manifest has build_commit null: leave the member out, or give a commit id")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil || dec.More() {
		return Manifest{}, fmt.Errorf("the manifest does not read: %v", err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// CheckManifest is the early check of a manifest: the signed sums list it under the name of its version, the bytes are the listed ones, it reads, and its version is the
// version of its name.
func CheckManifest(entries []Entry, version string, data []byte) (Manifest, error) {
	e, ok := Find(entries, ManifestName(version))
	if !ok {
		return Manifest{}, errors.New("the signed sums do not list the manifest of this release: it cannot be evaluated, and the preflight blocks it")
	}
	if sha256.Sum256(data) != e.Hash {
		return Manifest{}, errors.New("the manifest is not the file that the signed sums list")
	}
	m, err := ParseManifest(data)
	if err != nil {
		return Manifest{}, err
	}
	if m.Version != version {
		return Manifest{}, errors.New("the version in the manifest is not the version of its name")
	}
	return m, nil
}

// Files returns the names of the set of a platform of a major: the main package first, then the optional ones, as the helper takes them.
func (m Manifest) Files(major int, platform string) ([]string, error) {
	p, ok := m.Packages["pg"+strconv.Itoa(major)][platform]
	if !ok || p.Main == "" {
		return nil, fmt.Errorf("the release has no package for %s on PostgreSQL %d", platform, major)
	}
	return append([]string{p.Main}, p.Optional...), nil
}

// Age is how long ago the newest file of a release was written (zero and false when the release has no directory). A release that was written a moment ago may be the half of an
// upload, or a fetch that ended a minute ago: the janitor leaves it alone.
func (s *Store) Age(version string, major int) (time.Duration, bool) {
	dir, err := s.Dir(version, major)
	if err != nil {
		return 0, false
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0, false
	}
	newest := time.Time{}
	if fi, err := os.Stat(dir); err == nil {
		newest = fi.ModTime()
	}
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
	}
	return time.Since(newest), true
}
