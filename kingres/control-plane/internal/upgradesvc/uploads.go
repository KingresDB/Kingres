// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// The rules of a chunk, the same as the data uploads (contract 0.19.0).
const (
	ChunkAlign    = 65536
	ChunkBytesMax = 64 << 20
	// uploadTTL is how long an upload may stay without a byte before the janitor removes it.
	uploadTTL = 48 * time.Hour
	// the names of the two files that come first
	SumsName = "kingres-SHA256SUMS"
	NoteName = "kingres-SHA256SUMS.note"
)

var (
	debRE = regexp.MustCompile(`^kingres(?:-(?:plpython|plperl|jit|dev))?_([0-9]+\.[0-9]+\.[0-9]+)\+pg(18|19)-[0-9]+(?:\+deb[1-9][0-9]{0,2})?_amd64\.deb$`)
	rpmRE = regexp.MustCompile(`^kingres-pg(18|19)(?:-(?:plpython|plperl|jit|devel))?-([0-9]+\.[0-9]+\.[0-9]+)-[0-9]+\.(?:el|fc)[0-9]+\.x86_64\.rpm$`)
	manRE = regexp.MustCompile(`^kingres-upgrade-([0-9]+\.[0-9]+\.[0-9]+)\.json$`)
)

// classify says what a file name is: the version and the major (0 for a file of both majors) of a package or a manifest, or "sums" and "note".
func classify(name string) (kind, version string, major int) {
	// the single sums file of a release up to 0.4.1, or one part of the checksums of 0.5.0 and later (kingres-SHA256SUMS-<part>), each with its own note
	if upgradestore.IsSumsName(name) {
		return "sums", "", 0
	}
	if upgradestore.IsNoteName(name) {
		return "note", "", 0
	}
	if m := debRE.FindStringSubmatch(name); m != nil {
		mj, _ := strconv.Atoi(m[2])
		return "package", m[1], mj
	}
	if m := rpmRE.FindStringSubmatch(name); m != nil {
		mj, _ := strconv.Atoi(m[1])
		return "package", m[2], mj
	}
	if m := manRE.FindStringSubmatch(name); m != nil {
		return "manifest", m[1], 0
	}
	return "", "", 0
}

// signedUploadTTL is how long the completed upload of the sums or of the note is kept: the release that they belong to is uploaded within this time or not at all.
const signedUploadTTL = 14 * 24 * time.Hour

type uploadMeta struct {
	ID        string    `json:"id"`
	FileName  string    `json:"fileName"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	Complete  bool      `json:"complete"`
	Sum       string    `json:"sum,omitempty"`
}

// Uploads keeps the uploads of release files: <Root>/<id>/meta.json and <Root>/<id>/data, a chunk at a time. The offset is the size of the file, so that it is right
// after a crash. A completed file is handed to the Sink, which checks it against the signed sums and moves it into the store.
type Uploads struct {
	Root  string
	Quota int64
	Now   func() time.Time
	// Reserve is the space that must stay free on the volume after an upload (0: not checked); Free reads it (nil: upgradestore.FreeBytes).
	Reserve int64
	Free    func(path string) (int64, bool)
	// Sink receives a file that is complete, its SHA-256 already computed. It returns a problem when the file must be refused (the upload is then deleted).
	Sink func(meta UploadFile) error
	// Listed says whether the signed sums that were uploaded list a name: (listed, known). known is false while the sums and the note are not both complete.
	Listed func(name string) (listed, known bool)

	mu    sync.Mutex
	locks sync.Map // the lock of each upload, by id
}

// UploadFile is a completed upload, as the sink sees it.
type UploadFile struct {
	Name string
	Path string
	Size int64
	Sum  [sha256.Size]byte
}

func (u *Uploads) now() time.Time {
	if u.Now != nil {
		return u.Now().UTC()
	}
	return time.Now().UTC()
}

func (u *Uploads) dir(id string) string { return filepath.Join(u.Root, id) }

func validID(id string) bool {
	if id == "" || len(id) > 20 {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (u *Uploads) read(id string) (uploadMeta, error) {
	var m uploadMeta
	if !validID(id) {
		return m, problem.New(problem.NotFound, "No such upload.")
	}
	b, err := os.ReadFile(filepath.Join(u.dir(id), "meta.json"))
	if err != nil {
		return m, problem.New(problem.NotFound, "No such upload.")
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, problem.New(problem.NotFound, "No such upload.")
	}
	return m, nil
}

func (u *Uploads) write(m uploadMeta) error {
	b, _ := json.Marshal(m)
	tmp := filepath.Join(u.dir(m.ID), ".meta.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(u.dir(m.ID), "meta.json"))
}

func (u *Uploads) view(m uploadMeta) Upload {
	off := int64(0)
	if fi, err := os.Stat(filepath.Join(u.dir(m.ID), "data")); err == nil {
		off = fi.Size()
	}
	state := "receiving"
	var sum *string
	if m.Complete {
		state = "complete"
		s := m.Sum
		sum = &s
		off = m.Size
	}
	return Upload{UploadID: m.ID, State: state, FileName: m.FileName, SizeBytes: m.Size, Offset: off, ChunkBytesMax: ChunkBytesMax, ChunkAlign: ChunkAlign, SHA256: sum,
		ExpiresAt: m.CreatedAt.Add(uploadTTL)}
}

func (u *Uploads) used() int64 {
	var n int64
	ents, _ := os.ReadDir(u.Root)
	for _, e := range ents {
		if m, err := u.read(e.Name()); err == nil {
			n += m.Size
		}
	}
	return n
}

// Create starts the upload of one file.
func (u *Uploads) Create(req CreateUploadRequest) (Upload, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !upgradestore.ValidName(req.FileName) {
		return Upload{}, problem.Validation("The file name is not a plain name of a release file.", problem.FieldError{Field: "/fileName", Message: "letters, digits, dot, dash, underscore and plus", Code: "pattern"})
	}
	kind, _, _ := classify(req.FileName)
	if kind == "" {
		return Upload{}, problem.Validation("The file is not a file of a release: the sums, their note, the manifest or a package.", problem.FieldError{Field: "/fileName", Message: "not a file of a release", Code: "unknown_value"})
	}
	if req.SizeBytes < 1 || req.SizeBytes > upgradestore.MaxFile {
		return Upload{}, problem.Validation("The size is between 1 byte and 1 GiB.", problem.FieldError{Field: "/sizeBytes", Message: "out of range", Code: "range"})
	}
	if req.SHA256 != "" && !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(req.SHA256) {
		return Upload{}, problem.Validation("The SHA-256 is 64 lower case hexadecimal digits.", problem.FieldError{Field: "/sha256", Message: "not a SHA-256", Code: "pattern"})
	}
	if kind != "sums" && kind != "note" {
		listed, known := u.Listed(req.FileName)
		if !known {
			return Upload{}, problem.New(problem.UpgradeUploadOrder, "Upload the sums and their signed note first.")
		}
		if !listed {
			return Upload{}, problem.Validation("The signed sums do not list this file.", problem.FieldError{Field: "/fileName", Message: "not in the signed sums", Code: "unknown_value"})
		}
	}
	quota := u.Quota
	if quota <= 0 {
		quota = upgradestore.DefaultQuota
	}
	if u.used()+req.SizeBytes > quota {
		return Upload{}, problem.New(problem.TransferQuotaExceeded, "The file does not fit the quota of the upgrade store.")
	}
	if u.Reserve > 0 {
		freeFn := u.Free
		if freeFn == nil {
			freeFn = upgradestore.FreeBytes
		}
		_ = os.MkdirAll(u.Root, 0o700)
		if vol, ok := freeFn(u.Root); ok && vol-req.SizeBytes < u.Reserve {
			return Upload{}, problem.New(problem.TransferQuotaExceeded, "The volume of the upgrade store would be left with less free space than the reserve: free space first.")
		}
	}
	// one open upload for a name: a second would race for the same file
	ents, _ := os.ReadDir(u.Root)
	next, replaced := int64(0), false
	for _, e := range ents {
		if m, err := u.read(e.Name()); err == nil {
			if id, _ := strconv.ParseInt(m.ID, 10, 64); id > next {
				next = id
			}
			if m.FileName == req.FileName {
				if m.Complete {
					// a completed upload of this name belongs to a release that is stored: the new file is the one of the next release, so the old record goes
					_ = os.RemoveAll(u.dir(m.ID))
					replaced = true
					continue
				}
				return Upload{}, problem.New(problem.Conflict, "An upload of this file exists: continue or delete it.")
			}
		}
	}
	if replaced && (kind == "sums" || kind == "note") {
		// the sums files of every release have the same names, so the other half of the old pair goes with it: kept, it would be compared with the new half, which does not match
		// it, and the files of the next release would be refused
		other := upgradestore.NoteOf(req.FileName)
		if kind == "note" {
			other = strings.TrimSuffix(req.FileName, ".note")
		}
		for _, e := range ents {
			if m, err := u.read(e.Name()); err == nil && m.Complete && m.FileName == other {
				_ = os.RemoveAll(u.dir(m.ID))
			}
		}
	}
	m := uploadMeta{ID: strconv.FormatInt(next+1, 10), FileName: req.FileName, Size: req.SizeBytes, SHA256: req.SHA256, CreatedAt: u.now()}
	if err := os.MkdirAll(u.dir(m.ID), 0o700); err != nil {
		return Upload{}, err
	}
	if err := os.WriteFile(filepath.Join(u.dir(m.ID), "data"), nil, 0o600); err != nil {
		return Upload{}, err
	}
	if err := u.write(m); err != nil {
		return Upload{}, err
	}
	return u.view(m), nil
}

// Get returns an upload.
func (u *Uploads) Get(id string) (Upload, error) {
	m, err := u.read(id)
	if err != nil {
		return Upload{}, err
	}
	return u.view(m), nil
}

// Chunk appends a chunk at offset. length is the Content-Length (-1 when unknown, which is refused).
func (u *Uploads) Chunk(id string, offset, length int64, body io.Reader) (int64, error) {
	// one chunk of one upload at a time; the lock of all the uploads is held for the checks and for the end of the file, not while the bytes arrive from a slow client
	il := u.idLock(id)
	il.Lock()
	defer il.Unlock()
	m, path, last, err := u.chunkCheck(id, offset, length)
	if err != nil {
		return 0, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, io.LimitReader(body, length))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil || n != length {
		// the whole bytes that arrived are kept only up to the last multiple of the alignment: a cut chunk leaves a file that the next chunk can continue
		keep := offset + (n/ChunkAlign)*ChunkAlign
		_ = os.Truncate(path, keep)
		return 0, fmt.Errorf("the chunk was cut short: %v", err)
	}
	if !last {
		return offset + length, nil
	}
	// the hash of the whole file is made under the lock of this upload only: the lock of all of them is taken for the sink and the record
	sum, herr := hashFile(path)
	u.mu.Lock()
	defer u.mu.Unlock()
	return offset + length, u.finish(m, path, sum, herr)
}

// hashFile is the SHA-256 of a file.
func hashFile(path string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	h := sha256.New()
	_, cerr := io.Copy(h, f)
	f.Close()
	if cerr != nil {
		return sum, cerr
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// idLock is the lock of one upload.
func (u *Uploads) idLock(id string) *sync.Mutex {
	l, _ := u.locks.LoadOrStore(id, &sync.Mutex{})
	return l.(*sync.Mutex)
}

// chunkCheck is the part of Chunk that reads the state of the upload, under the lock of all of them.
func (u *Uploads) chunkCheck(id string, offset, length int64) (m uploadMeta, path string, last bool, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if m, err = u.read(id); err != nil {
		return
	}
	if m.Complete {
		err = problem.New(problem.Conflict, "The upload is complete.")
		return
	}
	path = filepath.Join(u.dir(id), "data")
	fi, serr := os.Stat(path)
	if serr != nil {
		err = problem.New(problem.NotFound, "No such upload.")
		return
	}
	if offset != fi.Size() {
		err = &OffsetError{Offset: fi.Size()}
		return
	}
	if length < 1 {
		err = problem.Validation("The Content-Length of a chunk is needed.", problem.FieldError{Field: "Content-Length", Message: "required", Code: "required"})
		return
	}
	if length > ChunkBytesMax || offset+length > m.Size {
		err = problem.New(problem.ChunkTooLarge, "The chunk is larger than the limit or reaches past the size of the file.")
		return
	}
	last = offset+length == m.Size
	if !last && length%ChunkAlign != 0 {
		err = problem.Validation("A chunk that is not the last is a multiple of 65536 bytes.", problem.FieldError{Field: "Content-Length", Message: "not a multiple of 65536", Code: "multiple"})
	}
	return
}

// finish checks a file that has all its bytes: its SHA-256 (against the declared one and against the signed sums), then hands it to the sink.
func (u *Uploads) finish(m uploadMeta, path string, sum [sha256.Size]byte, herr error) (err error) {
	// a failure that is not a verdict on the file (the file could not be read for its hash, or the sink or the record could not be
	// written) leaves the upload empty, not stuck full: a full file refuses every further chunk, so the client could never retry
	defer func() {
		if err == nil {
			return
		}
		var p *problem.Problem
		if errors.As(err, &p) || errors.Is(err, os.ErrNotExist) {
			return
		}
		_ = os.Truncate(path, 0)
	}()
	if herr != nil {
		return herr
	}
	m.Sum = hex.EncodeToString(sum[:])
	refuse := func(msg string) error {
		_ = os.RemoveAll(u.dir(m.ID))
		return problem.New(problem.UploadChecksumMismatch, msg)
	}
	if m.SHA256 != "" && m.SHA256 != m.Sum {
		return refuse("The SHA-256 of the file is not the one that was declared. The upload was deleted.")
	}
	if u.Sink != nil {
		if err := u.Sink(UploadFile{Name: m.FileName, Path: path, Size: m.Size, Sum: sum}); err != nil {
			var p *problem.Problem
			if errors.As(err, &p) {
				_ = os.RemoveAll(u.dir(m.ID))
				return p
			}
			return err
		}
	}
	m.Complete = true
	return u.write(m)
}

// OffsetError is a chunk at another offset than the server's.
type OffsetError struct{ Offset int64 }

func (e *OffsetError) Error() string {
	return "the offset of the chunk is not the offset of the upload"
}

// Delete removes an upload and its staged bytes.
func (u *Uploads) Delete(id string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, err := u.read(id); err != nil {
		return err
	}
	return os.RemoveAll(u.dir(id))
}

// Janitor removes the uploads that received nothing for the time to live (a complete upload is kept: the store holds the file, the record is small).
func (u *Uploads) Janitor() (removed int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	ents, _ := os.ReadDir(u.Root)
	for _, e := range ents {
		m, err := u.read(e.Name())
		if err != nil {
			continue
		}
		if m.Complete {
			// the bytes of a package live in the store now; the sums and the note stay for a while (they are small and the rule of the order reads them) and then go
			if !upgradestore.IsSumsName(m.FileName) && !upgradestore.IsNoteName(m.FileName) {
				_ = os.Remove(filepath.Join(u.dir(m.ID), "data"))
			} else if u.now().Sub(m.CreatedAt) > signedUploadTTL {
				_ = os.RemoveAll(u.dir(m.ID))
				removed++
			}
			continue
		}
		if fi, err := os.Stat(filepath.Join(u.dir(m.ID), "data")); err == nil && u.now().Sub(fi.ModTime()) > uploadTTL {
			_ = os.RemoveAll(u.dir(m.ID))
			removed++
		}
	}
	return removed
}
