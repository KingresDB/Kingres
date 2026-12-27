// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmap

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrUnrepresentable is returned (wrapped, with no value in it) when a value cannot be represented in the target (design rule C7): the mirror stops with the table and
// the column named, never the value.
var ErrUnrepresentable = errors.New("value cannot be represented in the target")

// Convert is the forward function of a mapping: it turns the canonical text of a source value into the text that is written to the target (E7), and, in the cutover's
// verification, into the form in which the source side is hashed ("so that an acknowledged mapping is compared as mapped"). A nil value is NULL and stays NULL
// except where the function says otherwise. The caller passes the column's nullability because the zero date of MySQL becomes NULL only for a nullable column.
// The text of a value is never part of an error.
func (m Mapping) Convert(v *string, nullable bool) (*string, error) {
	if v == nil {
		return nil, nil
	}
	switch m.Forward {
	case FwdNone:
		return v, nil
	case FwdTruncate6:
		s := truncateFraction(*v, 6)
		return &s, nil
	case FwdMySQLZeroDate:
		return mysqlZeroDate(*v, nullable)
	case FwdDecfloat:
		return decfloat(*v)
	case FwdMySQLTime:
		return mysqlTime(*v)
	}
	return nil, fmt.Errorf("unknown forward function %q", string(m.Forward))
}

// truncateFraction cuts the first run of fractional digits after a '.' to n digits (never rounds) and drops trailing zeros that remain.
func truncateFraction(s string, n int) string {
	i := strings.IndexByte(s, '.')
	if i < 0 {
		return s
	}
	j := i + 1
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	digits := s[i+1 : j]
	if len(digits) > n {
		digits = digits[:n]
	}
	digits = strings.TrimRight(digits, "0")
	out := s[:i]
	if digits != "" {
		out += "." + digits
	}
	return out + s[j:]
}

func mysqlZeroDate(s string, nullable bool) (*string, error) {
	// the date part is the first ten characters "YYYY-MM-DD"
	if len(s) < 10 || s[4] != '-' || s[7] != '-' {
		return &s, nil
	}
	y, e1 := strconv.Atoi(s[0:4])
	mo, e2 := strconv.Atoi(s[5:7])
	d, e3 := strconv.Atoi(s[8:10])
	if e1 != nil || e2 != nil || e3 != nil {
		return &s, nil
	}
	if y != 0 && mo != 0 && d != 0 {
		return &s, nil
	}
	if nullable {
		return nil, nil
	}
	// the time of a zero or partly zero date is dropped with it, as the runner does: no half-true value is kept. The zone of a TIMESTAMP ("+00") stays: without
	// it the text is not of the family timestamptz
	out := "0001-01-01"
	if len(s) > 10 {
		out += s[10:11] + "00:00:00"
		if z := strings.IndexAny(s[11:], "+-Z"); z >= 0 {
			out += s[11+z:]
		}
	}
	return &out, nil
}

func decfloat(s string) (*string, error) {
	l := strings.ToLower(s)
	if strings.Contains(l, "snan") {
		return nil, fmt.Errorf("decfloat: signalling NaN: %w", ErrUnrepresentable)
	}
	if strings.TrimLeft(l, "+-0.") == "" && l != "" && strings.Contains(l, "0") {
		out := "0"
		return &out, nil
	}
	return &s, nil
}

// mysqlTime turns [-]H+:MM:SS[.f] into an ISO 8601 duration; a text that already starts with P (or -P) is left as it is.
func mysqlTime(s string) (*string, error) {
	t := s
	if strings.HasPrefix(t, "P") || strings.HasPrefix(t, "-P") {
		return &s, nil
	}
	neg := false
	if strings.HasPrefix(t, "-") {
		neg, t = true, t[1:]
	}
	main, frac := t, ""
	if i := strings.IndexByte(t, '.'); i >= 0 {
		main, frac = t[:i], t[i+1:]
	}
	parts := strings.Split(main, ":")
	if len(parts) != 3 || !allDigits(parts[0]) || !allDigits(parts[1]) || !allDigits(parts[2]) || (frac != "" && !allDigits(frac)) {
		return nil, fmt.Errorf("time: %w", ErrUnrepresentable)
	}
	h, _ := strconv.Atoi(parts[0])
	mi, _ := strconv.Atoi(parts[1])
	se, _ := strconv.Atoi(parts[2])
	if mi > 59 || se > 59 {
		return nil, fmt.Errorf("time: %w", ErrUnrepresentable)
	}
	out := fmt.Sprintf("PT%dH%dM%d", h, mi, se)
	if frac != "" {
		out += "." + frac
	}
	out += "S"
	if neg {
		out = "-" + out
	}
	// normalise through the canonical interval form so that the text is the one the target prints
	c, err := canonInterval(out)
	if err != nil {
		return nil, fmt.Errorf("time: %w", ErrUnrepresentable)
	}
	return &c, nil
}

// TargetInput turns the canonical text of a value into the text that the target's own input function takes (E7): the same text for every family but bytes, whose
// canonical hex needs the \x prefix of bytea's hex input form (without it the server reads the hex digits as characters). The result is passed as a typed text parameter,
// never spliced into a statement.
func TargetInput(f Family, canonical string) string {
	if f == FamBytes {
		return "\\x" + canonical
	}
	return canonical
}
