// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// WALRange is one entry of the WAL-Ranges of the manifest of a base backup (design P8): the WAL between Start and End on Timeline is needed to make the backup
// consistent, and it must be in the archive before the backup is called complete.
type WALRange struct {
	Timeline uint32 `json:"timeline"`
	StartLSN string `json:"startLsn"`
	EndLSN   string `json:"endLsn"`
}

// BackupRecord is backup.json, the record of one backup of one lineage that lies beside its files; the repository, not the system database, is the truth about a
// backup (design 6.1), and a rebuild of the catalogue reads these records.
type BackupRecord struct {
	Format          int        `json:"format"`
	Lineage         Lineage    `json:"lineage"`
	Label           string     `json:"label"`
	Kind            string     `json:"kind"` // "full" or "incremental"
	ParentLabel     string     `json:"parentLabel,omitempty"`
	PGMajor         int        `json:"pgMajor"`
	Timeline        uint32     `json:"timeline"`
	StartLSN        string     `json:"startLsn"`
	EndLSN          string     `json:"endLsn"`
	WALRanges       []WALRange `json:"walRanges"`
	WALSegmentSize  int64      `json:"walSegmentSize"`
	SourceInstance  int        `json:"sourceInstance"`
	SourceRole      string     `json:"sourceRole"`
	SizeBytes       int64      `json:"sizeBytes"`
	StoredBytes     int64      `json:"storedBytes"`
	Files           int64      `json:"files"`
	Dirs            []string   `json:"dirs,omitempty"`
	ManifestSHA256  string     `json:"manifestSha256"`
	StartedAt       time.Time  `json:"startedAt"`
	FinishedAt      time.Time  `json:"finishedAt"`
	EncryptionKeyID string     `json:"encryptionKeyId,omitempty"`
	// FallbackReason says why a backup that was asked for as an incremental is a full one.
	FallbackReason string `json:"fallbackReason,omitempty"`
}

// Backup kinds.
const (
	KindFull        = "full"
	KindIncremental = "incremental"
)

// ErrBackupIncomplete means the backup has no complete marker: it is a failed or a running backup and is never used.
var ErrBackupIncomplete = errors.New("the backup is not complete")

// WriteBackupComplete writes backup.json and then the complete marker: the marker is the last object of a backup, so that a reader never sees a half backup.
func WriteBackupComplete(ctx context.Context, s Store, rec BackupRecord) error {
	if err := ValidLabel(rec.Label); err != nil {
		return err
	}
	rec.Format = FormatVersion
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	pre := BackupPrefix(rec.Lineage, rec.Label)
	if _, err := s.Put(ctx, pre+BackupInfoName, bytes.NewReader(b), PutOptions{}); err != nil {
		return err
	}
	_, err = s.Put(ctx, pre+CompleteName, strings.NewReader(rec.Label+"\n"), PutOptions{})
	return err
}

// ReadBackup reads the record of a backup; ErrBackupIncomplete when the complete marker is missing.
func ReadBackup(ctx context.Context, s Store, l Lineage, label string) (BackupRecord, error) {
	if err := ValidLabel(label); err != nil {
		return BackupRecord{}, err
	}
	pre := BackupPrefix(l, label)
	if _, err := s.Stat(ctx, pre+CompleteName); err != nil {
		if errors.Is(err, ErrNotExist) {
			return BackupRecord{}, fmt.Errorf("%w: %s", ErrBackupIncomplete, label)
		}
		return BackupRecord{}, err
	}
	rc, _, err := s.Get(ctx, pre+BackupInfoName)
	if err != nil {
		return BackupRecord{}, fmt.Errorf("the record of backup %s: %w", label, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, 64<<20))
	if err != nil {
		return BackupRecord{}, err
	}
	var rec BackupRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return BackupRecord{}, fmt.Errorf("the record of backup %s: %w", label, err)
	}
	if rec.Format > FormatVersion || rec.Label != label {
		return BackupRecord{}, fmt.Errorf("the record of backup %s is of another format or of another backup", label)
	}
	return rec, nil
}

// ListBackups returns the complete backups of a lineage, oldest first, and the labels of the incomplete ones (failed or running), in two lists.
func ListBackups(ctx context.Context, s Store, l Lineage) (complete []BackupRecord, incomplete []string, err error) {
	names, err := s.Children(ctx, BackupLineagePrefix(l))
	if err != nil {
		return nil, nil, err
	}
	for _, n := range names {
		label := strings.TrimSuffix(n, "/")
		if label == n || ValidLabel(label) != nil {
			continue
		}
		rec, rerr := ReadBackup(ctx, s, l, label)
		switch {
		case rerr == nil:
			complete = append(complete, rec)
		case errors.Is(rerr, ErrBackupIncomplete):
			incomplete = append(incomplete, label)
		default:
			return nil, nil, rerr
		}
	}
	sort.Slice(complete, func(i, j int) bool { return complete[i].Label < complete[j].Label })
	sort.Strings(incomplete)
	return complete, incomplete, nil
}

// SweepIncomplete removes every object of the backups that have no complete marker (the objects of a failed backup, design 10.2), except the labels in keep (a backup
// that is running now). It returns the labels it removed.
func SweepIncomplete(ctx context.Context, s Store, l Lineage, keep map[string]bool) ([]string, error) {
	_, inc, err := ListBackups(ctx, s, l)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, label := range inc {
		if keep[label] {
			continue
		}
		if _, err := DeletePrefix(ctx, s, strings.TrimSuffix(BackupPrefix(l, label), "/")); err != nil {
			return gone, err
		}
		gone = append(gone, label)
	}
	return gone, nil
}

// SweepIncompleteBefore is SweepIncomplete for the leftovers of a failure that nobody is writing to any more: a backup that has no complete marker is removed only when its
// newest object was written before cutoff, so that a backup that is still being written (a job that the task lost sight of, a slow one) is never swept under the hand of its
// writer. It returns the labels it removed and the labels it left because they were too young.
func SweepIncompleteBefore(ctx context.Context, s Store, l Lineage, keep map[string]bool, cutoff time.Time) (removed, young []string, err error) {
	_, inc, err := ListBackups(ctx, s, l)
	if err != nil {
		return nil, nil, err
	}
	for _, label := range inc {
		if keep[label] {
			continue
		}
		prefix := strings.TrimSuffix(BackupPrefix(l, label), "/")
		objs, err := s.List(ctx, prefix)
		if err != nil {
			return removed, young, err
		}
		newest := time.Time{}
		for _, o := range objs {
			if o.Modified.After(newest) {
				newest = o.Modified
			}
		}
		if newest.After(cutoff) {
			young = append(young, label)
			continue
		}
		if _, err := DeletePrefix(ctx, s, prefix); err != nil {
			return removed, young, err
		}
		removed = append(removed, label)
	}
	return removed, young, nil
}

// Lineages returns the lineages that have a backup directory or an archive in the repository.
func Lineages(ctx context.Context, s Store) ([]Lineage, error) {
	seen := map[Lineage]bool{}
	for _, top := range []string{ArchiveDir + "/", BackupDir + "/"} {
		names, err := s.Children(ctx, top)
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			if l, err := ParseLineageDir(strings.TrimSuffix(n, "/")); err == nil {
				seen[l] = true
			}
		}
	}
	out := make([]Lineage, 0, len(seen))
	for l := range seen {
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].GroupID != out[j].GroupID {
			return out[i].GroupID < out[j].GroupID
		}
		return out[i].SystemIdentifier < out[j].SystemIdentifier
	})
	return out, nil
}

// CatalogObject is a small JSON object beside a backup, a restore point or a new timeline: what a restore into an empty cluster reads and what the rebuild of the
// catalogue fills the system database from (design 8.1). Payload is the record (a BackupRecord for kind "backup").
type CatalogObject struct {
	Format  int             `json:"format"`
	Kind    string          `json:"kind"`
	Name    string          `json:"name"`
	Time    time.Time       `json:"time"`
	Payload json.RawMessage `json:"payload"`
}

// WriteCatalog writes one catalogue object and returns its key.
func WriteCatalog(ctx context.Context, s Store, t time.Time, kind, name string, payload any) (string, error) {
	p, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(CatalogObject{Format: FormatVersion, Kind: kind, Name: name, Time: t.UTC(), Payload: p}, "", "  ")
	key := CatalogKey(t, kind, name)
	if _, err := s.Put(ctx, key, bytes.NewReader(b), PutOptions{}); err != nil {
		return "", err
	}
	return key, nil
}

// ReadCatalog returns the catalogue objects of the repository, oldest first.
func ReadCatalog(ctx context.Context, s Store) ([]CatalogObject, error) {
	objs, err := s.List(ctx, CatalogDir)
	if err != nil {
		return nil, err
	}
	var out []CatalogObject
	for _, o := range objs {
		rc, _, err := s.Get(ctx, o.Key)
		if err != nil {
			return nil, err
		}
		b, rerr := io.ReadAll(io.LimitReader(rc, 64<<20))
		_ = rc.Close()
		if rerr != nil {
			return nil, rerr
		}
		var c CatalogObject
		if err := json.Unmarshal(b, &c); err != nil {
			return nil, fmt.Errorf("catalogue object %s: %w", o.Key, err)
		}
		out = append(out, c)
	}
	return out, nil
}
