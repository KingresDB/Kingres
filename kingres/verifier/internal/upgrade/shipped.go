// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// The release side of the shipped key directory (ADR 0039, design section 7). A package puts these files in ShippedDir (`/opt/kingres/share/release-keys/`), where
// the helper reads them as the shipped part of the key set:
//
//	<fingerprint>.key      the key string and a newline, nothing else
//	<fingerprint>.retired  "retired: <RFC 3339 time>" and "by: <text>", each with a newline: a retirement that this release ships
//
// The release script keeps the source directory in the tree (kingres/packaging/release-keys) and checks it with `kingres-release-tool keys-check`, which reads it with the
// very code of the helper, so that a directory that the tool accepts is a directory that the helper loads.

// ShippedKeyFile is the name and the content of the file that ships key k.
func ShippedKeyFile(k signednote.Key) (name string, content []byte) {
	return Fingerprint(k) + ".key", []byte(release.VKey(k.Public) + "\n")
}

// ShippedRetiredFile is the name and the content of the file that ships the retirement of the key with the given fingerprint.
func ShippedRetiredFile(fingerprint, by string, at time.Time) (name string, content []byte, err error) {
	if !fingerprintRE.MatchString(fingerprint) {
		return "", nil, ErrFingerprint
	}
	by = strings.TrimSpace(by)
	if by == "" || len(by) > 120 || strings.ContainsAny(by, "\r\n\x00") {
		return "", nil, errors.New("the reason is empty, too long, or has more than one line")
	}
	return fingerprint + ".retired", []byte("retired: " + at.UTC().Format(time.RFC3339) + "\nby: " + by + "\n"), nil
}

// CheckShippedDir reads a source directory of shipped keys as the helper reads the installed one, without the rule of ownership (the files of a source tree are
// owned by whoever made them; the package gives them to root). It returns the keys with their retirements and the names that the helper would ignore (strays); a
// directory with a stray is the caller's to refuse.
func CheckShippedDir(dir string) ([]KeyInfo, []string, error) {
	tmp, err := os.MkdirTemp("", "kingres-keys-check-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmp)
	s := &KeyStore{ShippedDir: dir, AddedDir: tmp, SeenDir: tmp, CheckOwner: func(fs.FileInfo) error { return nil }}
	keys, err := s.Load()
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", dir, err)
	}
	return keys, s.Strays(), nil
}
