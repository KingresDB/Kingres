// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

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
type Store struct {
	Root  string
	Quota int64
}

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

// Put stores a file under its plain name. The bytes are written to a temporary name, checked against size (when size >= 0) and the quota, and renamed; a file that exists is
// not replaced. The hash of what was written is returned.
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
	used, err := s.Usage()
	if err != nil {
		return sum, err
	}
	limit := int64(MaxFile)
	if free := s.quota() - used; free < limit {
		limit = free
	}
	if size >= 0 && size > limit {
		return sum, ErrQuota
	}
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
	if err := os.Rename(tmp.Name(), final); err != nil {
		return sum, err
	}
	return sum, nil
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

// Delete removes a release of a major.
func (s *Store) Delete(version string, major int) error {
	dir, err := s.Dir(version, major)
	if err != nil {
		return err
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
		if d.Type().IsRegular() {
			if fi, e := d.Info(); e == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n, err
}

// Janitor removes the releases that keep says no unfinished task uses, and the temporary files of a copy that died. It runs before the preflight. The files are kept while
// the cluster is mixed: the caller then keeps every release (a cancel followed by a new run, and an air-gapped cluster, need them).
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
				if strings.HasPrefix(f.Name(), ".tmp-") {
					_ = os.Remove(filepath.Join(dir, f.Name()))
				}
			}
		}
		if keep != nil && keep(version, major) {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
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
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil || dec.More() {
		return Manifest{}, fmt.Errorf("the manifest does not read: %v", err)
	}
	if !versionRE.MatchString(m.Version) || !versionRE.MatchString(m.MinFrom) || m.SysdbVersion < 1 || len(m.Packages) == 0 {
		return Manifest{}, errors.New("the manifest lacks a version, a lowest version, a schema version or the packages")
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
