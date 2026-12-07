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
