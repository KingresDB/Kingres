// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func TestWorkerSlotsNeeded(t *testing.T) {
	reg := extregistry.Default()
	if n := workerSlotsNeeded(reg, nil); n != 8 {
		t.Errorf("empty: %d", n)
	}
	if n := workerSlotsNeeded(reg, []string{"pg_stat_statements", "pg_prewarm"}); n != 10 {
		t.Errorf("pg_prewarm needs 2 slots: %d", n)
	}
	if n := workerSlotsNeeded(reg, []string{"pg_cron"}); n != 13 {
		t.Errorf("pg_cron needs 5 slots: %d", n)
	}
	if n := workerSlotsNeeded(reg, []string{"pg_cron", "pg_prewarm"}); n != 15 {
		t.Errorf("both: %d", n)
	}
}

func TestAddsPrewarm(t *testing.T) {
	cases := []struct {
		prev, extra []string
		want        bool
	}{
		{nil, []string{"pg_prewarm"}, true},
		{[]string{"pgaudit"}, []string{"pgaudit", "pg_prewarm"}, true},
		{[]string{"pg_prewarm"}, []string{"pg_prewarm", "pgaudit"}, false},
		{nil, []string{"pg_cron"}, false},
		{[]string{"pg_prewarm"}, nil, false},
	}
	for _, c := range cases {
		if got := addsPrewarm(c.prev, c.extra); got != c.want {
			t.Errorf("%v -> %v: %v", c.prev, c.extra, got)
		}
	}
}

// The rule refuses only a change that adds pg_prewarm; for every other library it is a warning, so a cluster that does not use Warm-up
// gets the answers of 0.2.0 (adding pg_cron on the default of 8 still works).
func TestWorkerSlotRuleRefusesOnlyTheAdditionOfPrewarm(t *testing.T) {
	reg := extregistry.Default()
	refusal, warn := checkWorkerSlots(reg, []string{"pg_stat_statements", "pg_prewarm"}, true, 8, "s1")
	var ee *extError
	if !errors.As(refusal, &ee) || ee.code != problem.PreloadWorkerSlots || warn != "" || !strings.Contains(ee.msg, "10") {
		t.Fatalf("adding pg_prewarm on 8 slots: %v %q", refusal, warn)
	}
	if refusal, _ = checkWorkerSlots(reg, []string{"pg_prewarm"}, true, 10, "s1"); refusal != nil {
		t.Errorf("exactly enough: %v", refusal)
	}
	// pg_cron added on the default of 8: a warning, not a refusal.
	refusal, warn = checkWorkerSlots(reg, []string{"pg_cron"}, false, 8, "s1")
	if refusal != nil || warn == "" {
		t.Errorf("pg_cron on 8: %v %q", refusal, warn)
	}
	// pg_prewarm already in the list and another library added: a warning too.
	if refusal, warn = checkWorkerSlots(reg, []string{"pg_prewarm", "pgaudit"}, false, 8, "s1"); refusal != nil || warn == "" {
		t.Errorf("pg_prewarm already there: %v %q", refusal, warn)
	}
}

// The local check applies the rule before the scratch start; a value that cannot be read leaves the check as it was.
func TestPreloadSlotRuleOnTheServer(t *testing.T) {
	var logs bytes.Buffer
	o := &Ops{ServerHost: "s1", Log: slog.New(slog.NewTextHandler(&logs, nil))}
	o.maxWorkerProcessesOverride = func(context.Context) (int, error) { return 8, nil }
	err := o.preloadSlotRule(context.Background(), preloadOp{Effective: []string{"pg_prewarm"}, AddsPrewarm: true})
	if err == nil {
		t.Fatal("adding pg_prewarm on 8 slots was accepted")
	}
	if err := o.preloadSlotRule(context.Background(), preloadOp{Effective: []string{"pg_cron"}}); err != nil {
		t.Errorf("pg_cron on 8: %v", err)
	}
	if !strings.Contains(logs.String(), "worker slots") {
		t.Errorf("no warning in the log: %q", logs.String())
	}
	o.maxWorkerProcessesOverride = func(context.Context) (int, error) { return 0, errors.New("no instance") }
	if err := o.preloadSlotRule(context.Background(), preloadOp{Effective: []string{"pg_prewarm"}, AddsPrewarm: true}); err != nil {
		t.Errorf("an unreadable value refused: %v", err)
	}
	if err := o.preloadSlotRule(context.Background(), preloadOp{}); err != nil {
		t.Errorf("empty list: %v", err)
	}
}

// The registry entry: the library is preloadable, never needed, so removing it from the list is never blocked by an extension.
func TestPrewarmEntryNeverBlocksRemoval(t *testing.T) {
	e, ok := extregistry.Default().PreloadEntry("pg_prewarm")
	if !ok || e.NeedsPreload || e.WorkerSlots != 2 || e.PreloadRank != 40 {
		t.Fatalf("entry: %+v %v", e, ok)
	}
}

// The plan reports the shortage of worker slots as a blocker, with the same rule as the check (issue 77); the value is the one of the next start.
func TestPlanReportsWorkerSlotShortage(t *testing.T) {
	o := &Ops{ServerHost: "s1", Log: slog.New(slog.DiscardHandler)}
	o.maxWorkerProcessesOverride = func(context.Context) (int, error) { return 8, nil }
	bl := o.workerSlotBlockers(context.Background(), []string{"pg_prewarm"}, true)
	if len(bl) != 1 || bl[0].Code != blkWorkerSlots || !strings.Contains(bl[0].Reason, "at least 10") || bl[0].Objects[0] != "s1" {
		t.Fatalf("blockers: %+v", bl)
	}
	// the value that the same restart applies (a staged 16) is enough
	o.maxWorkerProcessesOverride = func(context.Context) (int, error) { return 16, nil }
	if bl := o.workerSlotBlockers(context.Background(), []string{"pg_prewarm"}, true); len(bl) != 0 {
		t.Fatalf("a staged 16 still blocks: %+v", bl)
	}
	// a change that does not add pg_prewarm has no blocker (the rule is a warning there)
	o.maxWorkerProcessesOverride = func(context.Context) (int, error) { return 8, nil }
	if bl := o.workerSlotBlockers(context.Background(), []string{"pg_cron"}, false); len(bl) != 0 {
		t.Fatalf("pg_cron: %+v", bl)
	}
	// a value that cannot be read is not a blocker
	o.maxWorkerProcessesOverride = func(context.Context) (int, error) { return 0, errors.New("no instance") }
	if bl := o.workerSlotBlockers(context.Background(), []string{"pg_prewarm"}, true); len(bl) != 0 {
		t.Fatalf("unreadable: %+v", bl)
	}
}
