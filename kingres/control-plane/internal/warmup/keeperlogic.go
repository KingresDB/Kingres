// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"time"
)

// The decisions of the keeper that need no server and no database (design section 12). The engine in keeperpass.go calls them with what it read; the
// unit tests call them with the numbers of the rules.

// Backoff is the wait after n failed passes in a row: min(interval x 2^n, max). n of zero is no wait.
func Backoff(interval time.Duration, failures int, max time.Duration) time.Duration {
	if failures <= 0 {
		return 0
	}
	d := interval
	for i := 0; i < failures; i++ {
		d *= 2
		if d >= max || d <= 0 {
			return max
		}
	}
	if d > max {
		return max
	}
	return d
}

// NeedsWarming says whether a policy whose share is resident/expected is below targetPercent - hysteresisPercent (the hysteresis of rule 7: no pass for
// a lost page). A policy with nothing expected needs nothing; a share that was never read (resident nil) is a policy that was never warmed, which does.
func NeedsWarming(resident *int64, expected int64, targetPercent, hysteresisPercent int) bool {
	if expected <= 0 {
		return false
	}
	if resident == nil {
		return true
	}
	return *resident*100 < expected*int64(targetPercent-hysteresisPercent)
}

// AtTarget says whether the share has reached targetPercent (the state warm, and the end of an alert).
func AtTarget(resident *int64, expected int64, targetPercent int) bool {
	if expected <= 0 {
		return true
	}
	if resident == nil {
		return false
	}
	return *resident*100 >= expected*int64(targetPercent)
}

// RewarmLeft is what the allowance of the hour that contains now still allows, in bytes: limitMB x 2^20 minus what was re-read in this hour. A row of an
// older hour counts as zero. A limit of zero is no re-warming.
func RewarmLeft(limitMB int, row *Rewarm, now time.Time) int64 {
	limit := int64(limitMB) << 20
	if limit <= 0 {
		return 0
	}
	if row != nil && row.Hour.Equal(now.Truncate(time.Hour)) {
		limit -= row.Bytes
	}
	if limit < 0 {
		return 0
	}
	return limit
}

// HourOf is the start of the hour of the allowance.
func HourOf(now time.Time) time.Time { return now.UTC().Truncate(time.Hour) }

// Due reasons (warm_observed.last_pass_reason).
const (
	DueInterval    = "interval"
	DueStart       = "start"
	DuePromotion   = "promotion"
	DueMoveEnd     = "moveEnd"
	DueNewPart     = "newPartition"
	DueBelowTarget = "belowTarget"
)

// DueInput is what the decision "is a pass due on this instance" reads (design section 12, point 3).
type DueInput struct {
	Now time.Time
	// HoursOpen is Settings.HoursOpen(now).
	HoursOpen bool
	// Reachable is false for an instance that could not be probed (it is waiting, not failing).
	Reachable bool
	// Autoprewarm is true while an autoprewarm backend runs on the instance.
	Autoprewarm bool
	// RunWorks is true while a manual run works on the instance (O6).
	RunWorks bool
	// RewarmSpent is true when the re-warm allowance of the hour is spent and the instance has policies that need it.
	RewarmSpent bool
	// NextPassNotBefore is the back-off (zero: none).
	NextPassNotBefore time.Time
	// LastPass is the end of the last pass (zero: never).
	LastPass time.Time
	// Event is the reason of an event that happened and was not yet served ("" none); EventSince is the time that counts for afterStartDelaySeconds.
	Event      string
	EventSince time.Time
	// Below is true when the last exact reading showed a policy below target minus hysteresis, or the loss trigger fired.
	Below bool
	// Interval and AfterStartDelay are keeper.intervalSeconds and keeper.afterStartDelaySeconds.
	Interval, AfterStartDelay time.Duration
	// BelowRetry is the shortest time between two passes that are brought forward by a reading below the target (min of the interval and five minutes), so a
	// policy that cannot reach its target does not loop.
	BelowRetry time.Duration
}

// WhyNotDue names why a pass is not started (the "waiting" reasons of the page), or "" when none of the blockers holds.
func (in DueInput) blocker() string {
	switch {
	case !in.Reachable:
		return "unreachable"
	case in.RunWorks:
		return "runWorks"
	case !in.HoursOpen:
		return "outsideTheHours"
	case in.Autoprewarm:
		return "autoprewarmRuns"
	case in.RewarmSpent:
		return "evictedFasterThanWarmed"
	case !in.NextPassNotBefore.IsZero() && in.Now.Before(in.NextPassNotBefore):
		return "backoff"
	}
	return ""
}

// IsDue decides whether a pass starts: not while one of the blockers holds; then when an event happened and the delay after it passed, or the interval
// since the last pass passed (a never-passed instance is due), or the last reading showed a policy below target minus hysteresis. It returns the reason
// of the pass, or why not.
func IsDue(in DueInput) (due bool, reason string) {
	if b := in.blocker(); b != "" {
		return false, b
	}
	// The delay is for a start (the instance has just come up and is not warmed while it recovers); the other events are served at once.
	if in.Event != "" && (in.Event != DueStart || !in.Now.Before(in.EventSince.Add(in.AfterStartDelay))) {
		return true, in.Event
	}
	if in.LastPass.IsZero() || !in.Now.Before(in.LastPass.Add(in.Interval)) {
		return true, DueInterval
	}
	if in.Below && (in.LastPass.IsZero() || !in.Now.Before(in.LastPass.Add(in.BelowRetry))) {
		return true, DueBelowTarget
	}
	return false, "notDue"
}

// ReadingFloor is the shortest time between two exact readings of one instance: max(bufferReadIntervalSeconds, bufferReadSecondsPerGiB x the GiB of
// shared buffers).
func ReadingFloor(intervalSeconds, secondsPerGiB int, sharedBuffersBytes int64) time.Duration {
	perGiB := time.Duration(float64(secondsPerGiB) * float64(sharedBuffersBytes) / float64(1<<30) * float64(time.Second))
	floor := time.Duration(intervalSeconds) * time.Second
	if perGiB > floor {
		floor = perGiB
	}
	return floor
}
