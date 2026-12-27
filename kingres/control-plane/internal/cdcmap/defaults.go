// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmap

import (
	"regexp"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// Column defaults (issue 121). The cutover sets on the target the defaults that mean the same there; every other one is listed in the plan. The text of a source's default is
// untrusted: it is never put into a statement as it is. It is read by the closed grammar below and the statement text is written again from what was read, so that only
// constants, a fixed list of built-in functions and casts to built-in types can come out.

// DefaultSource is the text of the default of a column as the source's catalog gives it.
type DefaultSource struct {
	// Expression is the text of the default.
	Expression string
	// Literal says that Expression is the value itself, not an expression (MySQL's information_schema for a default that is not DEFAULT_GENERATED).
	Literal bool
}

// Why a default is not carried.
const (
	ReasonExpression = "the expression is not one that means the same on the target"
	ReasonValue      = "the value cannot be written for the type of the target column"
	ReasonClock      = "the source gives the time of its own server or a value that depends on settings, which the target cannot repeat exactly"
)

const maxDefaultText = 4096

// TranslateDefault gives the SQL text of a default for a column of the target type. ok is false when the default is not carried, with the reason. An empty text with ok
// true is a default of NULL: there is nothing to set.
func TranslateDefault(kind Kind, src DefaultSource, targetType string) (text string, ok bool, reason string) {
	if len(src.Expression) > maxDefaultText {
		return "", false, ReasonExpression
	}
	tt := strings.ToLower(targetType)
	switch kind {
	case Postgres:
		return pgDefault(src.Expression, tt)
	case MySQL:
		if src.Literal {
			return literalDefault(src.Expression, tt)
		}
		return mysqlExpression(src.Expression, tt)
	case MariaDB:
		return mariaDefault(src.Expression, tt)
	case SQLServer:
		return sqlServerDefault(src.Expression, tt)
	case Oracle:
		return oracleDefault(src.Expression, tt)
	case DB2:
		return db2Default(src.Expression, tt)
	}
	return "", false, ReasonExpression
}

// ---- the other engines: constants and the exact current-time forms ----------------------------------------------------------------------------------------------------

var (
	reNumber    = regexp.MustCompile(`^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?$`)
	reDate      = regexp.MustCompile(`^([0-9]{4})-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])$`)
	reTime      = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9](:[0-5][0-9](\.[0-9]{1,6})?)?$`)
	reTimestamp = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01]) ([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]{1,6})?$`)
	reUUID      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reCurrentTS = regexp.MustCompile(`(?i)^(?:current_timestamp|now|localtimestamp|localtime)(?:\s*\(\s*([0-6])?\s*\))?$`)
)

type typeClass int

const (
	classOther typeClass = iota
	classNumber
	classBool
	classText
	classDate
	classTime
	classTimestamp
	classTimestampTZ
	classUUID
)

func classOf(t string) typeClass {
	if strings.HasSuffix(t, "]") {
		return classOther
	}
	base := t
	if i := strings.IndexByte(base, '('); i >= 0 {
		j := strings.IndexByte(base, ')')
		if j < i {
			return classOther
		}
		base = strings.TrimSpace(base[:i] + base[j+1:])
	}
	switch base {
	case "smallint", "integer", "bigint", "numeric", "real", "double precision":
		return classNumber
	case "boolean":
		return classBool
	case "text", "varchar", "character varying", "character", "char", "bpchar":
		return classText
	case "date":
		return classDate
	case "time", "time without time zone":
		return classTime
	case "timestamp", "timestamp without time zone":
		return classTimestamp
	case "timestamptz", "timestamp with time zone":
		return classTimestampTZ
	case "uuid":
		return classUUID
	}
	return classOther
}

func quoted(v string) (string, bool, string) {
	q, err := sqlx.QuoteLiteral(v)
	if err != nil {
		return "", false, ReasonValue
	}
	return strings.TrimSpace(q), true, ""
}

// literalDefault writes a constant value as a quoted literal, which the column's own input function reads; only values with one plain meaning are admitted.
func literalDefault(v, tt string) (string, bool, string) {
	switch classOf(tt) {
	case classNumber:
		if reNumber.MatchString(v) {
			return quoted(v)
		}
	case classBool:
		switch v {
		case "0", "b'0'":
			return "false", true, ""
		case "1", "b'1'":
			return "true", true, ""
		}
	case classText:
		return quoted(v)
	case classDate:
		if reDate.MatchString(v) && !strings.HasPrefix(v, "0000") {
			return quoted(v)
		}
	case classTime:
		if reTime.MatchString(v) {
			return quoted(v)
		}
	case classTimestamp:
		if (reTimestamp.MatchString(v) || reDate.MatchString(v)) && !strings.HasPrefix(v, "0000") {
			return quoted(v)
		}
	case classUUID:
		if reUUID.MatchString(v) {
			return quoted(v)
		}
	}
	return "", false, ReasonValue
}

// currentTimestamp is CURRENT_TIMESTAMP (the instant) or LOCALTIMESTAMP (the session's local time), the two readings that the column's type keeps.
func currentTimestamp(tt, precision string) (string, bool, string) {
	s := ""
	switch classOf(tt) {
	case classTimestampTZ:
		s = "CURRENT_TIMESTAMP"
	case classTimestamp:
		s = "LOCALTIMESTAMP"
	default:
		return "", false, ReasonClock
	}
	if precision != "" {
		s += "(" + precision + ")"
	}
	return s, true, ""
}

func mysqlCurrentTimestamp(e, tt string) (string, bool, string) {
	m := reCurrentTS.FindStringSubmatch(e)
	if m == nil {
		return "", false, ReasonExpression
	}
	p := m[1]
	if p == "" {
		p = "0" // MySQL and MariaDB give whole seconds when no precision is named
	}
	return currentTimestamp(tt, p)
}

func mysqlExpression(e, tt string) (string, bool, string) {
	e = strings.TrimSpace(e)
	if reCurrentTS.MatchString(e) {
		return mysqlCurrentTimestamp(e, tt)
	}
	if reNumber.MatchString(e) {
		return literalDefault(e, tt)
	}
	return "", false, ReasonExpression
}

// plainQuoted reads one SQL string between single quotes, where a doubled quote stands for one. A backslash is refused: the servers differ in what it means.
func plainQuoted(e string) (string, bool) {
	if len(e) < 2 || e[0] != '\'' || e[len(e)-1] != '\'' {
		return "", false
	}
	in := e[1 : len(e)-1]
	if strings.Contains(in, `\`) || strings.Contains(strings.ReplaceAll(in, "''", ""), "'") {
		return "", false
	}
	return strings.ReplaceAll(in, "''", "'"), true
}

func mariaDefault(e, tt string) (string, bool, string) {
	e = strings.TrimSpace(e)
	switch {
	case strings.EqualFold(e, "NULL"):
		return "", true, ""
	case reCurrentTS.MatchString(e):
		return mysqlCurrentTimestamp(e, tt)
	case reNumber.MatchString(e) || e == "b'0'" || e == "b'1'":
		return literalDefault(e, tt)
	}
	if v, ok := plainQuoted(e); ok {
		return literalDefault(v, tt)
	}
	return "", false, ReasonExpression
}

// stripParens removes the parentheses that enclose the whole text (SQL Server writes ((0)) and (getdate())).
func stripParens(e string) string {
	for {
		e = strings.TrimSpace(e)
		if len(e) < 2 || e[0] != '(' || e[len(e)-1] != ')' {
			return e
		}
		depth, inString := 0, false
		for i := 0; i < len(e)-1; i++ {
			switch {
			case e[i] == '\'':
				inString = !inString
			case inString:
			case e[i] == '(':
				depth++
			case e[i] == ')':
				depth--
				if depth == 0 {
					return e
				}
			}
		}
		e = e[1 : len(e)-1]
	}
}

func sqlServerDefault(e, tt string) (string, bool, string) {
	e = stripParens(e)
	low := strings.ToLower(e)
	switch low {
	case "null":
		return "", true, ""
	case "getutcdate()", "sysutcdatetime()":
		if classOf(tt) == classTimestamp {
			return "timezone('UTC'::text, CURRENT_TIMESTAMP)", true, ""
		}
		return "", false, ReasonClock
	case "sysdatetimeoffset()":
		if classOf(tt) == classTimestampTZ {
			return "CURRENT_TIMESTAMP", true, ""
		}
		return "", false, ReasonClock
	case "getdate()", "sysdatetime()", "current_timestamp":
		return "", false, ReasonClock
	}
	if reNumber.MatchString(e) {
		return literalDefault(e, tt)
	}
	if strings.HasPrefix(e, "N'") {
		e = e[1:]
	}
	if v, ok := plainQuoted(e); ok {
		return literalDefault(v, tt)
	}
	return "", false, ReasonExpression
}

var reTypedLiteral = regexp.MustCompile(`(?is)^(date|timestamp)\s*('[^']*')$`)

func oracleDefault(e, tt string) (string, bool, string) {
	e = strings.TrimSpace(e)
	switch strings.ToLower(e) {
	case "null", "''": // Oracle's empty string is NULL
		return "", true, ""
	case "systimestamp", "current_timestamp":
		if classOf(tt) == classTimestampTZ {
			return "CURRENT_TIMESTAMP", true, ""
		}
		if strings.EqualFold(e, "current_timestamp") && classOf(tt) == classTimestamp {
			return "LOCALTIMESTAMP", true, ""
		}
		return "", false, ReasonClock
	case "localtimestamp":
		if classOf(tt) == classTimestamp {
			return "LOCALTIMESTAMP", true, ""
		}
		return "", false, ReasonClock
	case "sysdate", "current_date":
		return "", false, ReasonClock
	}
	if reNumber.MatchString(e) {
		return literalDefault(e, tt)
	}
	if m := reTypedLiteral.FindStringSubmatch(e); m != nil {
		e = m[2]
	}
	if v, ok := plainQuoted(e); ok {
		return literalDefault(v, tt)
	}
	return "", false, ReasonExpression
}

func db2Default(e, tt string) (string, bool, string) {
	e = strings.TrimSpace(e)
	switch strings.ToUpper(e) {
	case "NULL":
		return "", true, ""
	case "CURRENT TIMESTAMP", "CURRENT_TIMESTAMP", "CURRENT DATE", "CURRENT_DATE", "CURRENT TIME", "CURRENT_TIME":
		return "", false, ReasonClock
	}
	if reNumber.MatchString(e) {
		return literalDefault(e, tt)
	}
	if v, ok := plainQuoted(e); ok {
		return literalDefault(v, tt)
	}
	return "", false, ReasonExpression
}
