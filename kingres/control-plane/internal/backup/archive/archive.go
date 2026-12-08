// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package archive is the WAL archive of the backup feature (design: backup-restore-phase22.md, sections 9.1 and 9.2): Push stores one file of PostgreSQL's WAL in the
// repository of a lineage and Fetch reads it back. They are the code of the helper kingres-backup, which is the archive_command and the restore_command of an instance.
//
// The rules (R4, R19): Push returns success only after the repository confirmed the object; a name never changes its content (the same plaintext digest under a known
// name is a success, a different one is ErrConflict); Fetch answers "does not exist" (repo.ErrNotExist) only when the repository said so, and every other failure is an
// error that the helper turns into an exit status above 125, so that a recovery against a repository that fails stops loudly and never reads a transient error as the
// end of the archive.
package archive

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// Compression names of an archive. The module carries no codec for lz4 and zstd; they are refused by name until one is decided (ErrCompressionUnsupported).
const (
	None = "none"
	Gzip = "gzip"
)

// ErrCompressionUnsupported means the compression asked for is not one this build writes.
var ErrCompressionUnsupported = errors.New("this compression is not available in this release (use gzip or none)")

// ErrCorrupt means an object of the archive does not have the content its metadata says.
var ErrCorrupt = errors.New("archive object is corrupt")

// Meta keys written with every object.
const (
	metaPlainSHA = "plain-sha256"
	metaPlainLen = "plain-size"
	metaCompress = "compression"
)

// Archive is the archive of one lineage in one repository.
type Archive struct {
	Store   repo.Store
	Lineage repo.Lineage
	// Compression is None or Gzip; Level is the gzip level (1..9; a higher setting is clamped).
	Compression string
	Level       int
}

func (a Archive) ext() (string, error) {
	switch a.Compression {
	case "", None:
		return "", nil
	case Gzip:
		return ".gz", nil
	}
	return "", fmt.Errorf("%w: %q", ErrCompressionUnsupported, a.Compression)
}

// variants are the suffixes under which an object may have been stored: the setting of the compression can change between two pushes of the same file.
var variants = repo.WALSuffixes

// PushResult says what Push did.
type PushResult struct {
	Key string
	// AlreadyThere is true when the object existed with the same plaintext digest and nothing was written.
	AlreadyThere bool
	Bytes        int64
}

// FileDigest returns the SHA-256 of a file as hex, and its size.
func FileDigest(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// existing finds the object of a WAL file under any suffix and returns its info, or ErrNotExist.
func (a Archive) existing(ctx context.Context, w repo.WALName) (repo.ObjectInfo, error) {
	for _, v := range variants {
		oi, err := a.Store.Stat(ctx, repo.ArchiveKey(a.Lineage, w, v))
		if err == nil {
			return oi, nil
		}
		if !errors.Is(err, repo.ErrNotExist) {
			return repo.ObjectInfo{}, err
		}
	}
	return repo.ObjectInfo{}, fmt.Errorf("%w: %s", repo.ErrNotExist, w.Name)
}

// Has reports whether the archive holds the file name with the plaintext digest plain ("" accepts any content). It does not read the object, only its metadata.
func (a Archive) Has(ctx context.Context, name, plain string) (bool, error) {
	w, err := repo.ParseWALName(name)
	if err != nil {
		return false, err
	}
	oi, err := a.existing(ctx, w)
	if errors.Is(err, repo.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return plain == "" || oi.Meta[metaPlainSHA] == plain, nil
}

// betweenDigestAndUpload is a place for a test to change the file after it was digested.
var betweenDigestAndUpload = func() {}

// Push stores the file at srcPath as the WAL file name. The name is validated against the forms PostgreSQL archives before any key is built.
func (a Archive) Push(ctx context.Context, srcPath, name string) (PushResult, error) {
	w, err := repo.ParseWALName(name)
	if err != nil {
		return PushResult{}, err
	}
	ext, err := a.ext()
	if err != nil {
		return PushResult{}, err
	}
	if err := a.Lineage.Validate(); err != nil {
		return PushResult{}, err
	}
	plain, size, err := FileDigest(srcPath)
	if err != nil {
		return PushResult{}, fmt.Errorf("reading %s: %w", name, err)
	}
	key := repo.ArchiveKey(a.Lineage, w, ext)
	betweenDigestAndUpload()
	for attempt := 0; attempt < 2; attempt++ {
		switch oi, err := a.existing(ctx, w); {
		case err == nil:
			if oi.Meta[metaPlainSHA] == plain {
				return PushResult{Key: oi.Key, AlreadyThere: true, Bytes: size}, nil
			}
			return PushResult{}, fmt.Errorf("%w: %s is in the archive with other content", repo.ErrConflict, name)
		case !errors.Is(err, repo.ErrNotExist):
			return PushResult{}, err
		}
		f, err := os.Open(srcPath)
		if err != nil {
			return PushResult{}, err
		}
		// what is sent is hashed on the way: a file that changed after it was digested is not kept under the digest of the other bytes
		sent := sha256.New()
		body, closeBody := a.encode(io.TeeReader(f, sent))
		_, perr := a.Store.Put(ctx, key, body, repo.PutOptions{IfAbsent: true,
			Meta: map[string]string{metaPlainSHA: plain, metaPlainLen: strconv.FormatInt(size, 10), metaCompress: nonEmpty(a.Compression)}})
		closeBody()
		_ = f.Close()
		if perr == nil && hex.EncodeToString(sent.Sum(nil)) != plain {
			_ = a.Store.Delete(ctx, key)
			return PushResult{}, fmt.Errorf("%w: %s changed while it was pushed", repo.ErrChecksum, name)
		}
		switch {
		case perr == nil:
			return PushResult{Key: key, Bytes: size}, nil
		case errors.Is(perr, repo.ErrExist):
			continue // another pusher was first (the standby of an always archive): compare its content
		default:
			return PushResult{}, perr
		}
	}
	return PushResult{}, fmt.Errorf("%w: %s was written by another pusher while this one wrote it", repo.ErrConflict, name)
}

func nonEmpty(s string) string {
	if s == "" {
		return None
	}
	return s
}

// encode returns the body to upload: the file itself, or its gzip stream produced as it is read.
func (a Archive) encode(f io.Reader) (io.Reader, func()) {
	if a.Compression != Gzip {
		return f, func() {}
	}
	level := a.Level
	if level < gzip.BestSpeed || level > gzip.BestCompression {
		level = gzip.DefaultCompression
	}
	pr, pw := io.Pipe()
	go func() {
		zw, err := gzip.NewWriterLevel(pw, level)
		if err == nil {
			_, err = io.Copy(zw, f)
		}
		if err == nil {
			err = zw.Close()
		}
		_ = pw.CloseWithError(err)
	}()
	return pr, func() { _ = pr.Close() }
}

// Fetch reads the WAL file name from the archive into destPath (written beside it and renamed, so that PostgreSQL never sees a half file). The error is
// repo.ErrNotExist only when the repository answered that the file is not there; a damaged object is ErrCorrupt or repo.ErrChecksum.
func (a Archive) Fetch(ctx context.Context, name, destPath string) error {
	w, err := repo.ParseWALName(name)
	if err != nil {
		return err
	}
	oi, err := a.existing(ctx, w)
	if err != nil {
		return err
	}
	rc, info, err := a.Store.Get(ctx, oi.Key)
	if err != nil {
		return err
	}
	defer rc.Close()
	want := info.Meta[metaPlainSHA]
	if want == "" {
		return fmt.Errorf("%w: %s has no recorded digest", ErrCorrupt, name)
	}
	var src io.Reader = rc
	if info.Meta[metaCompress] == Gzip {
		zr, err := gzip.NewReader(rc)
		if err != nil {
			return fmt.Errorf("%w: %s: %v", ErrCorrupt, name, err)
		}
		defer zr.Close()
		src = zr
	}
	dir := filepath.Dir(destPath)
	tmp, err := os.CreateTemp(dir, ".kingres-fetch-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	// no more is read than the archive recorded (a segment is at most 1 GiB when none was): a compressed object that unpacks into more is damaged, and is not unpacked to the end
	limit := int64(maxSegmentBytes)
	if l, perr := strconv.ParseInt(info.Meta[metaPlainLen], 10, 64); perr == nil && l >= 0 {
		limit = l
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(src, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("%w: %s holds more than the %d bytes that the archive recorded", ErrCorrupt, name, limit)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", name, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%w: %s has digest %s, the archive recorded %s", repo.ErrChecksum, name, got, want)
	}
	if l := info.Meta[metaPlainLen]; l != "" && l != strconv.FormatInt(n, 10) {
		return fmt.Errorf("%w: %s has %d bytes, the archive recorded %s", ErrCorrupt, name, n, l)
	}
	return os.Rename(tmp.Name(), destPath)
}

// maxSegmentBytes is the largest WAL segment PostgreSQL has (1 GiB).
const maxSegmentBytes = 1 << 30

// Exit statuses of the helper (design 9.2, P14). PostgreSQL treats a status above 125 or a signal as FATAL for the restore_command, and every other non-zero status
// as "the file is not available", which ends the recovery as if the archive were at its end.
const (
	ExitOK = 0
	// ExitNotThere is the status of a fetch for a file that the repository answered it does not have, and of a push that could not be done (PostgreSQL retries it).
	ExitNotThere = 1
	// ExitFatal is every other failure of a fetch.
	ExitFatal = 126
)

// FetchExit maps the error of Fetch to the exit status of the helper: 0, 1 only for an authoritative "does not exist", and above 125 for everything else.
func FetchExit(err error) int {
	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, repo.ErrNotExist):
		return ExitNotThere
	}
	return ExitFatal
}
