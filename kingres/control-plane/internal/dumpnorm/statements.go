// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package dumpnorm

import "strings"

// Statement is one statement of a normalised dump, described for a caller that wants the statements that are about one table (the structure of a live
// transfer, design section 27.12). Verb is the first words in lower case: "create table", "alter table", "create index", "create unique index", or the first
// word for anything else. Table is the unquoted "schema.name" that the statement is about (the table that is created or altered, or the table that an index is
// on), empty when the statement is about no table. Parent is the unquoted name of the table that a "CREATE TABLE ... PARTITION OF" statement attaches to.
type Statement struct {
	Text   string
	Verb   string
	Table  string
	Parent string
	// Name is the unquoted "schema.name" of the object that a "create sequence", "create type" or "create domain" statement makes (empty for the others). For an
	// "alter sequence ... owned by" statement Name is the sequence and Table is the table that owns it.
	Name string
}

// Statements cuts a dump into statements and says what each is about. Comments and backslash commands are dropped. It reads text only; it never changes it.
func Statements(src string) ([]Statement, error) {
	ss, err := split(src)
	if err != nil {
		return nil, err
	}
	var out []Statement
	for _, s := range ss {
		if s.meta != "" || len(s.words) == 0 {
			continue
		}
		out = append(out, describe(s))
	}
	return out, nil
}

func describe(s stmt) Statement {
	w := s.words
	st := Statement{Text: s.text, Verb: w[0].lower()}
	skip := func(i int, kws ...string) int {
		for i < len(w) && w[i].kind == kWord {
			ok := false
			for _, k := range kws {
				if w[i].lower() == k {
					ok = true
				}
			}
			if !ok {
				break
			}
			i++
		}
		return i
	}
	switch st.Verb {
	case "create":
		if len(w) < 3 {
			return st
		}
		switch w[1].lower() {
		case "table":
			st.Verb = "create table"
			i := skip(2, "if", "not", "exists")
			st.Table = qname(w[i:])
			head := w
			for k, t := range w {
				if t.kind == kPunct && t.text == "(" {
					head = w[:k]
					break
				}
			}
			if p := indexOfWord(head, "partition"); p > 0 && p+2 < len(head) && head[p+1].lower() == "of" {
				st.Parent = qname(head[p+2:])
			}
		case "sequence":
			st.Verb = "create sequence"
			st.Name = qname(w[skip(2, "if", "not", "exists"):])
		case "type":
			st.Verb = "create type"
			i := 2
			st.Name = qname(w[i:])
			if as := indexOfWord(w[i:], "as"); as >= 0 && i+as+1 < len(w) && w[i+as+1].lower() == "enum" {
				st.Verb = "create type enum"
			}
		case "domain":
			st.Verb = "create domain"
			st.Name = qname(w[2:])
		case "index", "unique":
			st.Verb = "create index"
			if w[1].lower() == "unique" {
				st.Verb = "create unique index"
			}
			if on := indexOfWord(w, "on"); on > 0 && on+1 < len(w) {
				i := skip(on+1, "only")
				st.Table = qname(w[i:])
			}
		}
	case "alter":
		if len(w) >= 3 && w[1].lower() == "sequence" {
			st.Verb = "alter sequence"
			i := skip(2, "if", "exists")
			st.Name = qname(w[i:])
			if ow := indexOfWord(w, "owned"); ow > 0 && ow+2 < len(w) && w[ow+1].lower() == "by" {
				st.Verb = "alter sequence owned by"
				if p := qnameParts(w[ow+2:]); len(p) >= 3 {
					st.Table = p[len(p)-3] + "." + p[len(p)-2]
				}
			}
		}
		if len(w) >= 3 && w[1].lower() == "table" {
			st.Verb = "alter table"
			i := skip(2, "if", "exists", "only")
			st.Table = qname(w[i:])
			// the action: the words after the name, for a caller that drops "owner to"
			parts := qnameParts(w[i:])
			j := i
			for k := 0; k < len(parts); k++ {
				j += 2
			}
			if j-1 < len(w) && j-1 >= i {
				j--
			}
			var act []string
			for ; j < len(w) && len(act) < 2; j++ {
				if w[j].kind == kWord {
					act = append(act, w[j].lower())
				}
			}
			if len(act) > 0 {
				st.Verb += " " + strings.Join(act, " ")
			}
		}
	}
	return st
}

// References returns the "schema.name" pairs that a statement names: every two-part (or longer, its first two parts) name among its words, and the name inside
// a string literal that is cast to regclass, which is how a default says which sequence it takes its value from. It is how a caller finds the sequences and the
// types that the tables of a transfer use (design section 27.16). Names of columns that look like a pair (a.b) are included too; a caller matches them against
// the names it knows, so an extra pair does no harm.
func References(text string) map[string]bool {
	out := map[string]bool{}
	ss, err := split(text + ";")
	if err != nil {
		return out
	}
	for _, s := range ss {
		w := s.words
		for i := 0; i < len(w); i++ {
			switch w[i].kind {
			case kWord, kQIdent:
				// only the start of a chain counts, so "a.b.c" gives a.b and not b.c
				if i > 0 && w[i-1].kind == kPunct && w[i-1].text == "." {
					continue
				}
				if p := qnameParts(w[i:]); len(p) >= 2 {
					out[p[0]+"."+p[1]] = true
				}
			case kString:
				if i+3 < len(w) && w[i+1].kind == kPunct && w[i+1].text == ":" && w[i+2].kind == kPunct && w[i+2].text == ":" && w[i+3].lower() == "regclass" {
					lit := strings.TrimSuffix(strings.TrimPrefix(w[i].text, "'"), "'")
					if p := splitDotted(lit); len(p) >= 2 {
						out[p[0]+"."+p[1]] = true
					}
				}
			}
		}
	}
	return out
}

// splitDotted cuts a possibly quoted dotted name ("a"."b" or a.b) into its unquoted parts.
func splitDotted(s string) []string {
	var parts []string
	var cur strings.Builder
	q := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' && q && i+1 < len(s) && s[i+1] == '"':
			cur.WriteByte('"')
			i++
		case c == '"':
			q = !q
		case c == '.' && !q:
			parts = append(parts, cur.String())
			cur.Reset()
		case q:
			cur.WriteByte(c)
		default:
			cur.WriteString(strings.ToLower(string(c)))
		}
	}
	return append(parts, cur.String())
}

// IdentitySequence returns the "schema.name" of the sequence that an "ADD GENERATED ... AS IDENTITY (SEQUENCE NAME x ...)" statement makes, or "" when the
// statement has none. pg_dump always writes the name, so a caller finds the sequence of an identity column without asking the database.
func IdentitySequence(text string) string {
	ss, err := split(text + ";")
	if err != nil {
		return ""
	}
	for _, s := range ss {
		w := s.words
		for i := 0; i+2 < len(w); i++ {
			if w[i].lower() == "sequence" && w[i+1].lower() == "name" {
				if p := qnameParts(w[i+2:]); len(p) >= 2 {
					return p[0] + "." + p[1]
				}
			}
		}
	}
	return ""
}
