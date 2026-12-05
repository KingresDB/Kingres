// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// errEmptyKey is a key file that stayed empty after the short wait.
var errEmptyKey = fmt.Errorf("%w: the key file is empty", ErrUnreadable)

const (
	keyFile  = "store.key"
	hkdfInfo = "kingres-secret-v1"
	// The slot kinds are part of the authenticated data: a staged file renamed to the active name does not open.
	kindActive = "active"
	kindStaged = "staged"
)

// Store is the store of one server, in one directory (design 4.3a A.1): the key (mode 0600), the sealed slots and the tombstones. The directory is made 0700 and
// is to be outside every instance directory, the standby copy and the backup of the system database.
type Store struct {
	dir string
	mu  sync.Mutex // every write, the removal of a stale temp file and the making of the key take this one lock
}

// Open makes the directory (0700) and returns the store. The key is made the first time a secret is written.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, errors.New("secretstore: no directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

type sealed struct {
	V     int    `json:"v"`
	Kind  string `json:"kind"`
	Gen   int64  `json:"gen"`
	Tuple string `json:"tuple"`
	Nonce []byte `json:"nonce"`
	CT    []byte `json:"ct"`
}

type tombstone struct {
	Gen int64 `json:"gen"`
}

func (s *Store) path(id, suffix string) string { return filepath.Join(s.dir, id+"."+suffix) }

// associated is the authenticated data: the id, the slot kind, the generation and the canonical tuple.
func associated(id, kind string, gen int64, tuple string) []byte {
	return []byte(hkdfInfo + "\x00" + id + "\x00" + kind + "\x00" + strconv.FormatInt(gen, 10) + "\x00" + tuple)
}

// key reads the key; with create it makes it (O_EXCL, 0600, fsynced) when there is none and no sealed file exists. A missing key beside sealed files is ErrKeyLost:
// the key is never regenerated silently over files that it would make unreadable.
func (s *Store) key(create bool) ([]byte, error) {
	p := filepath.Join(s.dir, keyFile)
	// A key that another first writer has created (O_EXCL) and not yet written is seen empty: it is read again for a short while before it is called
	// the wrong size (a key that stays short is damaged for good).
	read := func() ([]byte, error) {
		var b []byte
		for i := 0; i < 25; i++ {
			var err error
			b, err = os.ReadFile(p) //nolint:gosec // a fixed name in the store directory
			if err != nil {
				return nil, err
			}
			if len(b) == 32 {
				return b, nil
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(b) == 0 {
			return nil, errEmptyKey
		}
		return nil, fmt.Errorf("%w: the key has the wrong size", ErrUnreadable)
	}
	b, err := read()
	if create && errors.Is(err, errEmptyKey) && !s.hasSealed() {
		// A first writer that crashed between making the key (O_EXCL) and writing it left an empty file for good. With no sealed file beside it nothing was ever
		// sealed under it, so it holds no secret and is made again; beside a sealed file it stays an error (the key is never regenerated silently).
		if rerr := removeFile(p); rerr != nil && !os.IsNotExist(rerr) {
			return nil, rerr
		}
		err = os.ErrNotExist
	}
	if err == nil || !os.IsNotExist(err) {
		return b, err
	}
	if s.hasSealed() {
		return nil, ErrKeyLost
	}
	if !create {
		return nil, ErrNotFound
	}
	k := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, k); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // a fixed name in the store directory
	if err != nil {
		if os.IsExist(err) {
			return read() // two first writes at once: the loser reads the winner's key
		}
		return nil, err
	}
	if _, err := f.Write(k); err != nil {
		_ = f.Close()
		_ = removeFile(p)
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := syncDir(s.dir); err != nil {
		return nil, err
	}
	// A writer that was stalled for long may find its file taken away by a second first writer that made the key again: it then does not seal under a key that is gone.
	if cur, err := os.ReadFile(p); err != nil || string(cur) != string(k) { //nolint:gosec // a fixed name in the store directory
		return nil, fmt.Errorf("%w: the key was replaced while it was made", ErrUnreadable)
	}
	return k, nil
}

func (s *Store) hasSealed() bool {
	ents, _ := os.ReadDir(s.dir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".sealed") {
			return true
		}
	}
	return false
}

func aead(root []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, root, nil, hkdfInfo, 32)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // a directory cannot be opened for sync there; kingresd runs on Linux
	}
	d, err := os.Open(dir) //nolint:gosec // the store directory
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) {
		return err // some systems cannot sync a directory; that is not an error here
	}
	return nil
}

// writeAtomic writes a file that can hold a secret: a stale temp file is removed first (never written over: its mode would stay), the new one is made with O_EXCL and
// 0600, written, fsynced and renamed, and the directory is fsynced. The caller holds the lock.
func (s *Store) writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := removeFile(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // inside the store directory
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = removeFile(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = removeFile(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = removeFile(tmp)
		return err
	}
	if err := renameFile(tmp, path); err != nil {
		_ = removeFile(tmp)
		return err
	}
	return syncDir(s.dir)
}

// RemoveStaleTemps removes the temp files left by a crash between the write and the rename (the start of the server calls it).
func (s *Store) RemoveStaleTemps() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			if err := removeFile(filepath.Join(s.dir, e.Name())); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func (s *Store) seal(root []byte, id, kind string, gen int64, tuple string, pw Password) ([]byte, error) {
	a, err := aead(root)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	ct := a.Seal(nil, nonce, []byte(pw.Reveal()), associated(id, kind, gen, tuple))
	return json.Marshal(sealed{V: 1, Kind: kind, Gen: gen, Tuple: tuple, Nonce: nonce, CT: ct})
}

// slot is what a slot file holds once it has been opened.
type slot struct {
	Gen   int64
	Tuple string
	Pw    Password
}

// open reads and opens a slot. The kind, the id and the generation that are authenticated are those of the file name and the header; a file that was renamed, or
// whose header was changed, does not open.
func (s *Store) open(id, kind string) (slot, error) {
	b, err := os.ReadFile(s.path(id, kind+".sealed")) //nolint:gosec // inside the store directory
	if err != nil {
		if os.IsNotExist(err) {
			return slot{}, ErrNotFound
		}
		return slot{}, ErrUnreadable
	}
	var h sealed
	if json.Unmarshal(b, &h) != nil || h.V != 1 || h.Kind != kind {
		return slot{}, ErrUnreadable
	}
	root, err := s.key(false)
	if err != nil {
		if errors.Is(err, ErrKeyLost) {
			return slot{}, err
		}
		return slot{}, ErrUnreadable
	}
	a, err := aead(root)
	if err != nil {
		return slot{}, ErrUnreadable
	}
	pt, err := a.Open(nil, h.Nonce, h.CT, associated(id, kind, h.Gen, h.Tuple))
	if err != nil {
		return slot{}, ErrUnreadable
	}
	return slot{Gen: h.Gen, Tuple: h.Tuple, Pw: NewPassword(string(pt))}, nil
}

func (s *Store) tombstoneGen(id string) int64 {
	b, err := os.ReadFile(s.path(id, "tombstone")) //nolint:gosec // inside the store directory
	if err != nil {
		return 0
	}
	var t tombstone
	if json.Unmarshal(b, &t) != nil {
		return 0
	}
	return t.Gen
}

// Status is the metadata of a secret: never a value.
type Status struct {
	ActiveGen, StagedGen, TombstoneGen int64
	ActiveTuple, StagedTuple           string
}

// Status reads the generations without returning a password. A slot that cannot be opened is reported with generation -1 (unreadable).
func (s *Store) Status(id string) (Status, error) {
	if !ValidID(id) {
		return Status{}, ErrBadID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{TombstoneGen: s.tombstoneGen(id)}
	for _, k := range []string{kindActive, kindStaged} {
		sl, err := s.open(id, k)
		gen, tup := sl.Gen, sl.Tuple
		switch {
		case err == nil:
		case errors.Is(err, ErrNotFound):
			gen, tup = 0, ""
		default:
			gen, tup = -1, ""
		}
		if k == kindActive {
			st.ActiveGen, st.ActiveTuple = gen, tup
		} else {
			st.StagedGen, st.StagedTuple = gen, tup
		}
	}
	return st, nil
}

// Stage writes the staged slot (the write path of design 4.3a A.3). The generation must be above the active and the staged ones and above a tombstone, so that an
// older or a rival generation is refused; the tuple must be the tuple of the active slot (a reference never changes its tuple: a new reference is needed). The
// active slot is not touched.
func (s *Store) Stage(t Tuple, gen int64, pw Password) error {
	tuple, err := t.Canonical()
	if err != nil {
		return err
	}
	if gen < 1 || pw.Reveal() == "" {
		return ErrBadTuple
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.statusLocked(t.SecretID)
	if err != nil {
		return err
	}
	if gen == st.StagedGen && st.StagedTuple == tuple {
		// The same write again (a repeated step): the same generation, the same tuple and the same password is not a rival.
		if sl, err := s.open(t.SecretID, kindStaged); err == nil && sl.Pw.Equal(pw) {
			return nil
		}
	}
	if gen <= st.ActiveGen || gen <= st.StagedGen {
		return ErrOlderGeneration
	}
	if gen <= st.TombstoneGen {
		return ErrTombstoned
	}
	if st.ActiveGen > 0 && st.ActiveTuple != tuple {
		return ErrTupleChange
	}
	root, err := s.key(true)
	if err != nil {
		return err
	}
	b, err := s.seal(root, t.SecretID, kindStaged, gen, tuple, pw)
	if err != nil {
		return err
	}
	return s.writeAtomic(s.path(t.SecretID, kindStaged+".sealed"), b)
}

func (s *Store) statusLocked(id string) (Status, error) {
	st := Status{TombstoneGen: s.tombstoneGen(id)}
	for _, k := range []string{kindActive, kindStaged} {
		sl, err := s.open(id, k)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return Status{}, err
		}
		if k == kindActive {
			st.ActiveGen, st.ActiveTuple = sl.Gen, sl.Tuple
		} else {
			st.StagedGen, st.StagedTuple = sl.Gen, sl.Tuple
		}
	}
	return st, nil
}

// Promote makes the staged slot of the named generation the active one by a re-seal (open the staged slot, write the active slot under the active kind, remove the
// staged one). It is idempotent: when the active slot already holds that generation it only removes a staged slot of that generation.
func (s *Store) Promote(id string, gen int64) error {
	if !ValidID(id) {
		return ErrBadID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.statusLocked(id)
	if err != nil {
		return err
	}
	if st.ActiveGen == gen && gen > 0 {
		if st.StagedGen == gen {
			_ = removeFile(s.path(id, kindStaged+".sealed"))
		}
		return nil
	}
	if st.StagedGen != gen || gen < 1 {
		return ErrNothingStaged
	}
	if st.ActiveGen > 0 && st.ActiveTuple != st.StagedTuple {
		return ErrTupleChange
	}
	sl, err := s.open(id, kindStaged)
	if err != nil {
		return err
	}
	root, err := s.key(false)
	if err != nil {
		return err
	}
	b, err := s.seal(root, id, kindActive, sl.Gen, sl.Tuple, sl.Pw)
	if err != nil {
		return err
	}
	if err := s.writeAtomic(s.path(id, kindActive+".sealed"), b); err != nil {
		return err
	}
	if err := removeFile(s.path(id, kindStaged+".sealed")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return syncDir(s.dir)
}

// Active opens the active slot and returns its generation, its canonical tuple and the password: the one read that a render makes.
func (s *Store) Active(id string) (gen int64, tuple string, pw Password, err error) {
	if !ValidID(id) {
		return 0, "", Password{}, ErrBadID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sl, err := s.open(id, kindActive)
	if err != nil {
		return 0, "", Password{}, err
	}
	return sl.Gen, sl.Tuple, sl.Pw, nil
}

// Delete removes both slots and writes a tombstone of the generation (above every generation that existed), so that a server that was down does not bring an old
// file back, and a secret made again continues above it.
func (s *Store) Delete(id string, gen int64) error {
	if !ValidID(id) {
		return ErrBadID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.statusLocked(id)
	if err != nil && !errors.Is(err, ErrKeyLost) {
		// an unreadable slot is deleted all the same: the point is that nothing stays
		st = Status{TombstoneGen: s.tombstoneGen(id)}
	}
	top := max(st.ActiveGen, st.StagedGen, st.TombstoneGen)
	if gen <= top {
		gen = top + 1
	}
	b, _ := json.Marshal(tombstone{Gen: gen})
	if err := s.writeAtomic(s.path(id, "tombstone"), b); err != nil {
		return err
	}
	for _, k := range []string{kindActive, kindStaged} {
		if err := removeFile(s.path(id, k+".sealed")); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return syncDir(s.dir)
}

// removeFile and renameFile are os.Remove and os.Rename, tried again for a short bounded time on the Windows sharing errors (see fsretry_windows.go).
func removeFile(p string) error { return retryBusy(func() error { return os.Remove(p) }) }

func renameFile(from, to string) error {
	return retryBusy(func() error { return os.Rename(from, to) })
}
