// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule

import (
	"errors"
	"fmt"
	"time"
	_ "time/tzdata" // the zone names of a schedule must not depend on the server having a zone database
)

// The kinds of a schedule (design 11.1). There is no schedule of verification: the product never starts one itself (B-i).
const (
	KindFull         = "full"
	KindIncremental  = "incremental"
	KindRestorePoint = "restorePoint"
	KindExpire       = "expire"
)

// MinInterval is the validated minimum interval of each kind: restore points 5 minutes (design 11.1); the others 15 minutes, so that a mistaken expression cannot
// start a backup or an expiry every minute (the subject of the task would refuse an overlap anyway, but the skipped times would fill the record).
var MinInterval = map[string]time.Duration{
	KindFull:         15 * time.Minute,
	KindIncremental:  15 * time.Minute,
	KindRestorePoint: 5 * time.Minute,
	KindExpire:       15 * time.Minute,
}

// Errors of validation; the HTTP layer maps ErrIntervalTooShort to 422 schedule_interval_too_short and the others to 400.
var (
	ErrIntervalTooShort = errors.New("the schedule runs more often than this kind allows")
	ErrInvalid          = errors.New("invalid schedule")
)

// Validated is a schedule's expression and zone, parsed.
type Validated struct {
	Spec Spec
	Loc  *time.Location
}

// Validate checks the kind, the expression, the zone and the minimum interval of the kind.
func Validate(kind, cron, timezone string, now time.Time) (Validated, error) {
	min, ok := MinInterval[kind]
	if !ok {
		return Validated{}, fmt.Errorf("%w: the kind %q is not full, incremental, restorePoint or expire", ErrInvalid, kind)
	}
	if timezone == "" {
		timezone = "UTC"
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return Validated{}, fmt.Errorf("%w: the time zone %q is not known", ErrInvalid, timezone)
	}
	spec, err := Parse(cron)
	if err != nil {
		return Validated{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	local := now.In(loc)
	if spec.Next(local).IsZero() {
		return Validated{}, fmt.Errorf("%w: %q never matches a day", ErrInvalid, cron)
	}
	if gap := spec.MinInterval(local); gap < min {
		return Validated{}, fmt.Errorf("%w: %q runs every %s at its closest, a %s schedule may not run more often than every %s", ErrIntervalTooShort, cron, gap, kind, min)
	}
	return Validated{Spec: spec, Loc: loc}, nil
}

// NextAfter is the first time after t that the schedule is due, in absolute time.
func (v Validated) NextAfter(t time.Time) time.Time { return v.Spec.Next(t.In(v.Loc)).UTC() }
