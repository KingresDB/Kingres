// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmap

import (
	"strings"
)

// The grammar of a PostgreSQL default as pg_get_expr writes it, closed on purpose (issue 121):
//
//	expr    = primary { "::" type }
//	primary = NULL | true | false | number | -number | 'string' | ( expr ) | ( expr AT TIME ZONE 'string'::text ) | ARRAY [ expr, ... ]
//	        | CURRENT_TIMESTAMP | CURRENT_DATE | CURRENT_TIME | LOCALTIMESTAMP | LOCALTIME, the four that have one with (n)
//	        | now() | transaction_timestamp() | statement_timestamp() | clock_timestamp() | gen_random_uuid() | uuidv4() | uuidv7() | timezone('zone'::text, expr)
//
// money is not in the list: its text depends on lc_monetary, which the target need not share.
// The caller has refused already a default that depends on an object that is not built in (pg_depend), so a name below is the built-in one.

var pgTypes = map[string]bool{}

func init() {
	for _, t := range []string{"smallint", "integer", "bigint", "numeric", "real", "double precision", "boolean", "text", "character varying", "character", "bpchar", "bytea", "date",
		"time without time zone", "time with time zone", "timestamp without time zone", "timestamp with time zone", "interval", "uuid", "json", "jsonb", "xml",
		"inet", "cidr", "macaddr", "macaddr8", "bit", "bit varying", "point", "tsvector", "tsquery", "int4range", "int8range", "numrange", "tsrange", "tstzrange", "daterange"} {
		pgTypes[t] = true
	}
}

var pgFunctions = map[string]bool{"now": true, "transaction_timestamp": true, "statement_timestamp": true, "clock_timestamp": true, "gen_random_uuid": true, "uuidv4": true, "uuidv7": true}

var pgKeywordFunctions = map[string]bool{"current_timestamp": true, "current_date": false, "current_time": true, "localtimestamp": true, "localtime": true} // value: takes (n)

type pgToken struct {
	kind byte // w word, s string, n number, p punctuation
	text string
}

func pgTokens(s string) ([]pgToken, bool) {
	var out []pgToken
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\n' || c == '\t' || c == '\r':
			i++
		case c == '\'':
			var b strings.Builder
			i++
			for {
				if i >= len(s) {
					return nil, false
				}
				if s[i] == '\'' {
					if i+1 < len(s) && s[i+1] == '\'' {
						b.WriteByte('\'')
						i += 2
						continue
					}
					i++
					break
				}
				b.WriteByte(s[i])
				i++
			}
			out = append(out, pgToken{'s', b.String()})
		case c >= '0' && c <= '9' || c == '.' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9':
			j := i
			for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == '.' || s[j] == 'e' || s[j] == 'E' || (s[j] == '+' || s[j] == '-') && (s[j-1] == 'e' || s[j-1] == 'E')) {
				j++
			}
			if !reNumber.MatchString(s[i:j]) {
				return nil, false
			}
			out = append(out, pgToken{'n', s[i:j]})
			i = j
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_':
			j := i
			for j < len(s) && (s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z' || s[j] >= '0' && s[j] <= '9' || s[j] == '_') {
				j++
			}
			// E'..', B'..' and X'..' are not read
			if j-i == 1 && j < len(s) && s[j] == '\'' {
				return nil, false
			}
			out = append(out, pgToken{'w', strings.ToLower(s[i:j])})
			i = j
		case c == ':' && i+1 < len(s) && s[i+1] == ':':
			out = append(out, pgToken{'p', "::"})
			i += 2
		case strings.IndexByte("()[],-", c) >= 0:
			out = append(out, pgToken{'p', string(c)})
			i++
		default:
			return nil, false
		}
	}
	return out, true
}

type pgParser struct {
	t     []pgToken
	i     int
	depth int
	// temporal says that a string of the text would be read as a date or time, where words such as 'now' and 'today' mean the moment of the reading
	temporal bool
}

func (p *pgParser) peek(k byte, text string) bool {
	return p.i < len(p.t) && p.t[p.i].kind == k && (text == "" || p.t[p.i].text == text)
}

func (p *pgParser) take(k byte, text string) (string, bool) {
	if !p.peek(k, text) {
		return "", false
	}
	s := p.t[p.i].text
	p.i++
	return s, true
}

func (p *pgParser) punct(s string) bool { _, ok := p.take('p', s); return ok }

func (p *pgParser) expr() (string, bool) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > 16 {
		return "", false
	}
	out, ok := p.primary()
	if !ok {
		return "", false
	}
	for p.punct("::") {
		t, ok := p.typeName()
		if !ok {
			return "", false
		}
		out += "::" + t
	}
	return out, true
}

func (p *pgParser) typeName() (string, bool) {
	w, ok := p.take('w', "")
	if !ok {
		return "", false
	}
	name, mod := w, ""
	more := func(words ...string) bool {
		for _, x := range words {
			if _, ok := p.take('w', x); !ok {
				return false
			}
			name += " " + x
		}
		return true
	}
	switch w {
	case "double":
		if !more("precision") {
			return "", false
		}
	case "character", "bit":
		if p.peek('w', "varying") {
			more("varying")
		}
	}
	if p.punct("(") {
		var ns []string
		for {
			n, ok := p.take('n', "")
			if !ok {
				return "", false
			}
			ns = append(ns, n)
			if !p.punct(",") {
				break
			}
		}
		if !p.punct(")") {
			return "", false
		}
		mod = "(" + strings.Join(ns, ",") + ")"
	}
	suffix := ""
	if w == "timestamp" || w == "time" {
		switch {
		case p.peek('w', "without"):
			if _, ok := p.take('w', "without"); ok {
				for _, x := range []string{"time", "zone"} {
					if _, ok := p.take('w', x); !ok {
						return "", false
					}
				}
				suffix = " without time zone"
			}
		case p.peek('w', "with"):
			p.i++
			for _, x := range []string{"time", "zone"} {
				if _, ok := p.take('w', x); !ok {
					return "", false
				}
			}
			suffix = " with time zone"
		}
	}
	if !pgTypes[name+suffix] {
		return "", false
	}
	full := name + mod + suffix
	for p.punct("[") {
		if !p.punct("]") {
			return "", false
		}
		full += "[]"
	}
	if strings.HasPrefix(name, "time") || name == "date" || strings.HasPrefix(name, "ts") || name == "daterange" {
		p.temporal = true
	}
	return full, true
}

var moments = []string{"now", "today", "tomorrow", "yesterday"}

func (p *pgParser) stringLiteral(s string) (string, bool) {
	q, ok, _ := quoted(s)
	return q, ok
}

func (p *pgParser) primary() (string, bool) {
	if p.i >= len(p.t) {
		return "", false
	}
	tk := p.t[p.i]
	switch {
	case tk.kind == 'n':
		p.i++
		return tk.text, true
	case tk.kind == 's':
		p.i++
		return p.stringLiteral(tk.text)
	case p.punct("-"):
		n, ok := p.take('n', "")
		return "(-" + n + ")", ok
	case p.punct("("):
		in, ok := p.expr()
		if !ok {
			return "", false
		}
		if _, at := p.take('w', "at"); at {
			for _, x := range []string{"time", "zone"} {
				if _, ok := p.take('w', x); !ok {
					return "", false
				}
			}
			z, ok := p.expr()
			if !ok {
				return "", false
			}
			in += " AT TIME ZONE " + z
		}
		return "(" + in + ")", p.punct(")")
	case tk.kind != 'w':
		return "", false
	}
	p.i++
	switch w := tk.text; {
	case w == "null":
		return "NULL", true
	case w == "true" || w == "false":
		return w, true
	case w == "array":
		if !p.punct("[") {
			return "", false
		}
		var els []string
		for !p.punct("]") {
			if len(els) > 0 && !p.punct(",") {
				return "", false
			}
			e, ok := p.expr()
			if !ok {
				return "", false
			}
			els = append(els, e)
		}
		return "ARRAY[" + strings.Join(els, ", ") + "]", true
	case w == "timezone":
		if !p.punct("(") {
			return "", false
		}
		z, ok1 := p.expr()
		if !ok1 || !p.punct(",") {
			return "", false
		}
		v, ok2 := p.expr()
		return "timezone(" + z + ", " + v + ")", ok2 && p.punct(")")
	case pgFunctions[w] && p.punct("("):
		return w + "()", p.punct(")")
	}
	if takesPrecision, ok := pgKeywordFunctions[tk.text]; ok {
		out := strings.ToUpper(tk.text)
		if takesPrecision && p.punct("(") {
			n, ok := p.take('n', "")
			if !ok || !p.punct(")") {
				return "", false
			}
			out += "(" + n + ")"
		}
		return out, true
	}
	return "", false
}

// DefaultIsConstant says that a text of TranslateDefault is a constant: no function and no value of the moment. A reference table takes only such a default in an INSERT
// that leaves the column out, because every server has to write the same row.
func DefaultIsConstant(text string) bool {
	toks, ok := pgTokens(text)
	if !ok {
		return strings.HasPrefix(text, "E'") // the writer's form of a text with a backslash
	}
	for _, t := range toks {
		if t.kind == 'w' {
			if _, keyword := pgKeywordFunctions[t.text]; keyword || pgFunctions[t.text] || t.text == "timezone" || t.text == "at" {
				return false
			}
		}
	}
	return true
}

func pgDefault(raw, tt string) (string, bool, string) {
	toks, ok := pgTokens(raw)
	if !ok || len(toks) == 0 {
		return "", false, ReasonExpression
	}
	c := classOf(tt)
	p := &pgParser{t: toks, temporal: c == classDate || c == classTime || c == classTimestamp || c == classTimestampTZ || strings.HasPrefix(tt, "time") || strings.HasPrefix(tt, "date") || strings.HasPrefix(tt, "ts")}
	out, ok := p.expr()
	if !ok || p.i != len(p.t) {
		return "", false, ReasonExpression
	}
	if p.temporal {
		for _, t := range toks {
			if t.kind != 's' {
				continue
			}
			low := strings.ToLower(t.text)
			for _, m := range moments {
				if strings.Contains(low, m) {
					return "", false, ReasonExpression
				}
			}
		}
	}
	if out == "NULL" || strings.HasPrefix(out, "NULL::") {
		return "", true, ""
	}
	return out, true, ""
}
