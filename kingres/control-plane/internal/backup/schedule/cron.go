// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package schedule holds the schedules of backup runs, expiries and restore points (design 11.1): the cron expression with its time zone, the validated minimum
// interval of each kind, and the tick that starts what is due.
package schedule

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Spec is a parsed cron expression of five fields: minute, hour, day of the month, month, day of the week (0 or 7 is Sunday). A field is `*`, a number, a range
// `a-b`, a list `a,b,c` of those, each with an optional step `/n`; months and days of the week also take their three-letter English names. As in the cron of Unix, a day
// that is restricted in both the day-of-month and the day-of-week field matches when either matches.
type Spec struct {
	minute, hour, dom, month, dow uint64
	domStar, dowStar              bool
}

type fieldRange struct {
	name     string
	lo, hi   int
	names    []string // names[i] is the name of lo+i
	allowSev bool     // the day of the week also takes 7 for Sunday
}

var fields = [5]fieldRange{
	{name: "minute", lo: 0, hi: 59},
	{name: "hour", lo: 0, hi: 23},
	{name: "day of the month", lo: 1, hi: 31},
	{name: "month", lo: 1, hi: 12, names: []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}},
	{name: "day of the week", lo: 0, hi: 6, names: []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}, allowSev: true},
}

// ErrCron is the error of an expression that cannot be read.
var ErrCron = errors.New("invalid cron expression")

// Parse reads a cron expression.
func Parse(expr string) (Spec, error) {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return Spec{}, fmt.Errorf("%w: %q has %d fields, it needs five (minute hour day-of-month month day-of-week)", ErrCron, expr, len(parts))
	}
	var bits [5]uint64
	var star [5]bool
	for i, p := range parts {
		b, st, err := parseField(p, fields[i])
		if err != nil {
			return Spec{}, fmt.Errorf("%w: the %s field %q: %v", ErrCron, fields[i].name, p, err)
		}
		bits[i], star[i] = b, st
	}
	if bits[4]&(1<<7) != 0 { // 7 is Sunday
		bits[4] = bits[4]&^(1<<7) | 1
	}
	return Spec{minute: bits[0], hour: bits[1], dom: bits[2], month: bits[3], dow: bits[4], domStar: star[2], dowStar: star[4]}, nil
}

func parseField(s string, f fieldRange) (bits uint64, star bool, err error) {
	if s == "" {
		return 0, false, errors.New("empty")
	}
	hi := f.hi
	if f.allowSev {
		hi = 7
	}
	for _, item := range strings.Split(s, ",") {
		rng, stepStr, hasStep := strings.Cut(item, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n < 1 {
				return 0, false, fmt.Errorf("the step %q is not a positive number", stepStr)
			}
			step = n
		}
		var lo, up int
		switch {
		case rng == "*":
			lo, up = f.lo, f.hi
			if item == "*" {
				star = true
			}
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			if lo, err = value(a, f); err != nil {
				return 0, false, err
			}
			if up, err = value(b, f); err != nil {
				return 0, false, err
			}
		default:
			if lo, err = value(rng, f); err != nil {
				return 0, false, err
			}
			up = lo
			if hasStep {
				up = f.hi // "5/10" is 5, 15, 25 ... as in Vixie cron
			}
		}
		if lo < f.lo || up > hi || lo > up {
			return 0, false, fmt.Errorf("%q is outside %d-%d", rng, f.lo, hi)
		}
		for v := lo; v <= up; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, star, nil
}

func value(s string, f fieldRange) (int, error) {
	if n, err := strconv.Atoi(s); err == nil {
		return n, nil
	}
	ls := strings.ToLower(s)
	for i, n := range f.names {
		if ls == n {
			return f.lo + i, nil
		}
	}
	return 0, fmt.Errorf("%q is not a number or a name", s)
}

func (s Spec) dayMatches(t time.Time) bool {
	domOK := s.dom&(1<<uint(t.Day())) != 0
	dowOK := s.dow&(1<<uint(t.Weekday())) != 0
	switch {
	case s.domStar && s.dowStar:
		return true
	case s.domStar:
		return dowOK
	case s.dowStar:
		return domOK
	default:
		return domOK || dowOK
	}
}

// Next returns the first matching minute strictly after t, in t's own time zone, or the zero time when none comes within five years (an expression such as 31 February).
// A wall-clock time that a change of the clock skips is not run; one that it repeats is run once, at its first occurrence.
func (s Spec) Next(t time.Time) time.Time {
	loc := t.Location()
	// work in wall-clock minutes of the zone, so that each candidate is built with time.Date and the clock changes are the zone's own
	y, mo, d := t.Date()
	cur := time.Date(y, mo, d, t.Hour(), t.Minute(), 0, 0, loc).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)
	for cur.Before(limit) {
		if s.month&(1<<uint(cur.Month())) == 0 {
			cur = time.Date(cur.Year(), cur.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.dayMatches(cur) {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if s.hour&(1<<uint(cur.Hour())) == 0 {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day(), cur.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if s.minute&(1<<uint(cur.Minute())) == 0 {
			cur = cur.Add(time.Minute)
			continue
		}
		if !cur.After(t) { // the repeated hour of a clock change
			cur = cur.Add(time.Minute)
			continue
		}
		return cur
	}
	return time.Time{}
}

// MinInterval returns the shortest gap between two runs that the expression has in the year after from. It looks at the next runs until it has seen a year of them
// or five thousand of them, so that a one-minute expression is found at once and a sparse one is read in a few steps.
func (s Spec) MinInterval(from time.Time) time.Duration {
	end := from.AddDate(1, 0, 0)
	prev := s.Next(from)
	if prev.IsZero() {
		return 0
	}
	min := time.Duration(1<<62 - 1)
	for i := 0; i < 5000; i++ {
		n := s.Next(prev)
		if n.IsZero() || n.After(end) {
			break
		}
		if g := n.Sub(prev); g < min {
			min = g
		}
		prev = n
	}
	if min == time.Duration(1<<62-1) {
		return 365 * 24 * time.Hour // a single run in the year
	}
	return min
}
