// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcframe

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// DefaultSpoolMemBytes is the size above which the fragments of one transaction go to disk when Options.SpoolDir is set: 8 MiB.
const DefaultSpoolMemBytes = 8 << 20

// SpoolPrefix starts the name of every file the receiver makes in its spool directory; CleanSpool removes the files left by a crashed process.
const SpoolPrefix = "cdc-txn-"

// CleanSpool removes the spool files that an earlier process left in dir. Call it once at the start of a mirror's receiver, before Open; the directory belongs
// to that one mirror (inside the kingres-cdc state directory), so nothing live is removed.
func CleanSpool(dir string) error {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() && strings.HasPrefix(e.Name(), SpoolPrefix) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// spoolFile is the file of one transaction in assembly: the raw payloads of its fragments, each with a 4 byte length. Keeping the raw payload means the
// events are decoded again, by the same decoder, when they are read back; there is no second format.
type spoolFile struct {
	path   string
	f      *os.File
	w      *bufio.Writer
	events int
	bytes  int64
}

func newSpoolFile(dir string) (*spoolFile, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, SpoolPrefix+"*.spool")
	if err != nil {
		return nil, err
	}
	return &spoolFile{path: f.Name(), f: f, w: bufio.NewWriterSize(f, 256<<10)}, nil
}

func (s *spoolFile) add(payload []byte, events int) error {
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(len(payload)))
	if _, err := s.w.Write(h[:]); err != nil {
		return err
	}
	if _, err := s.w.Write(payload); err != nil {
		return err
	}
	s.events += events
	s.bytes += int64(len(payload)) + 4
	return nil
}

// seal flushes and closes the file for writing; the result reads it back.
func (s *spoolFile) seal() (*spooledTxn, error) {
	err := s.w.Flush()
	if cerr := s.f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(s.path)
		return nil, err
	}
	return &spooledTxn{path: s.path, events: s.events}, nil
}

// abort drops a file that was not completed.
func (s *spoolFile) abort() {
	if s == nil {
		return
	}
	s.f.Close()
	os.Remove(s.path)
}

// spooledTxn implements cce.SpooledEvents over a sealed file.
type spooledTxn struct {
	path   string
	events int
	mu     sync.Mutex
	gone   bool
}

func (t *spooledTxn) Len() int { return t.events }

func (t *spooledTxn) Open() (cce.EventStream, error) {
	t.mu.Lock()
	gone := t.gone
	t.mu.Unlock()
	if gone {
		return nil, errors.New("cdcframe: the spooled transaction was released")
	}
	f, err := os.Open(t.path)
	if err != nil {
		return nil, err
	}
	return &spoolStream{f: f, r: bufio.NewReaderSize(f, 256<<10)}, nil
}

func (t *spooledTxn) Release() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.gone {
		return nil
	}
	t.gone = true
	err := os.Remove(t.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// spoolStream decodes one fragment at a time, so its memory is one frame.
type spoolStream struct {
	f   *os.File
	r   *bufio.Reader
	cur []cce.Event
	i   int
	buf []byte
}

func (s *spoolStream) Next() (cce.Event, error) {
	for s.i >= len(s.cur) {
		var h [4]byte
		if _, err := io.ReadFull(s.r, h[:]); err != nil {
			return cce.Event{}, err // io.EOF at the end
		}
		n := int(binary.BigEndian.Uint32(h[:]))
		if cap(s.buf) < n {
			s.buf = make([]byte, n)
		}
		b := s.buf[:n]
		if _, err := io.ReadFull(s.r, b); err != nil {
			return cce.Event{}, fmt.Errorf("cdcframe: spool file is cut short: %w", noEOF(err))
		}
		fr, err := Decode(b)
		if err != nil {
			return cce.Event{}, fmt.Errorf("cdcframe: spool file: %w", err)
		}
		tx, ok := fr.(*cce.Txn)
		if !ok {
			return cce.Event{}, fmt.Errorf("cdcframe: spool file holds a %T", fr)
		}
		s.cur, s.i = tx.Events, 0
	}
	ev := s.cur[s.i]
	s.i++
	return ev, nil
}

func (s *spoolStream) Close() error { return s.f.Close() }

func (t *spooledTxn) release() {
	if t != nil {
		_ = t.Release()
	}
}

func (a *assembly) discard() {
	if a != nil {
		a.sp.abort()
	}
}

// assemble takes one fragment of a transaction in spool mode. done is false while the transaction is incomplete; at the final fragment it returns the
// transaction: whole in memory when it never grew above the memory bound, otherwise with Spooled set (the returned *spooledTxn is its file).
func (c *Client) assemble(pa **assembly, v *cce.Txn, payload []byte) (whole *cce.Txn, sp *spooledTxn, done bool, err error) {
	a := *pa
	if a == nil {
		if v.Final && v.Fragment == 0 {
			return v, nil, true, nil
		}
		if v.Fragment != 0 {
			return nil, nil, false, fmt.Errorf("cdcframe: transaction %s starts with fragment %d", v.ID, v.Fragment)
		}
		a = &assembly{id: v.ID, seq: v.Seq, fragment: -1}
		*pa = a
	}
	if v.ID != a.id || v.Seq != a.seq || v.Fragment != a.fragment+1 {
		return nil, nil, false, fmt.Errorf("cdcframe: fragment %d of %s (seq %d) after fragment %d of %s (seq %d)", v.Fragment, v.ID, v.Seq, a.fragment, a.id, a.seq)
	}
	if err := a.add(payload, len(v.Events), c.spoolDir, c.memBytes); err != nil {
		return nil, nil, false, fmt.Errorf("cdcframe: spool: %w", err)
	}
	a.fragment = v.Fragment
	if !v.Final {
		return nil, nil, false, nil
	}
	*pa = nil
	whole = &cce.Txn{ID: v.ID, Seq: v.Seq, Position: v.Position, CommitTime: v.CommitTime, Final: true}
	if a.sp == nil {
		for _, raw := range a.raw {
			fr, err := Decode(raw)
			if err != nil {
				return nil, nil, false, err
			}
			whole.Events = append(whole.Events, fr.(*cce.Txn).Events...)
		}
		return whole, nil, true, nil
	}
	st, err := a.sp.seal()
	if err != nil {
		return nil, nil, false, fmt.Errorf("cdcframe: spool: %w", err)
	}
	whole.Spooled = st
	return whole, st, true, nil
}
