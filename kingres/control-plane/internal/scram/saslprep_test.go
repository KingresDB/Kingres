// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package scram

import "testing"

// SASLprep as PostgreSQL applies it (security review of increment 11, F3): the compatibility characters are folded by NFKC, not only composed.
func TestSaslprep(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"ascii is untouched", "pa55 word#", "pa55 word#"},
		{"accented letter, composed", "caf\u00e9-pass", "caf\u00e9-pass"},
		{"accented letter, decomposed becomes composed", "cafe\u0301-pass", "caf\u00e9-pass"},
		{"ligature fi (U+FB01) is folded", "\ufb01sh-pass", "fish-pass"},
		{"full-width digits are folded", "pw\uff11\uff12\uff13\uff14", "pw1234"},
		{"non-ASCII space becomes a space", "a\u00a0b", "a b"},
		{"soft hyphen is removed", "pa\u00adss\u00e9", "pass\u00e9"},
		{"a control character: the raw string is used", "ab\u0085c\u00e9", "ab\u0085c\u00e9"},
		{"a private use character: the raw string is used", "ab\ue000\u00e9", "ab\ue000\u00e9"},
		{"invalid UTF-8: the raw string is used", "ab\xff\xfe", "ab\xff\xfe"},
		{"RandAL mixed with L: the raw string is used", "\u05d0abc", "\u05d0abc"},
		{"U+200B is a space, not removed (the spaces are mapped first)", rs('a', 0x200b, 'b', 0xe9), rs('a', ' ', 'b', 0xe9)},
		{"an emoji is unassigned in Unicode 3.2: the raw string is used", rs(0x1F600, 0xfb01, 's', 'h'), rs(0x1F600, 0xfb01, 's', 'h')},
		{"a character that NFKC would fold away is prohibited before it: the raw string is used", rs('e', 0x340, 'x', 0xe9), rs('e', 0x340, 'x', 0xe9)},
		{"an empty result after the mapping: the raw string is used", rs(0xad, 0x200d, 0xfeff), rs(0xad, 0x200d, 0xfeff)},
		{"RandAL alone is fine", "\u05d0\u05d1", "\u05d0\u05d1"},
	}
	for _, c := range cases {
		if got := saslprep(c.in); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A verifier made for the folded form checks the typed original, as PostgreSQL's does (the console signs a role in with the password it was given).
func TestVerifierOfCompatibilityCharacters(t *testing.T) {
	salt := []byte("0123456789abcdef")
	for _, c := range []struct{ typed, equivalent string }{
		{"\ufb01sh-pass", "fish-pass"},
		{"pw\uff11\uff12\uff13\uff14", "pw1234"},
		{"cafe\u0301-pass", "caf\u00e9-pass"},
	} {
		v, err := VerifierWithSalt(c.typed, salt, Iterations)
		if err != nil {
			t.Fatal(err)
		}
		p, err := Parse(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, pw := range []string{c.typed, c.equivalent} {
			k, err := p.ClientKey(pw)
			if err != nil || string(Stored(k)) != string(p.StoredKey) {
				t.Errorf("%q does not match the verifier made from %q", pw, c.typed)
			}
		}
	}
}

// rs makes a string of code points (the invisible ones stay readable in the table above).
func rs(r ...rune) string { return string(r) }
