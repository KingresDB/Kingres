// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradepeer

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// ShippedKeysDir is where a server that runs from the container image finds the release keys that the image ships (ADR 0080): the same files that the packages put
// there for the helper (ADR 0039).
const ShippedKeysDir = "/opt/kingres/share/release-keys"

const (
	maxShippedKeyFile = 512
	// maxShippedEntries follows the limits of the helper (verifier/internal/upgrade: 256 keys and 1024 markers): a set that the helper accepts is never refused
	// here, or every image server would list nothing once retirements accumulate.
	maxShippedEntries = 256 + 1024
)

var shippedNameRE = regexp.MustCompile(`^([0-9a-f]{64})\.(key|retired)$`)

// ShippedKeys reads the key files that the image ships and answers the key state that a helper would answer for the shipped part of its set. It exists because a server of
// an image has no helper (ADR 0080), and the cluster says a key is trusted only when every server lists it.
//
// Dir is the directory (ShippedKeysDir). Check says whether a file or a directory is safe: nil uses OwnerRootNotWritable (owned by root and not writable by group or
// others). Warn receives one line for everything that is ignored; nil drops it.
//
// The rules are those of the helper where they matter: the directory and each of its parents must be safe, a file must be a regular file that is not a link, safe, small,
// named by the fingerprint of the key in it, and hold one key string and a newline. A file that is not is ignored with a warning, and its key is not listed. A retirement
// file that cannot be read still retires the key that its name gives: a mistake must never bring a retired key back. A directory that is missing or unsafe lists nothing.
type ShippedKeys struct {
	Dir   string
	Check func(fs.FileInfo) error
	Warn  func(string)
}

func (s ShippedKeys) warn(format string, args ...any) {
	if s.Warn != nil {
		s.Warn(fmt.Sprintf(format, args...))
	}
}

func (s ShippedKeys) check(fi fs.FileInfo) error {
	if s.Check != nil {
		return s.Check(fi)
	}
	return OwnerRootNotWritable(fi)
}

// Read returns the keys sorted by fingerprint; a retired one has Retired set.
func (s ShippedKeys) Read() []helperclient.KeyInfo {
	dir := s.Dir
	if dir == "" {
		dir = ShippedKeysDir
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		s.warn("the shipped release keys are not read: %v", err)
		return nil
	}
	for _, start := range []string{real, filepath.Clean(dir)} {
		for d := start; ; d = filepath.Dir(d) {
			fi, err := os.Lstat(d)
			if err != nil {
				s.warn("the shipped release keys are not read: %v", err)
				return nil
			}
			if fi.Mode()&os.ModeSymlink == 0 {
				if !fi.IsDir() {
					s.warn("the shipped release keys are not read: %s is not a directory", d)
					return nil
				}
				if err := s.check(fi); err != nil {
					s.warn("the shipped release keys are not read: %s: %v", d, err)
					return nil
				}
			}
			if p := filepath.Dir(d); p == d {
				break
			}
		}
	}
	ents, err := os.ReadDir(real)
	if err != nil {
		s.warn("the shipped release keys are not read: %v", err)
		return nil
	}
	if len(ents) > maxShippedEntries {
		s.warn("the shipped release keys are not read: the directory holds more than %d entries", maxShippedEntries)
		return nil
	}
	keys := map[string]*helperclient.KeyInfo{}
	retired := map[string]bool{}
	for _, e := range ents {
		m := shippedNameRE.FindStringSubmatch(e.Name())
		if m == nil {
			s.warn("the shipped release keys: %q is not a key file and is ignored", e.Name())
			continue
		}
		fp, kind := m[1], m[2]
		b, err := s.readFile(filepath.Join(real, e.Name()))
		if kind == "retired" {
			retired[fp] = true // even a file that cannot be read or is not valid: see the comment of the type
			if err == nil {
				err = retiredContent(b)
			}
			if err != nil {
				s.warn("the shipped release keys: %s is not read, the key counts as retired: %v", e.Name(), err)
			}
			continue
		}
		if err != nil {
			s.warn("the shipped release keys: %s is ignored: %v", e.Name(), err)
			continue
		}
		text := string(b)
		ks := strings.TrimSuffix(text, "\n")
		if !strings.HasSuffix(text, "\n") || strings.ContainsAny(ks, "\r\n \x00") {
			s.warn("the shipped release keys: %s is not one key string and a newline and is ignored", e.Name())
			continue
		}
		k, err := upgradestore.ParseKeyString(ks)
		if err != nil || k.Fingerprint() != fp {
			s.warn("the shipped release keys: %s does not hold the key of its name and is ignored", e.Name())
			continue
		}
		keys[fp] = &helperclient.KeyInfo{Fingerprint: fp, Source: "shipped", KeyString: ks}
	}
	for fp := range retired {
		k := keys[fp]
		if k == nil {
			// a retirement without its key file: the helper reports the key as retired, not as absent
			k = &helperclient.KeyInfo{Fingerprint: fp, Source: "shipped"}
			keys[fp] = k
		}
		k.Retired = true
	}
	out := make([]helperclient.KeyInfo, 0, len(keys))
	for _, k := range keys {
		out = append(out, *k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Fingerprint < out[j].Fingerprint })
	return out
}

func (s ShippedKeys) readFile(path string) ([]byte, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !lfi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if err := s.check(lfi); err != nil {
		return nil, err
	}
	f, err := openNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, lfi) {
		return nil, errors.New("changed while it was checked")
	}
	if err := s.check(fi); err != nil {
		return nil, err
	}
	if fi.Size() > maxShippedKeyFile {
		return nil, fmt.Errorf("larger than %d bytes", maxShippedKeyFile)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxShippedKeyFile+1))
	if err != nil || len(b) > maxShippedKeyFile {
		return nil, errors.New("cannot be read")
	}
	return b, nil
}

// retiredContent checks a retirement file as the helper does: the lines "retired: <RFC 3339 time>" and "by: <text>", each ended by a newline, and nothing else.
func retiredContent(b []byte) error {
	text := string(b)
	if !strings.HasSuffix(text, "\n") || strings.ContainsAny(strings.TrimSuffix(text, "\n"), "\r\x00") {
		return errors.New("not lines that end with a newline")
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "retired: ") || !strings.HasPrefix(lines[1], "by: ") || len(lines[1]) == len("by: ") {
		return errors.New("not the lines retired and by")
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimPrefix(lines[0], "retired: ")); err != nil {
		return errors.New("the time of the retirement is not RFC 3339")
	}
	return nil
}

// The build marker and the helper path of ADR 0080. A server reads the shipped files itself only where no helper can exist: an official image, whose Dockerfile writes
// ImageMarker (root-owned, not writable by others) and which never carries the helper. A package server in a container (Docker, Podman) has the helper, and its helper
// is the authority for the set, with the keys added at run time and the retirements.
const (
	ImageMarker = "/opt/kingres/share/IMAGE-BUILD"
	HelperPath  = "/opt/kingres/bin/kingres-upgrade-helper"
)

// ImageBuild says that this is the official image: the marker file holds "image" and a newline and passes check (nil: OwnerRootNotWritable), and the helper binary is not
// installed. Anything else, including an error, says no.
func ImageBuild(marker, helper string, check func(fs.FileInfo) error) bool {
	if check == nil {
		check = OwnerRootNotWritable
	}
	if _, err := os.Lstat(helper); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	fi, err := os.Lstat(marker)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 16 || check(fi) != nil {
		return false
	}
	b, err := os.ReadFile(marker)
	return err == nil && string(b) == "image\n"
}
