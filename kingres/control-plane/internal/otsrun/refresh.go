// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package otsrun

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// DefaultDepth is how many blocks below the best block of the sources a new
// checkpoint is taken: deep enough that no source can still show another block
// there (a reorganisation of 144 blocks, a day, has never happened).
const DefaultDepth = 144

// Record is what a refresh saves as its evidence: when, which sources, what
// each one said for every height of the table, and the rows that were added.
type Record struct {
	At      string              `json:"at"`
	Tool    string              `json:"tool"`
	Sources []string            `json:"sources"`
	Tips    map[string]uint64   `json:"tips"` // source -> best height at that time
	Depth   uint64              `json:"depth"`
	Added   []uint64            `json:"added_heights"`
	Heights map[string][]Answer `json:"answers"`
}

// Fields returns the height, the time field and the bits field of a header.
func Fields(raw []byte) (time int64, bits uint32) {
	return int64(binary.LittleEndian.Uint32(raw[68:72])), binary.LittleEndian.Uint32(raw[72:76])
}

// Refresh cross-checks every row of the table against the sources (a row that
// a source contradicts is an error: the table is never silently changed) and
// adds the header at newest-depth, plus the heights in extra. Nothing is
// written: the caller gets the new table and the record.
func Refresh(ctx context.Context, table string, sources []Source, depth uint64, extra []uint64, now time.Time) (string, []Header, Record, error) {
	rec := Record{At: now.UTC().Format("2006-01-02T15:04:05Z"), Tool: "kingres-ots-run", Tips: map[string]uint64{}, Depth: depth, Heights: map[string][]Answer{}}
	if len(sources) < MinAgree {
		return "", nil, rec, fmt.Errorf("at least %d sources are needed", MinAgree)
	}
	if _, err := distinct(sources); err != nil {
		return "", nil, rec, err
	}
	old, err := ParseTable(table)
	if err != nil {
		return "", nil, rec, err
	}
	for _, s := range sources {
		rec.Sources = append(rec.Sources, s.Base)
	}
	// the tip: every source that answers; the lowest is used, and two must answer
	var tip uint64
	n := 0
	for _, s := range sources {
		t, err := s.Tip(ctx)
		if err != nil {
			continue
		}
		rec.Tips[s.Base] = t
		if n == 0 || t < tip {
			tip = t
		}
		n++
	}
	if n < MinAgree {
		return "", nil, rec, errors.New("fewer than two sources told the best height")
	}
	if tip <= depth {
		return "", nil, rec, errors.New("the best height is not above the depth")
	}
	want := map[uint64]bool{}
	for _, h := range old {
		want[h.Height] = true
	}
	var added []uint64
	for _, h := range append([]uint64{tip - depth}, extra...) {
		if !want[h] {
			want[h] = true
			added = append(added, h)
		}
	}
	got := map[uint64]Header{}
	for _, h := range old {
		got[h.Height] = h
	}
	for h := range want {
		x, ans, err := Cross(ctx, sources, h)
		rec.Heights[fmt.Sprint(h)] = ans
		if err != nil {
			return "", nil, rec, err
		}
		if o, ok := got[h]; ok && (o.ID != x.ID || !bytesEqual(o.Raw, x.Raw)) {
			return "", nil, rec, fmt.Errorf("the table row at %d is not what the sources say: table %s, sources %s", h, o.ID, x.ID)
		}
		got[h] = x
	}
	rec.Added = added
	var all []Header
	for _, h := range got {
		all = append(all, h)
	}
	out := FormatTable(all)
	hs, err := ParseTable(out)
	return out, hs, rec, err
}

var checkpointsRE = regexp.MustCompile(`(?s)var checkpoints = \[\]checkpoint\{\n.*?\n\}\n`)

// UpdateCheckpoints returns the source of package ots (claims.go) with the
// table "var checkpoints" written from hs: one row per header, with its time
// field and its bits field.
func UpdateCheckpoints(src string, hs []Header) (string, error) {
	if !checkpointsRE.MatchString(src) {
		return "", errors.New("the table of checkpoints was not found in the source")
	}
	var b strings.Builder
	b.WriteString("var checkpoints = []checkpoint{\n")
	for _, h := range hs {
		t, bits := Fields(h.Raw)
		fmt.Fprintf(&b, "\t{%d, %d, 0x%08x},\n", h.Height, t, bits)
	}
	b.WriteString("}\n")
	return checkpointsRE.ReplaceAllLiteralString(src, b.String()), nil
}

// WriteRecord saves the record of a refresh as indented JSON.
func WriteRecord(path string, r Record) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
