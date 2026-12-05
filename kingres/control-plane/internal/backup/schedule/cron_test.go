// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package schedule

import (
	"errors"
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestNext(t *testing.T) {
	utc := time.UTC
	d := func(y int, m time.Month, day, h, mi int) time.Time { return time.Date(y, m, day, h, mi, 0, 0, utc) }
	cases := []struct {
		name, expr string
		from, want time.Time
	}{
		{"every minute", "* * * * *", d(2026, 12, 1, 10, 30), d(2026, 12, 1, 10, 31)},
		{"strictly after, seconds dropped", "30 10 * * *", time.Date(2026, 12, 1, 10, 30, 45, 0, utc), d(2026, 12, 2, 10, 30)},
		{"every 15 minutes", "*/15 * * * *", d(2026, 12, 1, 10, 46), d(2026, 12, 1, 11, 0)},
		{"daily at 02:00", "0 2 * * *", d(2026, 12, 1, 3, 0), d(2026, 12, 2, 2, 0)},
		{"list and range", "0 8-10,20 * * *", d(2026, 12, 1, 10, 0), d(2026, 12, 1, 20, 0)},
		{"range with a step", "10-40/10 5 * * *", d(2026, 12, 1, 5, 20), d(2026, 12, 1, 5, 30)},
		{"start with a step", "5/20 * * * *", d(2026, 12, 1, 10, 6), d(2026, 12, 1, 10, 25)},
		{"a day of the week by name (1 Dec 2026 is a Tuesday)", "0 3 * * sun", d(2026, 12, 1, 0, 0), d(2026, 12, 6, 3, 0)},
		{"seven is Sunday", "0 3 * * 7", d(2026, 12, 1, 0, 0), d(2026, 12, 6, 3, 0)},
		{"a range of days of the week", "0 3 * * 1-5", d(2026, 12, 5, 4, 0), d(2026, 12, 7, 3, 0)},
		{"a month by name", "0 0 1 jan *", d(2026, 12, 1, 0, 0), d(2027, 1, 1, 0, 0)},
		{"the 31st skips short months", "0 0 31 * *", d(2026, 2, 1, 0, 0), d(2026, 3, 31, 0, 0)},
		{"day of the month and day of the week are either-or", "0 0 13 * fri", d(2026, 12, 1, 0, 0), d(2026, 12, 4, 0, 0)},
		{"a leap day", "0 0 29 2 *", d(2026, 3, 1, 0, 0), d(2028, 2, 29, 0, 0)},
		{"over a year end", "59 23 31 12 *", d(2026, 12, 31, 23, 59), d(2027, 12, 31, 23, 59)},
	}
	for _, c := range cases {
		spec, err := Parse(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := spec.Next(c.from); !got.Equal(c.want) {
			t.Errorf("%s: %q after %v = %v, want %v", c.name, c.expr, c.from, got, c.want)
		}
	}
}

func TestNeverMatching(t *testing.T) {
	spec, err := Parse("0 0 31 2 *")
	if err != nil {
		t.Fatal(err)
	}
	if n := spec.Next(time.Now()); !n.IsZero() {
		t.Fatalf("31 February matched at %v", n)
	}
	if _, err := Validate(KindFull, "0 0 31 2 *", "UTC", time.Now()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a schedule that never runs was accepted: %v", err)
	}
}

func TestParseRefuses(t *testing.T) {
	for _, bad := range []string{"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * 32 * *", "* * * 13 *", "* * * * 8", "a * * * *", "*/0 * * * *", "5-1 * * * *",
		"1,,2 * * * *", "*/x * * * *", "* * * foo *", "-1 * * * *"} {
		if _, err := Parse(bad); !errors.Is(err, ErrCron) {
			t.Errorf("%q was accepted (%v)", bad, err)
		}
	}
}

func TestTimeZoneAndClockChanges(t *testing.T) {
	berlin := mustLoc(t, "Europe/Berlin")
	spec, _ := Parse("30 2 * * *")
	// On 29 March 2026 02:30 does not exist in Berlin (the clock goes from 02:00 to 03:00): the day is skipped, the next run is the next day at 02:30 local time.
	from := time.Date(2026, 3, 28, 12, 0, 0, 0, berlin)
	n := spec.Next(from)
	if want := time.Date(2026, 3, 30, 2, 30, 0, 0, berlin); !n.Equal(want) {
		t.Fatalf("the skipped 02:30 of 29 March: next is %v, want %v", n, want)
	}
	// On 25 October 2026 02:30 happens twice in Berlin: it runs once that night.
	from = time.Date(2026, 10, 25, 0, 0, 0, 0, berlin)
	first := spec.Next(from)
	second := spec.Next(first)
	if first.Day() != 25 || first.Hour() != 2 {
		t.Fatalf("first %v", first)
	}
	if second.Day() == 25 {
		t.Fatalf("the repeated hour ran twice: %v and %v", first, second)
	}
	// the same wall-clock time is a different instant in another zone
	utcNext := spec.Next(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	berlinNext := spec.Next(time.Date(2026, 12, 1, 0, 0, 0, 0, berlin))
	if utcNext.Equal(berlinNext) {
		t.Fatal("the time zone makes no difference")
	}
}

func TestMinInterval(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		expr string
		want time.Duration
	}{
		{"* * * * *", time.Minute},
		{"*/5 * * * *", 5 * time.Minute},
		{"0,10 * * * *", 10 * time.Minute},
		{"0 */6 * * *", 6 * time.Hour},
		{"0 2 * * *", 24 * time.Hour},
		{"0 2 * * 1,3", 48 * time.Hour},
		{"0 0 1 1 *", 365 * 24 * time.Hour},
	} {
		spec, _ := Parse(c.expr)
		if got := spec.MinInterval(now); got != c.want {
			t.Errorf("%q: %v, want %v", c.expr, got, c.want)
		}
	}
}

func TestValidateThePerKindMinimum(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	// a restore point may run every 5 minutes, not every 4; no other kind runs more often than every 15 minutes
	if _, err := Validate(KindRestorePoint, "*/5 * * * *", "UTC", now); err != nil {
		t.Fatalf("every 5 minutes: %v", err)
	}
	for _, expr := range []string{"*/4 * * * *", "* * * * *", "0,3 * * * *"} {
		if _, err := Validate(KindRestorePoint, expr, "UTC", now); !errors.Is(err, ErrIntervalTooShort) {
			t.Errorf("restore point %q: %v", expr, err)
		}
	}
	for _, k := range []string{KindFull, KindIncremental, KindExpire} {
		if _, err := Validate(k, "*/10 * * * *", "UTC", now); !errors.Is(err, ErrIntervalTooShort) {
			t.Errorf("%s every 10 minutes: %v", k, err)
		}
		if _, err := Validate(k, "*/15 * * * *", "UTC", now); err != nil {
			t.Errorf("%s every 15 minutes: %v", k, err)
		}
	}
	for _, c := range []struct{ kind, expr, tz string }{{"verify", "0 0 * * *", "UTC"}, {KindFull, "0 0 * * *", "Mars/Olympus"}, {KindFull, "nonsense", "UTC"}} {
		if _, err := Validate(c.kind, c.expr, c.tz, now); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if v, err := Validate(KindFull, "0 2 * * *", "", now); err != nil || v.Loc.String() != "UTC" {
		t.Fatalf("an empty zone is UTC: %v %v", v.Loc, err)
	}
}
