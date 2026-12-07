// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package repo

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// TimelineState is what the archive of a lineage holds on one timeline.
type TimelineState struct {
	Timeline uint32
	// First and Last are the names of the first and the last segment; Count is how many segments there are.
	First string
	Last  string
	Count int
	// Gaps are the names of the segments missing between First and Last.
	Gaps []string
}

// segNo returns the number of a segment counted from the start of the WAL.
func segNo(w WALName, segSize uint64) uint64 {
	return uint64(w.LogID)*(0x100000000/segSize) + uint64(w.SegID)
}

func segNameOf(tli uint32, no uint64, segSize uint64) string {
	per := uint64(0x100000000) / segSize
	return fmt.Sprintf("%08X%08X%08X", tli, uint32(no/per), uint32(no%per))
}

// InspectArchive reads the archive of a lineage and reports, for every timeline, the first and the last segment, how many there are and which are missing between
// them. A timeline begins in the middle of the numbering (at the segment where it branched), so a gap is looked for only between the first and the last it holds.
func InspectArchive(ctx context.Context, s Store, l Lineage, segSize uint64) ([]TimelineState, error) {
	if segSize == 0 || segSize&(segSize-1) != 0 {
		return nil, fmt.Errorf("the segment size %d is not a power of two", segSize)
	}
	objs, err := s.List(ctx, ArchivePrefix(l))
	if err != nil {
		return nil, err
	}
	byTL := map[uint32]map[uint64]bool{}
	for _, o := range objs {
		name := o.Key[strings.LastIndex(o.Key, "/")+1:]
		name = strings.TrimSuffix(name, ".gz")
		w, err := ParseWALName(name)
		if err != nil || w.Kind != WALSegment {
			continue
		}
		if byTL[w.Timeline] == nil {
			byTL[w.Timeline] = map[uint64]bool{}
		}
		byTL[w.Timeline][segNo(w, segSize)] = true
	}
	var out []TimelineState
	for tli, set := range byTL {
		nos := make([]uint64, 0, len(set))
		for n := range set {
			nos = append(nos, n)
		}
		sort.Slice(nos, func(i, j int) bool { return nos[i] < nos[j] })
		ts := TimelineState{Timeline: tli, First: segNameOf(tli, nos[0], segSize), Last: segNameOf(tli, nos[len(nos)-1], segSize), Count: len(nos)}
		for n := nos[0]; n <= nos[len(nos)-1]; n++ {
			if !set[n] {
				ts.Gaps = append(ts.Gaps, segNameOf(tli, n, segSize))
			}
		}
		out = append(out, ts)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Timeline < out[j].Timeline })
	return out, nil
}

// RequiredSegments returns the names of the WAL segments that the WAL ranges of a manifest need, in order: every segment from the one that holds the start LSN to the one
// that holds the last byte before the end LSN, on the timeline of each range.
func RequiredSegments(ranges []WALRange, segSize uint64) ([]string, error) {
	if segSize == 0 || segSize&(segSize-1) != 0 {
		return nil, fmt.Errorf("the segment size %d is not a power of two", segSize)
	}
	var out []string
	for _, r := range ranges {
		start, err := ParseLSN(r.StartLSN)
		if err != nil {
			return nil, err
		}
		end, err := ParseLSN(r.EndLSN)
		if err != nil {
			return nil, err
		}
		if end < start {
			return nil, fmt.Errorf("the WAL range %s to %s ends before it starts", r.StartLSN, r.EndLSN)
		}
		last := end
		if end > start {
			last = end - 1
		}
		per := uint64(0x100000000) / segSize
		for n := start / segSize; n <= last/segSize; n++ {
			out = append(out, fmt.Sprintf("%08X%08X%08X", r.Timeline, uint32(n/per), uint32(n%per)))
		}
	}
	return out, nil
}

// HasWAL reports whether the archive of the lineage holds the WAL file name under any suffix.
func HasWAL(ctx context.Context, s Store, l Lineage, name string) (bool, error) {
	w, err := ParseWALName(name)
	if err != nil {
		return false, err
	}
	for _, ext := range WALSuffixes {
		_, err := s.Stat(ctx, ArchiveKey(l, w, ext))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

// WALSuffixes are the suffixes under which a WAL file may be stored: the setting of the compression can change between two pushes of the same file.
var WALSuffixes = []string{"", ".gz"}
