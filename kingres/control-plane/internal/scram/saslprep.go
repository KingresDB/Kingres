// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package scram

import (
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// saslprep is SASLprep (RFC 4013, the stringprep profile of RFC 3454) as PostgreSQL applies it, step for step as in pg_saslprep (src/common/saslprep.c):
//
//  1. an ASCII password is used as it is; a password that is not valid UTF-8 is used as it is;
//  2. map: a code point of table C.1.2 (non-ASCII spaces) becomes U+0020, otherwise one of table B.1 is removed (the spaces are tried first, so U+200B is a
//     space); an empty result is prohibited;
//  3. normalise the mapped characters with NFKC;
//  4. prohibit: the mapped characters (before the normalisation, as PostgreSQL does) are checked against the prohibited tables (C.1.2, C.2.1 to C.9) and
//     table A.1 (code points unassigned in Unicode 3.2);
//  5. bidi: the mapped characters are checked against the rule of RFC 3454 section 6 (D.1 and D.2).
//
// A prohibited password is used as it is, as PostgreSQL does. The tables are PostgreSQL's own (saslprep_tables.go, generated from src/common/saslprep.c).
// One gap remains: the NFKC tables here are those of golang.org/x/text, a newer Unicode version than the one of the PostgreSQL release, so a code point added
// after the older version can fold differently.
func saslprep(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii || !utf8.ValidString(s) {
		return s
	}
	var mapped []rune
	for _, r := range s {
		switch {
		case inRanges(spaceRanges, r):
			mapped = append(mapped, ' ')
		case inRanges(mappedToNothingRanges, r):
		default:
			mapped = append(mapped, r)
		}
	}
	if len(mapped) == 0 {
		return s
	}
	out := norm.NFKC.String(string(mapped))
	for _, r := range mapped {
		if inRanges(prohibitedRanges, r) || inRanges(unassignedRanges, r) {
			return s
		}
	}
	hasRandAL := false
	for _, r := range mapped {
		if inRanges(randALCatRanges, r) {
			hasRandAL = true
			break
		}
	}
	if hasRandAL {
		for _, r := range mapped {
			if inRanges(lCatRanges, r) {
				return s
			}
		}
		if !inRanges(randALCatRanges, mapped[0]) || !inRanges(randALCatRanges, mapped[len(mapped)-1]) {
			return s
		}
	}
	if out == "" {
		return s
	}
	return strings.Clone(out)
}

// inRanges reports whether r is in one of the sorted inclusive ranges.
func inRanges(table [][2]rune, r rune) bool {
	i := sort.Search(len(table), func(i int) bool { return table[i][1] >= r })
	return i < len(table) && table[i][0] <= r
}

// SASLprep returns the password in the form that SCRAM uses (see saslprep). libpq applies it before it derives the key; the client of pgx does not, so the
// console passes the folded form as the password of its connection: a role with a compatibility character in its password could not sign in otherwise.
func SASLprep(password string) string { return saslprep(password) }
