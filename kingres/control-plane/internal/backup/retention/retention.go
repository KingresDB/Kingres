// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package retention decides which backups and which WAL a repository keeps (design 11.3, R11). PostgreSQL does not know which backups are still the basis of a later
// incremental one (P6), so the plan is computed from the records of the repository: a chain (a full backup and every incremental backup that descends from it) is kept
// or expired as a whole, a protected backup keeps its whole chain, the newest full backup is never expired, and the WAL that a kept backup needs is never planned for
// deletion. The plan is a pure function; Verify proves it against the listing before anything is deleted.
package retention

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
)

// Plan is what an expiry keeps and removes.
type Plan struct {
	// Keep and Expire are backup labels. Expire is ordered newest first inside a chain, so that a deletion in this order never leaves an incremental without its parent.
	Keep   []string
	Expire []string
	// Reasons says why a chain is kept, by the label of its full backup.
	Reasons map[string]string
	// WALFrom is, for each timeline, the first segment number (see repo.SegmentNumber) that is kept; every segment of that timeline below it may be deleted.
	// A timeline that is not in the map and is lower than every kept backup's timeline is deleted whole (its history file stays); one that is higher is kept whole.
	WALFrom map[uint32]uint64
	// WALBelowTimeline is the lowest timeline that is kept: every segment of a lower timeline may be deleted.
	WALBelowTimeline uint32
	SegmentSize      uint64
}

// Input is what Compute reads.
type Input struct {
	Backups []repo.BackupRecord
	Policy  settings.RetentionPolicy
	Now     time.Time
	// Protect holds labels that must stay with their whole chain: the parent of a backup that is running, the newest verified backup, a backup that a restore reads.
	Protect map[string]bool
}

func labelTime(label string) (time.Time, bool) {
	if len(label) < 16 {
		return time.Time{}, false
	}
	t, err := time.Parse("20060102T150405Z", label[:16])
	return t, err == nil
}

// Compute plans the expiry. A backup whose chain is broken (its parent is not in the list) is kept and reported: deleting what cannot be understood is never the
// default.
func Compute(in Input) (Plan, error) {
	if err := in.Policy.Validate(); err != nil {
		return Plan{}, err
	}
	byLabel := map[string]repo.BackupRecord{}
	for _, b := range in.Backups {
		byLabel[b.Label] = b
	}
	rootOf := func(label string) (string, bool) {
		for i := 0; i < len(byLabel)+1; i++ {
			b, ok := byLabel[label]
			if !ok {
				return "", false
			}
			if b.ParentLabel == "" {
				return label, true
			}
			label = b.ParentLabel
		}
		return "", false
	}
	chains := map[string][]repo.BackupRecord{}
	var orphans []repo.BackupRecord
	for _, b := range in.Backups {
		root, ok := rootOf(b.Label)
		if !ok {
			orphans = append(orphans, b)
			continue
		}
		chains[root] = append(chains[root], b)
	}
	roots := make([]string, 0, len(chains))
	for r := range chains {
		roots = append(roots, r)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(roots)))

	p := Plan{Reasons: map[string]string{}, WALFrom: map[uint32]uint64{}}
	var kept []repo.BackupRecord
	for i, root := range roots {
		why := ""
		age := time.Duration(-1)
		if t, ok := labelTime(root); ok {
			age = in.Now.Sub(t)
		}
		protected := false
		for _, b := range chains[root] {
			if in.Protect[b.Label] {
				protected = true
			}
		}
		switch {
		case i == 0:
			why = "the newest full backup is never expired"
		case protected:
			why = "a protected backup is in the chain"
		case i < in.Policy.FullCount:
			why = fmt.Sprintf("one of the newest %d full backups", in.Policy.FullCount)
		case age < 0 || age < time.Duration(in.Policy.FullDays)*24*time.Hour:
			why = fmt.Sprintf("younger than %d days", in.Policy.FullDays)
		}
		ch := chains[root]
		sort.Slice(ch, func(a, b int) bool { return ch[a].Label > ch[b].Label }) // newest first
		for _, b := range ch {
			if why != "" {
				p.Keep = append(p.Keep, b.Label)
				kept = append(kept, b)
			} else {
				p.Expire = append(p.Expire, b.Label)
			}
		}
		if why != "" {
			p.Reasons[root] = why
		}
	}
	for _, b := range orphans {
		p.Keep = append(p.Keep, b.Label)
		kept = append(kept, b)
		p.Reasons[b.Label] = "its parent is not in the repository: kept, never deleted by guess"
	}
	sort.Strings(p.Keep)
	if len(kept) == 0 {
		return p, nil
	}
	// the WAL: from the first segment that any kept backup needs
	first := map[uint32]uint64{}
	lowest := uint32(0)
	for _, b := range kept {
		if b.WALSegmentSize <= 0 {
			return Plan{}, fmt.Errorf("backup %s has no WAL segment size: its WAL cannot be planned", b.Label)
		}
		if p.SegmentSize == 0 {
			p.SegmentSize = uint64(b.WALSegmentSize)
		}
		for _, r := range b.WALRanges {
			s, err := repo.ParseLSN(r.StartLSN)
			if err != nil {
				return Plan{}, err
			}
			n := s / uint64(b.WALSegmentSize)
			if cur, ok := first[r.Timeline]; !ok || n < cur {
				first[r.Timeline] = n
			}
			if lowest == 0 || r.Timeline < lowest {
				lowest = r.Timeline
			}
		}
	}
	p.WALFrom = first
	p.WALBelowTimeline = lowest
	return p, nil
}

// Verify proves a plan against the repository's listing of WAL before anything is deleted (R11): every segment that a kept backup needs must survive the deletion
// that WALDeletable describes. names are the WAL file names in the archive (without suffix).
func (p Plan) Verify(kept []repo.BackupRecord, names []string) error {
	for _, b := range kept {
		need, err := repo.RequiredSegments(b.WALRanges, uint64(b.WALSegmentSize))
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for _, n := range names {
			have[n] = true
		}
		for _, n := range need {
			if have[n] && p.WALDeletable(n) {
				return fmt.Errorf("the plan would delete WAL segment %s that kept backup %s needs", n, b.Label)
			}
		}
	}
	return nil
}

// WALDeletable says whether the archive file with this name may be deleted under the plan. A history file is never deleted; neither is anything when no backup is kept.
func (p Plan) WALDeletable(name string) bool {
	name = strings.TrimSuffix(name, ".gz")
	w, err := repo.ParseWALName(name)
	if err != nil || w.Kind == repo.WALHistory || p.SegmentSize == 0 {
		return false
	}
	if w.Timeline < p.WALBelowTimeline {
		return true
	}
	from, ok := p.WALFrom[w.Timeline]
	if !ok {
		return false
	}
	return repo.SegmentNumber(w, p.SegmentSize) < from
}
