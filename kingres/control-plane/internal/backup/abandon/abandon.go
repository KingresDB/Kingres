// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package abandon is the way out of an archive that cannot be drained (design 9.5, R4, B-k): the local abandon, the local switch-off of the WAL summaries and the
// journal that records both. Everything here works with no system database and no control plane: it needs the files of the instance and its own socket. Whatever the
// exit, no segment is ever dropped without a record that says so: the journal line is written before the state file is changed.
package abandon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The two exits.
const (
	// KindArchive drops the segments the helper cannot push (the state file becomes off); the lineage chain is broken.
	KindArchive = "archive"
	// KindSummaries switches the WAL summarizer off; the incremental chain is broken and the archive is untouched.
	KindSummaries = "summaries"
)

// Instances is what the exits need of the instance manager.
type Instances interface {
	UpdateManaged(ctx context.Context, id int, f func(*instance.ManagedSettings) error) error
	Reload(ctx context.Context, id int) error
}

// Request is one exit.
type Request struct {
	Instance int
	// Confirm is the typed confirmation: the instance id and the word abandon, for example "3 abandon" (the word summaries-off for the other exit). Auto skips it.
	Confirm string
	// Reason and Actor go to the journal and, later, to the audit log.
	Reason, Actor string
	// Auto is true when the monitor of the server took the exit itself (the optional automatic exit, B-k).
	Auto bool
	// Percent is the level of the WAL file system that triggered an automatic exit.
	Percent int
}

// Entry is one line of the journal.
type Entry struct {
	Instance int          `json:"instance"`
	Kind     string       `json:"kind"`
	At       time.Time    `json:"at"`
	Actor    string       `json:"actor"`
	Reason   string       `json:"reason"`
	Auto     bool         `json:"auto,omitempty"`
	Percent  int          `json:"percent,omitempty"`
	Lineage  repo.Lineage `json:"lineage"`
}

// Errors.
var (
	ErrConfirmation = errors.New("backup abandon: the typed confirmation is not the instance id and the word")
	ErrReason       = errors.New("backup abandon: a reason is required")
)

// ConfirmationFor is what the administrator types for an exit of an instance.
func ConfirmationFor(kind string, id int) string {
	if kind == KindSummaries {
		return fmt.Sprintf("%d summaries-off", id)
	}
	return fmt.Sprintf("%d abandon", id)
}

// JournalPath is the journal of the server: one JSON object per line, only ever appended to.
func JournalPath(dataDir string) string { return filepath.Join(dataDir, "backup", "abandoned.jsonl") }

// AckPath holds the number of journal lines that the control plane has handled.
func AckPath(dataDir string) string { return filepath.Join(dataDir, "backup", "abandoned.ack") }

var journalMu sync.Mutex

// Append writes one line to the journal and makes it durable before it returns.
func Append(dataDir string, e Entry) error {
	journalMu.Lock()
	defer journalMu.Unlock()
	p := JournalPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // the journal below the data directory
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ReadJournal returns every entry of the journal. A missing file is an empty journal; a line that is not valid is an error, because a record that cannot be read is not
// to be skipped.
func ReadJournal(dataDir string) ([]Entry, error) {
	b, err := os.ReadFile(JournalPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Entry
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("abandon journal line %d: %w", n, err)
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

func readAck(dataDir string) int {
	b, err := os.ReadFile(AckPath(dataDir))
	if err != nil {
		return 0
	}
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &n); err != nil || n < 0 {
		return 0
	}
	return n
}

// Pending returns the entries that the control plane has not handled yet, and how many entries the journal has.
func Pending(dataDir string) (entries []Entry, total int, err error) {
	all, err := ReadJournal(dataDir)
	if err != nil {
		return nil, 0, err
	}
	n := readAck(dataDir)
	if n > len(all) {
		n = len(all)
	}
	return all[n:], len(all), nil
}

// Ack records that the first n entries are handled.
func Ack(dataDir string, n int) error {
	journalMu.Lock()
	defer journalMu.Unlock()
	p := AckPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".ack-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := fmt.Fprintf(tmp, "%d\n", n); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func check(kind string, r Request) error {
	if !r.Auto {
		if strings.TrimSpace(r.Confirm) != ConfirmationFor(kind, r.Instance) {
			return ErrConfirmation
		}
		if strings.TrimSpace(r.Reason) == "" {
			return ErrReason
		}
	}
	return nil
}

func entry(kind string, r Request, st archive.State, now time.Time) Entry {
	reason := strings.TrimSpace(r.Reason)
	if r.Auto && reason == "" {
		reason = "the automatic exit at the level of the WAL file system"
	}
	return Entry{Instance: r.Instance, Kind: kind, At: now.UTC(), Actor: r.Actor, Reason: reason, Auto: r.Auto, Percent: r.Percent, Lineage: st.Lineage}
}

// Archive is the local abandon of an instance (design 9.5, exit 2): the journal line first, then the state file off with the abandon flag and the summarizer off in
// the managed file, then a reload straight over the private socket (no REST, no task, no system database). PostgreSQL then recycles the held segments at its next
// checkpoint and the helper lets them go, counting them. It is safe to repeat: an instance that is already abandoned is left as it is and nothing is journalled again.
func Archive(ctx context.Context, m Instances, dataDir string, r Request, now time.Time) (Entry, bool, error) {
	if err := check(KindArchive, r); err != nil {
		return Entry{}, false, err
	}
	p := archive.StatePath(dataDir, false, r.Instance)
	st, err := archive.ReadState(p)
	if err != nil {
		return Entry{}, false, fmt.Errorf("instance %d: the state file: %w", r.Instance, err)
	}
	if st.State == archive.StateOff && st.Abandoned {
		return Entry{}, false, nil
	}
	e := entry(KindArchive, r, st, now)
	if err := Append(dataDir, e); err != nil {
		return Entry{}, false, fmt.Errorf("the journal: %w", err)
	}
	st.State, st.Abandoned = archive.StateOff, true
	if err := archive.WriteState(p, st); err != nil {
		return e, false, fmt.Errorf("instance %d: the state file: %w", r.Instance, err)
	}
	if err := summarizerOff(ctx, m, r.Instance); err != nil {
		return e, true, err
	}
	return e, true, nil
}

// SummariesOff is the local exit for a summarizer that holds WAL back (design 9.5, exit 2a): summarize_wal off by a reload, the same journal, and a mark in the state
// file so that the monitor does not switch it on again. Its price is the incremental chain, not the archive.
func SummariesOff(ctx context.Context, m Instances, dataDir string, r Request, now time.Time) (Entry, bool, error) {
	if err := check(KindSummaries, r); err != nil {
		return Entry{}, false, err
	}
	p := archive.StatePath(dataDir, false, r.Instance)
	st, err := archive.ReadState(p)
	if err != nil {
		return Entry{}, false, fmt.Errorf("instance %d: the state file: %w", r.Instance, err)
	}
	if st.SummariesOff {
		return Entry{}, false, nil
	}
	e := entry(KindSummaries, r, st, now)
	if err := Append(dataDir, e); err != nil {
		return Entry{}, false, fmt.Errorf("the journal: %w", err)
	}
	st.SummariesOff = true
	if err := archive.WriteState(p, st); err != nil {
		return e, false, fmt.Errorf("instance %d: the state file: %w", r.Instance, err)
	}
	if err := summarizerOff(ctx, m, r.Instance); err != nil {
		return e, true, err
	}
	return e, true, nil
}

// ResumeSummaries lets the monitor switch the summarizer on again in the primary (after the full backup that follows an exit).
func ResumeSummaries(dataDir string, id int) error {
	p := archive.StatePath(dataDir, false, id)
	st, err := archive.ReadState(p)
	if err != nil {
		return err
	}
	if !st.SummariesOff {
		return nil
	}
	st.SummariesOff = false
	return archive.WriteState(p, st)
}

// summarizerOff writes summarize_wal off into the managed file and reloads the instance; an instance that is not running takes the file when it starts.
func summarizerOff(ctx context.Context, m Instances, id int) error {
	err := m.UpdateManaged(ctx, id, func(s *instance.ManagedSettings) error {
		if s.Backup != nil {
			b := *s.Backup
			b.Summarize = false
			s.Backup = &b
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("instance %d: the managed settings: %w", id, err)
	}
	if err := m.Reload(ctx, id); err != nil && !errors.Is(err, instance.ErrNotRunning) {
		return fmt.Errorf("instance %d: reload: %w", id, err)
	}
	return nil
}
