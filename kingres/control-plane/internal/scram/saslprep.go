// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package scram

import (
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/bidi"
	"golang.org/x/text/unicode/norm"
)

// saslprep is SASLprep (RFC 4013, the stringprep profile of RFC 3454) as PostgreSQL applies it (src/common/saslprep.c): an ASCII password is used as it is;
// otherwise the characters of table B.1 are removed, the non-ASCII spaces become U+0020, the result is normalised with NFKC, and it is checked against the
// prohibited tables (C.1.2, C.2.1, C.2.2, C.3 to C.9) and the bidirectional rule of section 6. A password that is not valid UTF-8, or whose result is
// prohibited, is used as it is, as PostgreSQL does.
//
// The earlier code used the PRECIS OpaqueString profile, which normalises with NFC: a compatibility character (the ligature U+FB01, full-width digits) gave
// another key than PostgreSQL's, and the console refused the right password of such a role. Not covered: table A.1 (code points unassigned in Unicode 3.2),
// which PostgreSQL also prohibits.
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
	var sb strings.Builder
	for _, r := range s {
		switch {
		case mappedToNothing(r):
		case isNonASCIISpace(r):
			sb.WriteByte(' ')
		default:
			sb.WriteRune(r)
		}
	}
	out := norm.NFKC.String(sb.String())
	if out == "" {
		return s
	}
	hasRandAL, hasL := false, false
	var first, last rune
	for i, r := range out {
		if prohibited(r) {
			return s
		}
		c := bidiClass(r)
		if c == bidi.R || c == bidi.AL {
			hasRandAL = true
		}
		if c == bidi.L {
			hasL = true
		}
		if i == 0 {
			first = r
		}
		last = r
	}
	if hasRandAL {
		isRAL := func(r rune) bool { c := bidiClass(r); return c == bidi.R || c == bidi.AL }
		if hasL || !isRAL(first) || !isRAL(last) {
			return s
		}
	}
	return out
}

// mappedToNothing is table B.1.
func mappedToNothing(r rune) bool {
	switch r {
	case 0x00AD, 0x034F, 0x1806, 0x180B, 0x180C, 0x180D, 0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF:
		return true
	}
	return r >= 0xFE00 && r <= 0xFE0F
}

// isNonASCIISpace is table C.1.2.
func isNonASCIISpace(r rune) bool {
	switch r {
	case 0x00A0, 0x1680, 0x202F, 0x205F, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200B
}

// prohibited covers the tables C.2.1, C.2.2, C.3 (private use), C.4 (non-characters), C.5 (surrogates), C.6, C.7, C.8 and C.9 (tagging).
func prohibited(r rune) bool {
	switch {
	case r < 0x20 || r == 0x7F: // C.2.1
		return true
	case r >= 0x80 && r <= 0x9F: // C.2.2
		return true
	case r == 0x06DD || r == 0x070F || r == 0x180E || r == 0x200C || r == 0x200D || r == 0x2028 || r == 0x2029:
		return true
	case r >= 0x2060 && r <= 0x2063, r >= 0x206A && r <= 0x206F, r == 0xFEFF, r >= 0xFFF9 && r <= 0xFFFD, r >= 0x1D173 && r <= 0x1D17A:
		return true
	case r == 0x0340 || r == 0x0341 || r == 0x200E || r == 0x200F || (r >= 0x202A && r <= 0x202E): // C.8
		return true
	case r >= 0x2FF0 && r <= 0x2FFB: // C.7
		return true
	case r >= 0xE000 && r <= 0xF8FF, r >= 0xF0000 && r <= 0xFFFFD, r >= 0x100000 && r <= 0x10FFFD: // C.3
		return true
	case r >= 0xFDD0 && r <= 0xFDEF, r&0xFFFE == 0xFFFE: // C.4
		return true
	case r >= 0xD800 && r <= 0xDFFF: // C.5
		return true
	case r == 0xE0001 || (r >= 0xE0020 && r <= 0xE007F): // C.9
		return true
	}
	return false
}

func bidiClass(r rune) bidi.Class {
	p, _ := bidi.LookupRune(r)
	return p.Class()
}

// SASLprep returns the password in the form that SCRAM uses (see saslprep). libpq applies it before it derives the key; the client of pgx does not, so the
// console passes the folded form as the password of its connection: a role with a compatibility character in its password could not sign in otherwise.
func SASLprep(password string) string { return saslprep(password) }
