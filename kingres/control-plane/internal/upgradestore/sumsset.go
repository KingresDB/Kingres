// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradestore

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
)

// The checksums of a release are one signed file up to 0.4.1 (kingres-SHA256SUMS and its note) and, from 0.5.0, several: a signed note holds at most 32 lines of text, so
// release.sh signs kingres-SHA256SUMS-pgNN-deb, -pgNN-rpm, -pgNN-image and -manifest, each with its own note. A release page of 0.5.0 also carries the legacy single file
// of its major for the nodes of 0.4.x; a program of this version uses the parts when there are any, and the single file only when it is all there is.
const (
	// SumsBase is the name of the legacy single sums file and the prefix of the parts.
	SumsBase = "kingres-SHA256SUMS"
	// MaxSumsParts is the most parts of one release that are read.
	MaxSumsParts = 16
)

// IsSumsName reports whether name is a sums file of a release: the single file or a part (kingres-SHA256SUMS-<part>), not a note.
func IsSumsName(name string) bool {
	if name == SumsBase {
		return true
	}
	rest, ok := strings.CutPrefix(name, SumsBase+"-")
	return ok && sumsPart.MatchString(rest) && ValidName(name)
}

// sumsPart is the set of part names that release.sh writes (packaging/release/release.sh, sums_part_of). Any other asset that starts with
// kingres-SHA256SUMS- is not a sums file: an uploader who cannot sign cannot make a release unreadable by adding one. A release that adds a new kind of
// part must add it here first, in a release before it is used.
var sumsPart = regexp.MustCompile(`^(pg[0-9]{2}-(deb|rpm|image)|manifest)$`)

// IsNoteName reports whether name is the note of a sums file.
func IsNoteName(name string) bool {
	s, ok := strings.CutSuffix(name, ".note")
	return ok && IsSumsName(s)
}

// NoteOf is the name of the note of a sums file.
func NoteOf(sums string) string { return sums + ".note" }

// Signed is a sums file with its signed note.
type Signed struct {
	Name string
	Sums []byte
	Note []byte
}

// SelectSums says which sums files a release uses, from the names that it has (sorted): its parts when it has any, else the single legacy file, else none. A sums file without
// its note, or a note without its sums, is an error that names it: a release is not read from half of its signed files.
func SelectSums(names []string) ([]string, error) {
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	var parts []string
	for _, n := range names {
		if IsSumsName(n) && n != SumsBase {
			parts = append(parts, n)
		}
	}
	use := parts
	if len(use) == 0 && have[SumsBase] {
		use = []string{SumsBase}
	}
	for _, n := range names {
		if IsNoteName(n) && !have[strings.TrimSuffix(n, ".note")] {
			return nil, fmt.Errorf("%s has no sums file", n)
		}
	}
	if len(use) > MaxSumsParts {
		return nil, fmt.Errorf("the release has %d sums parts, at most %d are read", len(use), MaxSumsParts)
	}
	for _, n := range use {
		if !have[NoteOf(n)] {
			return nil, fmt.Errorf("%s has no note (%s)", n, NoteOf(n))
		}
	}
	sort.Strings(use)
	return use, nil
}

// SumsSet is the verified checksums of a release: every part verified with a trusted key, the names of the files unique across the parts, and their entries together.
type SumsSet struct {
	Parts   []Signed
	Entries []Entry
	Signers []string
}

// VerifySet verifies every part (the note signed by a trusted key, its text exactly the sums, the sums well formed) and joins the entries. A file name that two parts list is
// refused, even with the same hash: every file is in exactly one part. A set with no part is an error.
func VerifySet(parts []Signed, keys []Key) (SumsSet, error) {
	var set SumsSet
	if len(parts) == 0 {
		return set, errors.New("the release has no signed sums")
	}
	owner := map[string]string{}
	signers := map[string]bool{}
	for _, p := range parts {
		by, err := VerifyNote(p.Sums, p.Note, keys)
		if err != nil {
			return SumsSet{}, fmt.Errorf("%s does not verify: %w", p.Name, err)
		}
		es, err := ParseSums(p.Sums)
		if err != nil {
			return SumsSet{}, fmt.Errorf("%s: %w", p.Name, err)
		}
		for _, e := range es {
			if o, dup := owner[e.Name]; dup {
				return SumsSet{}, fmt.Errorf("%s is listed in both %s and %s: every file is in exactly one part", e.Name, o, p.Name)
			}
			owner[e.Name] = p.Name
		}
		set.Entries = append(set.Entries, es...)
		for _, s := range by {
			signers[s] = true
		}
	}
	set.Parts = parts
	for s := range signers {
		set.Signers = append(set.Signers, s)
	}
	sort.Strings(set.Signers)
	return set, nil
}

// PartsFor returns the parts that list the names, without repeats, in the order of the names. A name that no part lists is an error. The helper of a server takes these parts
// and no others.
func (s SumsSet) PartsFor(names ...string) ([]Signed, error) {
	var out []Signed
	seen := map[string]bool{}
	for _, n := range names {
		found := false
		for _, p := range s.Parts {
			es, err := ParseSums(p.Sums)
			if err != nil {
				return nil, err
			}
			if _, ok := Find(es, n); ok {
				found = true
				if !seen[p.Name] {
					seen[p.Name] = true
					out = append(out, p)
				}
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%s is not in the signed sums", n)
		}
	}
	return out, nil
}

// ReadSigned reads the sums files of a release from the store, as SelectSums chooses them.
func (st *Store) ReadSigned(version string, major int) ([]Signed, error) {
	names, err := st.List(version, major)
	if err != nil {
		return nil, err
	}
	use, err := SelectSums(names)
	if err != nil {
		return nil, err
	}
	if len(use) == 0 {
		return nil, errors.New("the release has no sums file in the store")
	}
	var out []Signed
	for _, n := range use {
		s := Signed{Name: n}
		for i, name := range []string{n, NoteOf(n)} {
			f, err := st.Open(version, major, name)
			if err != nil {
				return nil, err
			}
			b, err := io.ReadAll(io.LimitReader(f, MaxSums+1))
			_ = f.Close()
			if err != nil {
				return nil, err
			}
			if len(b) > MaxSums {
				return nil, fmt.Errorf("%s is larger than %d bytes", name, MaxSums)
			}
			if i == 0 {
				s.Sums = b
			} else {
				s.Note = b
			}
		}
		out = append(out, s)
	}
	return out, nil
}
