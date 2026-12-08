// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package settings

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestDefaultsAreValid(t *testing.T) {
	if err := Defaults().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := DefaultRetention().Validate(); err != nil {
		t.Fatal(err)
	}
}

// The defaults of section 7 of the design, one by one: a change of a default is a decision, not a side effect.
func TestDefaultsAreTheDocumentedOnes(t *testing.T) {
	d := Defaults()
	checks := []struct {
		name      string
		got, want any
	}{
		{"archive.compression (owner, 2026-12-01: gzip)", d.Archive.Compression, "gzip"},
		{"archive.compressionLevel", d.Archive.CompressionLevel, 3},
		{"archive.pushParallelism", d.Archive.PushParallelism, 2},
		{"archive.autoAbandonAtPercentOfWalDisk (B-k: off)", d.Archive.AutoAbandonPercent, 0},
		{"archive.helperDeadlineSeconds", d.Archive.HelperDeadlineSecs, 120},
		{"archive.timeoutSeconds (B-m: 300)", d.Archive.TimeoutSeconds, 300},
		{"alerts.noVerifiedBackupDays (B-i: off)", d.Alerts.NoVerifiedBackupDays, 0},
		{"alerts.keySheetDays", d.Alerts.KeySheetDays, 90},
		{"backup.fallbackToFull", d.Backup.FallbackToFull, true},
		{"backup.switchWalSeconds", d.Backup.SwitchWalSeconds, 30},
		{"backup.endSegmentDeadlineSeconds", d.Backup.EndSegmentDeadlineSecs, 900},
		{"backup.source", d.Backup.Source, "standbyPreferred"},
		{"backup.rateLimitMegabytesPerSecond", d.Backup.RateLimitMegabytesPerSec, 50},
		{"backup.maxParallelGroups", d.Backup.MaxParallelGroups, 1},
		{"backup.checkpointFast", d.Backup.CheckpointFast, false},
		{"archive.behindWarnSegments", d.Archive.BehindWarnSegments, 8},
		{"archive.behindCriticalSegments", d.Archive.BehindCritSegments, 64},
		{"archive.behindWarnPercentOfWalDisk", d.Archive.BehindWarnPercent, 20},
		{"archive.behindCriticalPercentOfWalDisk", d.Archive.BehindCritPercent, 40},
		{"archive.walAllowanceSegments", d.Archive.WalAllowanceSegment, 64},
		{"summaries.keepDays", d.Summaries.KeepDays, 14},
		{"repository.fullPercentFree", d.Repository.FullPercentFree, 5},
		{"repository.hardFloorPercentFree", d.Repository.HardFloorPercentFree, 2},
		{"probe.megabytes", d.Probe.Megabytes, 64},
		{"verification.amcheckRelations", d.Verification.AmcheckRelations, 20},
		{"restore.scratchPerServer", d.Restore.ScratchPerServer, 1},
		{"restore.scratchMemoryMegabytes", d.Restore.ScratchMemoryMegabytes, 1024},
		{"restore.scratchReservePercent", d.Restore.ScratchReservePercent, 10},
		{"restorePoints.waitForMovesSeconds", d.RestorePoints.WaitForMovesSeconds, 300},
		{"restorePoints.barrierBudgetSeconds", d.RestorePoints.BarrierBudgetSeconds, 10},
		{"barrier.capSecondsPerMinute (R-INT-3)", d.Barrier.CapSecondsPerMinute, 15},
		{"retention.keepVerifiedDays", d.Retention.KeepVerifiedDays, 30},
		{"retention.abandonedBranchDays", d.Retention.AbandonedBranchDays, 14},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if r := DefaultRetention(); r.FullCount != 2 || r.FullDays != 14 || r.IncrementalPerFull != 6 {
		t.Errorf("%+v", r)
	}
}

func problemFields(err error) string {
	var v *ValidationError
	if !errors.As(err, &v) {
		return ""
	}
	var f []string
	for _, p := range v.Problems {
		f = append(f, p.Field)
	}
	return strings.Join(f, ",")
}

func TestRanges(t *testing.T) {
	cases := []struct {
		name  string
		patch string
		bad   string // the field that is refused, "" when the patch is valid
	}{
		{"compression", `{"archive":{"compression":"bzip2"}}`, "archive.compression"},
		{"compression none", `{"archive":{"compression":"none"}}`, ""},
		{"level 0", `{"archive":{"compressionLevel":0}}`, "archive.compressionLevel"},
		{"level 20", `{"archive":{"compressionLevel":20}}`, "archive.compressionLevel"},
		{"parallelism 9", `{"archive":{"pushParallelism":9}}`, "archive.pushParallelism"},
		{"auto abandon 49", `{"archive":{"autoAbandonAtPercentOfWalDisk":49}}`, "archive.autoAbandonAtPercentOfWalDisk"},
		{"auto abandon 96", `{"archive":{"autoAbandonAtPercentOfWalDisk":96}}`, "archive.autoAbandonAtPercentOfWalDisk"},
		{"auto abandon 80 (above the critical 40)", `{"archive":{"autoAbandonAtPercentOfWalDisk":80}}`, ""},
		{"auto abandon 50 with critical 60", `{"archive":{"autoAbandonAtPercentOfWalDisk":50,"behindCriticalPercentOfWalDisk":60}}`, "archive.autoAbandonAtPercentOfWalDisk"},
		{"deadline 9", `{"archive":{"helperDeadlineSeconds":9}}`, "archive.helperDeadlineSeconds"},
		{"archive timeout 0 is off", `{"archive":{"timeoutSeconds":0}}`, ""},
		{"archive timeout 29", `{"archive":{"timeoutSeconds":29}}`, "archive.timeoutSeconds"},
		{"archive timeout 3601", `{"archive":{"timeoutSeconds":3601}}`, "archive.timeoutSeconds"},
		{"critical below warn", `{"archive":{"behindWarnSegments":10,"behindCriticalSegments":10}}`, "archive.behindCriticalSegments"},
		{"critical percent below warn", `{"archive":{"behindWarnPercentOfWalDisk":50}}`, "archive.behindCriticalPercentOfWalDisk"},
		{"no verified days 0", `{"alerts":{"noVerifiedBackupDays":0}}`, ""},
		{"no verified days 366", `{"alerts":{"noVerifiedBackupDays":366}}`, "alerts.noVerifiedBackupDays"},
		{"no verified days -1", `{"alerts":{"noVerifiedBackupDays":-1}}`, "alerts.noVerifiedBackupDays"},
		{"key sheet 6", `{"alerts":{"keySheetDays":6}}`, "alerts.keySheetDays"},
		{"source", `{"backup":{"source":"anywhere"}}`, "backup.source"},
		{"rate 0 is none", `{"backup":{"rateLimitMegabytesPerSecond":0}}`, ""},
		{"rate 10001", `{"backup":{"rateLimitMegabytesPerSecond":10001}}`, "backup.rateLimitMegabytesPerSecond"},
		{"switch above the deadline", `{"backup":{"switchWalSeconds":600,"endSegmentDeadlineSeconds":600}}`, "backup.switchWalSeconds"},
		{"switch 4", `{"backup":{"switchWalSeconds":4}}`, "backup.switchWalSeconds"},
		{"deadline 59", `{"backup":{"endSegmentDeadlineSeconds":59}}`, "backup.endSegmentDeadlineSeconds"},
		{"groups 17", `{"backup":{"maxParallelGroups":17}}`, "backup.maxParallelGroups"},
		{"full percent 51", `{"repository":{"fullPercentFree":51}}`, "repository.fullPercentFree"},
		{"floor above full", `{"repository":{"hardFloorPercentFree":6}}`, "repository.hardFloorPercentFree"},
		{"probe 0", `{"probe":{"megabytes":0}}`, "probe.megabytes"},
		{"probe 1025", `{"probe":{"megabytes":1025}}`, "probe.megabytes"},
		{"amcheck 1001", `{"verification":{"amcheckRelations":1001}}`, "verification.amcheckRelations"},
		{"replay 0", `{"restore":{"assumedReplayMegabytesPerSecond":0}}`, "restore.assumedReplayMegabytesPerSecond"},
		{"scratch 5", `{"restore":{"scratchPerServer":5}}`, "restore.scratchPerServer"},
		{"scratch memory 127", `{"restore":{"scratchMemoryMegabytes":127}}`, "restore.scratchMemoryMegabytes"},
		{"reserve 4", `{"restore":{"scratchReservePercent":4}}`, "restore.scratchReservePercent"},
		{"wait for moves 3601", `{"restorePoints":{"waitForMovesSeconds":3601}}`, "restorePoints.waitForMovesSeconds"},
		{"budget 0", `{"restorePoints":{"barrierBudgetSeconds":0}}`, "restorePoints.barrierBudgetSeconds"},
		{"budget above the cap", `{"restorePoints":{"barrierBudgetSeconds":20}}`, "restorePoints.barrierBudgetSeconds"},
		{"budget and cap raised together", `{"restorePoints":{"barrierBudgetSeconds":20},"barrier":{"capSecondsPerMinute":30}}`, ""},
		{"cap 61", `{"barrier":{"capSecondsPerMinute":61}}`, "barrier.capSecondsPerMinute"},
		{"keep days 91", `{"summaries":{"keepDays":91}}`, "summaries.keepDays"},
		{"summarizer critical below warn", `{"summarizer":{"behindCriticalSegments":4}}`, "summarizer.behindCriticalSegments"},
		{"keep verified 0", `{"retention":{"keepVerifiedDays":0}}`, "retention.keepVerifiedDays"},
		{"abandoned branch 366", `{"retention":{"abandonedBranchDays":366}}`, "retention.abandonedBranchDays"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Merge(Defaults(), []byte(c.patch))
			if c.bad == "" {
				if err != nil {
					t.Fatalf("a valid patch was refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(problemFields(err), c.bad) {
				t.Fatalf("refused fields %q, want %s (%v)", problemFields(err), c.bad, err)
			}
			if got != Defaults() {
				t.Fatal("a refused patch changed the document")
			}
		})
	}
}

func TestMergeKeepsWhatThePatchDoesNotName(t *testing.T) {
	base := Defaults()
	got, err := Merge(base, []byte(`{"archive":{"timeoutSeconds":600},"backup":{"fallbackToFull":false}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := base
	want.Archive.TimeoutSeconds = 600
	want.Backup.FallbackToFull = false
	if got != want {
		t.Fatalf("%+v", got)
	}
}

func TestMergeRefusesUnknownFieldsTypesAndTrailingText(t *testing.T) {
	for _, p := range []string{`{"archive":{"timeoutSecond":600}}`, `{"nothing":1}`, `{"archive":{"timeoutSeconds":"300"}}`, `{"archive":{"timeoutSeconds":300.5}}`, `[]`, `{`, `{} {}`, `null x`} {
		if _, err := Merge(Defaults(), []byte(p)); err == nil {
			t.Errorf("patch %s was accepted", p)
		}
	}
	if _, err := Merge(Defaults(), []byte(`{"nothing":1}`)); !errors.Is(err, ErrUnknownField) {
		t.Error("an unknown field is not ErrUnknownField")
	}
	if _, err := Merge(Defaults(), []byte(`{}`)); err != nil {
		t.Errorf("an empty patch: %v", err)
	}
}

func TestParseOfAStoredDocument(t *testing.T) {
	if s, err := Parse(nil); err != nil || s != Defaults() {
		t.Fatalf("an empty row: %v", err)
	}
	// a document of an older version lacks a setting: it takes its default
	if s, err := Parse([]byte(`{"archive":{"timeoutSeconds":120}}`)); err != nil || s.Archive.TimeoutSeconds != 120 || s.Barrier.CapSecondsPerMinute != 15 {
		t.Fatalf("%+v %v", s, err)
	}
	b, _ := Defaults().Marshal()
	if s, err := Parse(b); err != nil || s != Defaults() {
		t.Fatalf("the round trip: %v", err)
	}
	if _, err := Parse([]byte(`{"archive":{"timeoutSeconds":5}}`)); err == nil {
		t.Fatal("a stored document that does not validate was accepted")
	}
}

func TestServerOverride(t *testing.T) {
	base := Defaults()
	seven, big := 7, 5000
	got, err := ServerOverride{PushParallelism: &seven, RateLimitMBps: &big}.Apply(base)
	if err != nil || got.Archive.PushParallelism != 7 || got.Backup.RateLimitMegabytesPerSec != 5000 || got.Archive.TimeoutSeconds != base.Archive.TimeoutSeconds {
		t.Fatalf("%+v %v", got, err)
	}
	nine := 9
	if _, err := (ServerOverride{PushParallelism: &nine}).Apply(base); err == nil {
		t.Fatal("an override outside the range")
	}
	fifty := 55
	if _, err := (ServerOverride{AutoAbandonPercent: &fifty}).Apply(base); err != nil {
		t.Fatalf("an override above the critical level: %v", err)
	}
	thirty := 55
	crit := Defaults()
	crit.Archive.BehindCritPercent = 60
	if _, err := (ServerOverride{AutoAbandonPercent: &thirty}).Apply(crit); err == nil {
		t.Fatal("an automatic exit below the critical level of the cluster")
	}
	if got, err := (ServerOverride{}).Apply(base); err != nil || got != base {
		t.Fatal("an empty override changes nothing")
	}
}

func TestRetentionKeepsAtLeastOneFull(t *testing.T) {
	p := DefaultRetention()
	p.FullCount = 0
	if err := p.Validate(); err == nil || !strings.Contains(problemFields(err), "retention.fullCount") {
		t.Fatalf("a policy that keeps no full backup: %v", err)
	}
	p = DefaultRetention()
	p.IncrementalPerFull = 0 // no incrementals is a valid policy
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestNamesListEverySetting(t *testing.T) {
	names := Names()
	if len(names) < 35 {
		t.Fatalf("%d names", len(names))
	}
	var seen = map[string]bool{}
	for _, n := range names {
		if seen[n] || !strings.Contains(n, ".") {
			t.Errorf("name %q", n)
		}
		seen[n] = true
	}
	for _, must := range []string{"archive.timeoutSeconds", "barrier.capSecondsPerMinute", "alerts.noVerifiedBackupDays", "summaries.keepDays", "restorePoints.barrierBudgetSeconds"} {
		if !seen[must] {
			t.Errorf("%s is not listed", must)
		}
	}
	// the document marshals to exactly these names
	b, _ := json.Marshal(Defaults())
	var m map[string]map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, g := range m {
		n += len(g)
	}
	if n != len(names) {
		t.Fatalf("%d fields and %d names", n, len(names))
	}
}

// A PUT of the settings of one server: a number sets, null removes, a name that is left out stays; only the four settings of the design can be overridden; the result is
// validated against the settings of the cluster.
func TestMergeServer(t *testing.T) {
	base := Defaults()
	got, err := MergeServer(ServerOverride{}, []byte(`{"pushParallelism":6,"rateLimitMegabytesPerSecond":0}`), base)
	if err != nil || got.PushParallelism == nil || *got.PushParallelism != 6 || got.RateLimitMBps == nil || *got.RateLimitMBps != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	// 0 is a value (no limit on this server), and a name that is left out stays
	got, err = MergeServer(got, []byte(`{"scratchReservePercent":25}`), base)
	if err != nil || got.PushParallelism == nil || *got.PushParallelism != 6 || got.ScratchReservePercent == nil || *got.ScratchReservePercent != 25 {
		t.Fatalf("%+v %v", got, err)
	}
	// null removes one; the last one removed leaves an override that is empty
	got, err = MergeServer(got, []byte(`{"pushParallelism":null,"rateLimitMegabytesPerSecond":null,"scratchReservePercent":null}`), base)
	if err != nil || !got.Empty() {
		t.Fatalf("%+v %v", got, err)
	}
	for name, body := range map[string]string{
		"a setting that cannot be overridden": `{"helperDeadlineSeconds":30}`,
		"a made-up name":                      `{"bogus":1}`,
		"not a number":                        `{"scratchMemoryMegabytes":"big"}`,
		"a fraction":                          `{"pushParallelism":2.5}`,
		"above the range":                     `{"pushParallelism":9}`,
		"below the range":                     `{"scratchReservePercent":1}`,
		"not an object":                       `[1]`,
		"null":                                `null`,
	} {
		cur := ServerOverride{}
		one := 3
		cur.PushParallelism = &one
		next, err := MergeServer(cur, []byte(body), base)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
		if next != cur {
			t.Errorf("%s: the override changed on a refusal", name)
		}
	}
	if _, err := MergeServer(ServerOverride{}, []byte(`{"helperDeadlineSeconds":30}`), base); !errors.Is(err, ErrServerSetting) {
		t.Errorf("the refusal of a name is not ErrServerSetting: %v", err)
	}
}
