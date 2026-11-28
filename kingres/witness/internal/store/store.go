// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package store keeps the state of the witness on disk: one file for each log (the latest checkpoint it cosigned, the epoch records) and the
// evidence log. Every write is made durable before it returns: a temporary file in the same directory, written and synced, renamed over
// the old file, and the directory synced. The witness answers only after Put returned, so a cosignature is never given for a
// checkpoint that a restart could forget.
package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

const (
	maxStateFile = 256 << 10
	evidenceName = "evidence.log"
	// forkEvidenceName holds the evidence that needs the holder of a log key to have signed two histories (a fork, a closing statement that
	// names another head, a second successor). It is never rotated away: it grows until an operator moves it, up to forkEvidenceMax, and a
	// request that would pass the limit is logged and not written (the first evidence is kept, not the last).
	forkEvidenceName = "evidence-fork.log"
	forkEvidenceMax  = 256 << 20
	tmpPrefix        = ".tmp-"
)

// ErrDamaged is wrapped by the error of Open for a state that cannot be trusted.
var ErrDamaged = errors.New("a state file is damaged")

// Store is the durable state. Methods are safe for concurrent use; a caller that reads and then writes a log holds Lock for it.
type Store struct {
	dir         string
	evidenceMax int64

	mu     sync.Mutex
	states map[string]*witness.State
	hashes map[string]string // origin hash to origin
	locks  map[string]*sync.Mutex
	evMu   sync.Mutex
}

// Evidence is a line of the evidence log: a request that was refused although its signature was valid.
type Evidence struct {
	Time   time.Time `json:"time"`
	Kind   string    `json:"kind"`
	Origin string    `json:"origin"`
	Reason string    `json:"reason"`
	Remote string    `json:"remote"`
	// Note is the standard base64 of the note as it was sent (the checkpoint or the closing statement).
	Note string `json:"note"`
}

func fileName(origin string) string { return witness.OriginHash(origin) + ".json" }

// Open creates the directory (mode 0700) and loads every state. A file that does not parse, that names another origin than its own name
// says, or whose numbers do not fit, stops the start: the witness would otherwise cosign from a forgotten position.
func Open(dir string, evidenceMax int64) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("the state directory cannot be created: %w", err)
	}
	s := &Store{dir: dir, evidenceMax: evidenceMax, states: map[string]*witness.State{}, hashes: map[string]string{}, locks: map[string]*sync.Mutex{}}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, tmpPrefix):
			// a write that did not finish: the old file is the state, the temporary file is not
			os.Remove(filepath.Join(dir, name))
		case strings.HasSuffix(name, ".json"):
			st, err := s.read(name)
			if err != nil {
				return nil, fmt.Errorf("%w: %s: %v; the witness refuses to start, because cosigning from a forgotten position could sign a fork. Do not delete the file: if it cannot be repaired, replace this witness by a new one with a new key", ErrDamaged, name, err)
			}
			s.states[st.Origin] = st
			s.hashes[witness.OriginHash(st.Origin)] = st.Origin
		}
	}
	return s, nil
}

func (s *Store) read(name string) (*witness.State, error) {
	f, err := os.Open(filepath.Join(s.dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxStateFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxStateFile {
		return nil, errors.New("the file is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var st witness.State
	if err := dec.Decode(&st); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the object")
	}
	if err := check(&st); err != nil {
		return nil, err
	}
	if fileName(st.Origin) != name {
		return nil, errors.New("the file name does not match the origin inside")
	}
	return &st, nil
}

func check(st *witness.State) error {
	if !witness.ValidName(st.Origin) {
		return errors.New("the origin is not valid")
	}
	if st.Size > 0 || st.CosignedAt != 0 {
		r, err := base64.StdEncoding.Strict().DecodeString(st.Root)
		if err != nil || len(r) != 32 {
			return errors.New("the root is not 32 bytes of base64")
		}
	}
	if st.Size > 1<<62 || st.CosignedAt < 0 || st.Epoch < 0 {
		return errors.New("a number is out of range")
	}
	if st.Closed != nil && (!witness.ValidName(st.Closed.Successor) || st.Closed.Size != st.Size) {
		return errors.New("the closing record does not fit the stored size")
	}
	return nil
}

// Lock takes the lock of one log and returns the function that releases it. Locks exist only for origins that are followed, so the
// table is bounded by the configuration and the closing statements.
func (s *Store) Lock(origin string) func() {
	s.mu.Lock()
	l := s.locks[origin]
	if l == nil {
		l = new(sync.Mutex)
		s.locks[origin] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// Get returns a copy of the state of a log, nil when the witness has none.
func (s *Store) Get(origin string) *witness.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.states[origin]
	if st == nil {
		return nil
	}
	c := *st
	if st.Closed != nil {
		x := *st.Closed
		c.Closed = &x
	}
	if st.Predecessor != nil {
		x := *st.Predecessor
		c.Predecessor = &x
	}
	c.Keys = append([]string(nil), st.Keys...)
	c.Successors = append([]string(nil), st.Successors...)
	return &c
}

// OriginOf maps the origin hash of the monitoring path to an origin.
func (s *Store) OriginOf(hash string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.hashes[hash]
	return o, ok
}

// Put makes the state durable and then visible to Get.
func (s *Store) Put(st *witness.State) error {
	if err := check(st); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := s.writeFile(fileName(st.Origin), append(b, '\n')); err != nil {
		return err
	}
	c := *st
	s.mu.Lock()
	s.states[st.Origin] = &c
	s.hashes[witness.OriginHash(st.Origin)] = st.Origin
	s.mu.Unlock()
	return nil
}

func (s *Store) writeFile(name string, data []byte) error {
	tmp, err := os.CreateTemp(s.dir, tmpPrefix+"*")
	if err != nil {
		return err
	}
	tn := tmp.Name()
	_, werr := tmp.Write(data)
	if werr == nil {
		werr = tmp.Sync()
	}
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tn)
		return fmt.Errorf("the state could not be written: %v %v", werr, cerr)
	}
	if err := os.Rename(tn, filepath.Join(s.dir, name)); err != nil {
		os.Remove(tn)
		return err
	}
	return syncDir(s.dir)
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // a directory cannot be opened for sync there; the rename is as durable as the file system makes it
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// AppendEvidence adds a line to the evidence log and syncs it; when the file would pass the maximum it becomes evidence.log.1 (the
// previous one is replaced) and a new file starts.
func (s *Store) AppendEvidence(e Evidence) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	s.evMu.Lock()
	defer s.evMu.Unlock()
	p := filepath.Join(s.dir, evidenceName)
	if strongKind(e.Kind) {
		p = filepath.Join(s.dir, forkEvidenceName)
		if fi, err := os.Stat(p); err == nil && fi.Size()+int64(len(b)) > forkEvidenceMax {
			return errors.New("the fork evidence file is full (an operator must move it); this record was not written")
		}
	} else if fi, err := os.Stat(p); err == nil && fi.Size()+int64(len(b)) > s.evidenceMax {
		if err := os.Rename(p, p+".1"); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// OriginHashOf is exported for tests of the path.
func OriginHashOf(origin string) string {
	h := sha256.Sum256([]byte(origin))
	return hex.EncodeToString(h[:])
}

// strongKind says whether the evidence of this kind needs the holder of a log key to have signed two histories. A request that only
// repeats an old public checkpoint proves nothing and is not kept at all (the library gives it no evidence kind).
func strongKind(kind string) bool {
	switch kind {
	case "fork", "closing-mismatch", "second-successor":
		return true
	}
	return false
}

// ErrExists is returned by PutNew when the log already has a state.
var ErrExists = errors.New("the log already has a state")

// PutNew is Put for a state that must not replace one: a successor created by a closing statement. The caller holds the lock of the
// origin.
func (s *Store) PutNew(st *witness.State) error {
	s.mu.Lock()
	_, have := s.states[st.Origin]
	s.mu.Unlock()
	if have {
		return ErrExists
	}
	return s.Put(st)
}

// LockCount is the number of per-origin locks made so far (tests: it must not grow with names that came from unsigned requests).
func (s *Store) LockCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.locks)
}
