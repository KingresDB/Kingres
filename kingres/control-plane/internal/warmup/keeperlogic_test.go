// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"testing"
	"time"
)

func i64p(n int64) *int64 { return &n }

// The back-off after failed passes: interval x 2^n, capped; no failure, no wait.
func TestBackoff(t *testing.T) {
	iv := 5 * time.Minute
	max := 360 * time.Minute
	cases := []struct {
		n    int
		want time.Duration
	}{{0, 0}, {1, 10 * time.Minute}, {2, 20 * time.Minute}, {3, 40 * time.Minute}, {6, 320 * time.Minute}, {7, max}, {50, max}, {1000, max}}
	for _, c := range cases {
		if got := Backoff(iv, c.n, max); got != c.want {
			t.Errorf("Backoff(%d) = %v, want %v", c.n, got, c.want)
		}
	}
}

// The hysteresis: below target minus hysteresis needs a pass; a share inside the band does not; never read is not warm.
func TestHysteresis(t *testing.T) {
	exp := int64(1000)
	if NeedsWarming(i64p(900), exp, 95, 5) { // 90 percent: exactly target - hysteresis, not below it
		t.Errorf("90 percent at target 95 and hysteresis 5 needs no pass")
	}
	if !NeedsWarming(i64p(899), exp, 95, 5) {
		t.Errorf("89.9 percent needs a pass")
	}
	if NeedsWarming(i64p(920), exp, 95, 5) {
		t.Errorf("a share inside the band needs no pass (a lost page is not a pass)")
	}
	if !NeedsWarming(nil, exp, 95, 5) {
		t.Errorf("a share that was never read needs a pass")
	}
	if NeedsWarming(nil, 0, 95, 5) || NeedsWarming(i64p(0), 0, 95, 5) {
		t.Errorf("a policy with nothing expected needs nothing")
	}
	if !AtTarget(i64p(950), exp, 95) || AtTarget(i64p(949), exp, 95) || AtTarget(nil, exp, 95) || !AtTarget(nil, 0, 95) {
		t.Errorf("AtTarget")
	}
}

func TestRewarmAllowance(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	hour := HourOf(now)
	if hour != time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) {
		t.Fatalf("hour %v", hour)
	}
	if got := RewarmLeft(4096, nil, now); got != 4096<<20 {
		t.Errorf("no row: %d", got)
	}
	if got := RewarmLeft(4096, &Rewarm{Hour: hour, Bytes: 1 << 30}, now); got != 3<<30 {
		t.Errorf("a row of this hour: %d", got)
	}
	if got := RewarmLeft(4096, &Rewarm{Hour: hour, Bytes: 5 << 30}, now); got != 0 {
		t.Errorf("spent: %d", got)
	}
	if got := RewarmLeft(4096, &Rewarm{Hour: hour.Add(-time.Hour), Bytes: 5 << 30}, now); got != 4096<<20 {
		t.Errorf("a row of an older hour counts as zero: %d", got)
	}
	if got := RewarmLeft(0, nil, now); got != 0 {
		t.Errorf("0 means no re-warming: %d", got)
	}
}

func dueBase() DueInput {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return DueInput{Now: now, HoursOpen: true, Reachable: true, LastPass: now.Add(-time.Minute), Interval: 5 * time.Minute, AfterStartDelay: time.Minute, BelowRetry: 5 * time.Minute}
}

// The due decision (design section 12, point 3), one condition at a time.
func TestIsDue(t *testing.T) {
	type c struct {
		name string
		mod  func(*DueInput)
		due  bool
		why  string
	}
	cases := []c{
		{"nothing is due", func(*DueInput) {}, false, "notDue"},
		{"the interval has passed", func(in *DueInput) { in.LastPass = in.Now.Add(-5 * time.Minute) }, true, DueInterval},
		{"never passed", func(in *DueInput) { in.LastPass = time.Time{} }, true, DueInterval},
		{"an event, after the delay", func(in *DueInput) { in.Event, in.EventSince = DueStart, in.Now.Add(-time.Minute) }, true, DueStart},
		{"an event, inside the delay", func(in *DueInput) { in.Event, in.EventSince = DueStart, in.Now.Add(-30*time.Second) }, false, "notDue"},
		{"a promotion is served at once", func(in *DueInput) { in.Event, in.EventSince = DuePromotion, in.Now }, true, DuePromotion},
		{"the interval wins over a reading below target", func(in *DueInput) { in.Below, in.LastPass = true, in.Now.Add(-5*time.Minute-time.Second) }, true, DueInterval},
		{"a reading below target, inside the retry", func(in *DueInput) { in.Below = true }, false, "notDue"},
		{"the hours are closed", func(in *DueInput) { in.LastPass = time.Time{}; in.HoursOpen = false }, false, "outsideTheHours"},
		{"an autoprewarm worker runs", func(in *DueInput) { in.LastPass = time.Time{}; in.Autoprewarm = true }, false, "autoprewarmRuns"},
		{"unreachable", func(in *DueInput) { in.LastPass = time.Time{}; in.Reachable = false }, false, "unreachable"},
		{"O6: a run works on the instance", func(in *DueInput) { in.LastPass = time.Time{}; in.RunWorks = true }, false, "runWorks"},
		{"the re-warm allowance is spent", func(in *DueInput) { in.Below, in.RewarmSpent = true, true; in.LastPass = time.Time{} }, false, "evictedFasterThanWarmed"},
		{"the back-off after a failure", func(in *DueInput) { in.LastPass = time.Time{}; in.NextPassNotBefore = in.Now.Add(time.Minute) }, false, "backoff"},
		{"the back-off is over", func(in *DueInput) { in.LastPass = time.Time{}; in.NextPassNotBefore = in.Now.Add(-time.Second) }, true, DueInterval},
		{"an event does not break the back-off", func(in *DueInput) {
			in.Event, in.EventSince, in.NextPassNotBefore = DuePromotion, in.Now.Add(-time.Hour), in.Now.Add(time.Minute)
		}, false, "backoff"},
		{"an event does not break a closed window", func(in *DueInput) { in.Event, in.EventSince, in.HoursOpen = DueMoveEnd, in.Now.Add(-time.Hour), false }, false, "outsideTheHours"},
	}
	for _, x := range cases {
		in := dueBase()
		x.mod(&in)
		due, why := IsDue(in)
		if due != x.due || why != x.why {
			t.Errorf("%s: got (%v, %q), want (%v, %q)", x.name, due, why, x.due, x.why)
		}
	}
}

// A reading below the target brings a pass forward, but not more often than the retry (a policy that cannot reach its target does not loop).
func TestBelowTargetBringsAPassForward(t *testing.T) {
	in := dueBase()
	in.Below = true
	in.Interval = time.Hour
	in.LastPass = in.Now.Add(-6 * time.Minute)
	if due, why := IsDue(in); !due || why != DueBelowTarget {
		t.Errorf("a reading below target, retry over: (%v, %q)", due, why)
	}
	in.LastPass = in.Now.Add(-4 * time.Minute)
	if due, _ := IsDue(in); due {
		t.Errorf("inside the retry")
	}
}

// The floor of the exact readings: the larger of the interval and the seconds per GiB of the pool.
func TestReadingFloor(t *testing.T) {
	if got := ReadingFloor(300, 60, 1<<30); got != 300*time.Second {
		t.Errorf("1 GiB: %v", got)
	}
	if got := ReadingFloor(300, 60, 64<<30); got != 64*60*time.Second {
		t.Errorf("64 GiB: %v, once an hour", got)
	}
	if got := ReadingFloor(300, 0, 64<<30); got != 300*time.Second {
		t.Errorf("0 seconds per GiB: %v", got)
	}
}
