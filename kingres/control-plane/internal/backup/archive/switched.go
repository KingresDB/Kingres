// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// A server that leaves a timeline behind still holds the last segment of it under its full name, and it archives it: the walreceiver of a standby with archive_mode
// always marks that segment to be archived when it reaches the end of the timeline, and a primary that was killed keeps what it had written after the point where the new
// timeline starts. What such copies hold after the switch point is not the same from server to server (records that no other server received, or what the file held before it
// was used again), while the archive takes one object for one name. So the archiver of every server but the first stayed on that segment for ever.

// CoveredUpToSwitch reports whether the archive holds all that a timeline history takes from the segment at path: this server has left the timeline of the segment,
// the timeline was left inside this very segment, and the object of the same name equals the file up to the switch point. Then the differing rest belongs to no
// recorded timeline and the file need not be kept.
//
// The switch point is the latest one that any history file, in the archive or beside the segment, records for that timeline, and at least one history in the archive
// has to record it. A segment that a history takes to its end or beyond is not covered: it must be equal whole. Nothing is written or removed here.
//
// That this server has left the timeline takes two things from its own pg_wal, the directory of the segment. A history file there records the switch: a primary that
// is still on the timeline has none (it fetches no history, and a server that was promoted never returns to an earlier timeline), while the archive may well hold the
// history of a promotion that was rejected. And a segment of a later timeline, at this position or after it, lies there: a standby fetches the history of its upstream
// also when it does not follow that timeline, but it receives no WAL of it. PostgreSQL never removes a history file from pg_wal, and a server that has followed
// keeps writing segments of its new timeline; until the first one is there the archiver is refused and tries again.
func (a Archive) CoveredUpToSwitch(ctx context.Context, path, name, tmpDir string) (switchLSN uint64, covered bool, err error) {
	w, err := repo.ParseWALName(name)
	if err != nil || w.Kind != repo.WALSegment {
		return 0, false, nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0, false, err
	}
	seg := uint64(fi.Size())
	if seg < 1<<20 || seg > maxSegmentBytes || seg&(seg-1) != 0 {
		return 0, false, nil
	}
	start := (uint64(w.LogID)*(0x100000000/seg) + uint64(w.SegID)) * seg
	tmp, err := os.MkdirTemp(tmpDir, ".kingres-covered-*")
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	latest, archived, here := uint64(0), false, false
	consider := func(p string, inArchive bool) error {
		b, err := os.ReadFile(p) //nolint:gosec // a history file of the archive or of pg_wal
		if err != nil {
			return err
		}
		lsn, ok, err := switchPoint(b, w.Timeline)
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		if ok {
			latest, archived, here = max(latest, lsn), archived || inArchive, here || !inArchive
		}
		return nil
	}
	dirs, err := a.Store.Children(ctx, repo.ArchivePrefix(a.Lineage))
	if err != nil {
		return 0, false, err
	}
	for _, d := range dirs {
		tli, perr := strconv.ParseUint(strings.TrimSuffix(d, "/"), 16, 32)
		if perr != nil || uint32(tli) <= w.Timeline {
			continue
		}
		h := fmt.Sprintf("%08X.history", tli)
		dest := filepath.Join(tmp, h)
		if err := a.Fetch(ctx, h, dest); errors.Is(err, repo.ErrNotExist) {
			continue
		} else if err != nil {
			return 0, false, fmt.Errorf("reading %s of the archive: %w", h, err)
		}
		if err := consider(dest, true); err != nil {
			return 0, false, err
		}
	}
	local, err := filepath.Glob(filepath.Join(filepath.Dir(path), "????????.history"))
	if err != nil {
		return 0, false, err
	}
	for _, p := range local {
		if err := consider(p, false); err != nil {
			return 0, false, err
		}
	}
	if !archived || !here || latest <= start || latest >= start+seg {
		return 0, false, nil
	}
	if later, err := holdsLaterTimeline(filepath.Dir(path), w); err != nil || !later {
		return 0, false, err
	}
	dest := filepath.Join(tmp, name)
	if err := a.Fetch(ctx, name, dest); err != nil {
		return 0, false, fmt.Errorf("reading %s of the archive: %w", name, err)
	}
	same, err := samePrefix(path, dest, int64(latest-start), int64(seg))
	if err != nil || !same {
		return 0, false, err
	}
	return latest, true, nil
}

// holdsLaterTimeline reports whether dir holds a segment of a later timeline than w at the position of w or after it.
func holdsLaterTimeline(dir string, w repo.WALName) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		o, err := repo.ParseWALName(e.Name())
		if err != nil || o.Kind != repo.WALSegment || o.Timeline <= w.Timeline {
			continue
		}
		if o.LogID > w.LogID || (o.LogID == w.LogID && o.SegID >= w.SegID) {
			return true, nil
		}
	}
	return false, nil
}

// switchPoint reads the point at which a timeline history (the lines "parent timeline, switch point, reason") leaves the timeline tli.
func switchPoint(history []byte, tli uint32) (lsn uint64, ok bool, err error) {
	for _, line := range strings.Split(string(history), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasPrefix(f[0], "#") {
			continue
		}
		parent, perr := strconv.ParseUint(f[0], 10, 32)
		if perr != nil {
			return 0, false, fmt.Errorf("a line of the history cannot be read: %q", line)
		}
		if uint32(parent) != tli {
			continue
		}
		l, perr := repo.ParseLSN(f[1])
		if perr != nil {
			return 0, false, perr
		}
		lsn, ok = max(lsn, l), true
	}
	return lsn, ok, nil
}

// samePrefix reports whether the first n bytes of the two files are equal; the second must hold exactly size bytes.
func samePrefix(a, b string, n, size int64) (bool, error) {
	fa, err := os.Open(a) //nolint:gosec // the segment PostgreSQL asks to archive
	if err != nil {
		return false, err
	}
	defer fa.Close()
	fb, err := os.Open(b) //nolint:gosec // the copy of the object of the archive
	if err != nil {
		return false, err
	}
	defer fb.Close()
	if fi, err := fb.Stat(); err != nil || fi.Size() != size {
		return false, err
	}
	ba, bb := make([]byte, 64<<10), make([]byte, 64<<10)
	for n > 0 {
		k := int(min(n, int64(len(ba))))
		if _, err := io.ReadFull(fa, ba[:k]); err != nil {
			return false, err
		}
		if _, err := io.ReadFull(fb, bb[:k]); err != nil {
			return false, err
		}
		if !bytes.Equal(ba[:k], bb[:k]) {
			return false, nil
		}
		n -= int64(k)
	}
	return true, nil
}
