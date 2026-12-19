// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package settings is the document backup.settings of the backup feature (design: backup-restore-phase22.md, section 7): its fields, ranges and defaults, the
// validation of the values against each other, the merge of a patch, and the per-server overrides. The switch (backup.enabled) and the pause (backup.paused) are
// rows of their own and are read by package catalog; they are not part of the document.
//
// The defaults are provisional: section 27 of the design measures them (the figures are written into the guide with the machine).
package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Compression values of the archive. The helper of this release writes none and gzip (the default is gzip, owner decision of 2026-12-01); lz4 and zstd are accepted by the document and
// need a codec that the module does not carry yet, see package archive.
const (
	CompressionNone = "none"
	CompressionLZ4  = "lz4"
	CompressionZstd = "zstd"
	CompressionGzip = "gzip"
)

// Backup source values.
const (
	SourceStandbyPreferred = "standbyPreferred"
	SourcePrimaryOnly      = "primaryOnly"
	SourceStandbyOnly      = "standbyOnly"
)

// Archive is the part "archive.*" of the document.
type Archive struct {
	Compression         string `json:"compression"`
	CompressionLevel    int    `json:"compressionLevel"`
	PushParallelism     int    `json:"pushParallelism"`
	AutoAbandonPercent  int    `json:"autoAbandonAtPercentOfWalDisk"`
	HelperDeadlineSecs  int    `json:"helperDeadlineSeconds"`
	TimeoutSeconds      int    `json:"timeoutSeconds"`
	BehindWarnSegments  int    `json:"behindWarnSegments"`
	BehindCritSegments  int    `json:"behindCriticalSegments"`
	BehindWarnPercent   int    `json:"behindWarnPercentOfWalDisk"`
	BehindCritPercent   int    `json:"behindCriticalPercentOfWalDisk"`
	WalAllowanceSegment int    `json:"walAllowanceSegments"`
}

// Alerts is the part "alerts.*".
type Alerts struct {
	NoVerifiedBackupDays int `json:"noVerifiedBackupDays"`
	KeySheetDays         int `json:"keySheetDays"`
}

// Backup is the part "backup.*".
type Backup struct {
	FallbackToFull           bool   `json:"fallbackToFull"`
	SwitchWalSeconds         int    `json:"switchWalSeconds"`
	EndSegmentDeadlineSecs   int    `json:"endSegmentDeadlineSeconds"`
	Source                   string `json:"source"`
	RateLimitMegabytesPerSec int    `json:"rateLimitMegabytesPerSecond"`
	MaxParallelGroups        int    `json:"maxParallelGroups"`
	CheckpointFast           bool   `json:"checkpointFast"`
	ControlFilesEnabled      bool   `json:"controlFilesEnabled"`
}

// RepositoryPart is the part "repository.*".
type RepositoryPart struct {
	FullPercentFree      int `json:"fullPercentFree"`
	HardFloorPercentFree int `json:"hardFloorPercentFree"`
}

// Probe is the part "probe.*".
type Probe struct {
	Megabytes int `json:"megabytes"`
}

// Verification is the part "verification.*".
type Verification struct {
	AmcheckRelations int `json:"amcheckRelations"`
	MaxGigabytes     int `json:"maxGigabytes"`
}

// Restore is the part "restore.*".
type Restore struct {
	AssumedReplayMegabytesPerSecond int  `json:"assumedReplayMegabytesPerSecond"`
	ScratchPerServer                int  `json:"scratchPerServer"`
	ScratchMemoryMegabytes          int  `json:"scratchMemoryMegabytes"`
	ScratchReservePercent           int  `json:"scratchReservePercent"`
	KeepScratchOnFailure            bool `json:"keepScratchOnFailure"`
}

// RestorePoints is the part "restorePoints.*".
type RestorePoints struct {
	WaitForMovesSeconds  int `json:"waitForMovesSeconds"`
	BarrierBudgetSeconds int `json:"barrierBudgetSeconds"`
}

// Summaries is the part "summaries.*" (wal_summary_keep_time).
type Summaries struct {
	KeepDays int `json:"keepDays"`
}

// Summarizer is the part "summarizer.*".
type Summarizer struct {
	BehindWarnSegments int `json:"behindWarnSegments"`
	BehindCritSegments int `json:"behindCriticalSegments"`
}

// RetentionSettings is the part "retention.*" that is a setting of the document (the rest of the policy is a row of backup_retention, see RetentionPolicy).
type RetentionSettings struct {
	KeepVerifiedDays    int `json:"keepVerifiedDays"`
	AbandonedBranchDays int `json:"abandonedBranchDays"`
}

// Barrier is the part "barrier.*" (the gate of the commit barrier, R-INT-3).
type Barrier struct {
	CapSecondsPerMinute int `json:"capSecondsPerMinute"`
}

// Settings is the document backup.settings.
type Settings struct {
	Archive       Archive           `json:"archive"`
	Alerts        Alerts            `json:"alerts"`
	Backup        Backup            `json:"backup"`
	Repository    RepositoryPart    `json:"repository"`
	Probe         Probe             `json:"probe"`
	Verification  Verification      `json:"verification"`
	Restore       Restore           `json:"restore"`
	RestorePoints RestorePoints     `json:"restorePoints"`
	Summaries     Summaries         `json:"summaries"`
	Summarizer    Summarizer        `json:"summarizer"`
	Retention     RetentionSettings `json:"retention"`
	Barrier       Barrier           `json:"barrier"`
}

// Defaults returns the document of a cluster that never changed a setting.
func Defaults() Settings {
	return Settings{
		Archive: Archive{Compression: CompressionGzip, CompressionLevel: 3, PushParallelism: 2, AutoAbandonPercent: 0, HelperDeadlineSecs: 120, TimeoutSeconds: 300,
			BehindWarnSegments: 8, BehindCritSegments: 64, BehindWarnPercent: 20, BehindCritPercent: 40, WalAllowanceSegment: 64},
		Alerts: Alerts{NoVerifiedBackupDays: 0, KeySheetDays: 90},
		Backup: Backup{FallbackToFull: true, SwitchWalSeconds: 30, EndSegmentDeadlineSecs: 900, Source: SourceStandbyPreferred, RateLimitMegabytesPerSec: 50,
			MaxParallelGroups: 1, CheckpointFast: false, ControlFilesEnabled: false},
		Repository:    RepositoryPart{FullPercentFree: 5, HardFloorPercentFree: 2},
		Probe:         Probe{Megabytes: 64},
		Verification:  Verification{AmcheckRelations: 20, MaxGigabytes: 0},
		Restore:       Restore{AssumedReplayMegabytesPerSecond: 20, ScratchPerServer: 1, ScratchMemoryMegabytes: 1024, ScratchReservePercent: 10},
		RestorePoints: RestorePoints{WaitForMovesSeconds: 300, BarrierBudgetSeconds: 10},
		Summaries:     Summaries{KeepDays: 14},
		Summarizer:    Summarizer{BehindWarnSegments: 8, BehindCritSegments: 64},
		Retention:     RetentionSettings{KeepVerifiedDays: 30, AbandonedBranchDays: 14},
		Barrier:       Barrier{CapSecondsPerMinute: 15},
	}
}

// Problem is one refused value: Field is the dotted name of the setting, Reason says why.
type Problem struct{ Field, Reason string }

// ValidationError lists every refused value of a document, in the order of the fields.
type ValidationError struct{ Problems []Problem }

func (e *ValidationError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = p.Field + ": " + p.Reason
	}
	return "invalid backup settings: " + strings.Join(parts, "; ")
}

type checker struct{ problems []Problem }

func (c *checker) add(field, reason string) { c.problems = append(c.problems, Problem{field, reason}) }

func (c *checker) rng(field string, v, lo, hi int) {
	if v < lo || v > hi {
		c.add(field, fmt.Sprintf("%d is outside %d..%d", v, lo, hi))
	}
}

// rngOrOff checks a value that is 0 (off) or in lo..hi.
func (c *checker) rngOrOff(field string, v, lo, hi int) {
	if v != 0 && (v < lo || v > hi) {
		c.add(field, fmt.Sprintf("%d is not 0 (off) or in %d..%d", v, lo, hi))
	}
}

func (c *checker) oneOf(field, v string, allowed ...string) {
	for _, a := range allowed {
		if v == a {
			return
		}
	}
	c.add(field, fmt.Sprintf("%q is not one of %s", v, strings.Join(allowed, ", ")))
}

// Validate checks every range of section 7 and the values against each other (a critical level above the warning; the automatic exit above the critical alert's
// level). It returns a *ValidationError that lists every problem, or nil.
func (s Settings) Validate() error {
	var c checker
	a := s.Archive
	c.oneOf("archive.compression", a.Compression, CompressionNone, CompressionLZ4, CompressionZstd, CompressionGzip)
	c.rng("archive.compressionLevel", a.CompressionLevel, 1, 19)
	c.rng("archive.pushParallelism", a.PushParallelism, 1, 8)
	if a.AutoAbandonPercent != 0 {
		c.rng("archive.autoAbandonAtPercentOfWalDisk", a.AutoAbandonPercent, 50, 95)
	}
	c.rng("archive.helperDeadlineSeconds", a.HelperDeadlineSecs, 10, 3600)
	if a.TimeoutSeconds != 0 {
		c.rng("archive.timeoutSeconds", a.TimeoutSeconds, 30, 3600)
	}
	c.rng("archive.behindWarnSegments", a.BehindWarnSegments, 1, 10000)
	c.rng("archive.behindCriticalSegments", a.BehindCritSegments, 1, 10000)
	c.rng("archive.behindWarnPercentOfWalDisk", a.BehindWarnPercent, 1, 99)
	c.rng("archive.behindCriticalPercentOfWalDisk", a.BehindCritPercent, 1, 99)
	c.rng("archive.walAllowanceSegments", a.WalAllowanceSegment, 1, 100000)
	if a.BehindCritSegments <= a.BehindWarnSegments {
		c.add("archive.behindCriticalSegments", "must be above archive.behindWarnSegments")
	}
	if a.BehindCritPercent <= a.BehindWarnPercent {
		c.add("archive.behindCriticalPercentOfWalDisk", "must be above archive.behindWarnPercentOfWalDisk")
	}
	if a.AutoAbandonPercent != 0 && a.AutoAbandonPercent <= a.BehindCritPercent {
		c.add("archive.autoAbandonAtPercentOfWalDisk", "must be above archive.behindCriticalPercentOfWalDisk: the automatic exit comes after the critical alert")
	}
	c.rngOrOff("alerts.noVerifiedBackupDays", s.Alerts.NoVerifiedBackupDays, 1, 365)
	c.rng("alerts.keySheetDays", s.Alerts.KeySheetDays, 7, 365)
	b := s.Backup
	c.rng("backup.switchWalSeconds", b.SwitchWalSeconds, 5, 600)
	c.rng("backup.endSegmentDeadlineSeconds", b.EndSegmentDeadlineSecs, 60, 86400)
	c.oneOf("backup.source", b.Source, SourceStandbyPreferred, SourcePrimaryOnly, SourceStandbyOnly)
	c.rngOrOff("backup.rateLimitMegabytesPerSecond", b.RateLimitMegabytesPerSec, 1, 10000)
	c.rng("backup.maxParallelGroups", b.MaxParallelGroups, 1, 16)
	if b.SwitchWalSeconds >= b.EndSegmentDeadlineSecs {
		c.add("backup.switchWalSeconds", "must be below backup.endSegmentDeadlineSeconds")
	}
	c.rng("repository.fullPercentFree", s.Repository.FullPercentFree, 1, 50)
	c.rng("repository.hardFloorPercentFree", s.Repository.HardFloorPercentFree, 1, 20)
	if s.Repository.HardFloorPercentFree >= s.Repository.FullPercentFree {
		c.add("repository.hardFloorPercentFree", "must be below repository.fullPercentFree")
	}
	c.rng("probe.megabytes", s.Probe.Megabytes, 1, 1024)
	c.rng("verification.amcheckRelations", s.Verification.AmcheckRelations, 0, 1000)
	c.rng("verification.maxGigabytes", s.Verification.MaxGigabytes, 0, 100000)
	r := s.Restore
	c.rng("restore.assumedReplayMegabytesPerSecond", r.AssumedReplayMegabytesPerSecond, 1, 10000)
	c.rng("restore.scratchPerServer", r.ScratchPerServer, 1, 4)
	c.rng("restore.scratchMemoryMegabytes", r.ScratchMemoryMegabytes, 128, 65536)
	c.rng("restore.scratchReservePercent", r.ScratchReservePercent, 5, 50)
	c.rng("restorePoints.waitForMovesSeconds", s.RestorePoints.WaitForMovesSeconds, 0, 3600)
	c.rng("restorePoints.barrierBudgetSeconds", s.RestorePoints.BarrierBudgetSeconds, 1, 120)
	c.rng("summaries.keepDays", s.Summaries.KeepDays, 1, 90)
	c.rng("summarizer.behindWarnSegments", s.Summarizer.BehindWarnSegments, 1, 10000)
	c.rng("summarizer.behindCriticalSegments", s.Summarizer.BehindCritSegments, 1, 10000)
	if s.Summarizer.BehindCritSegments <= s.Summarizer.BehindWarnSegments {
		c.add("summarizer.behindCriticalSegments", "must be above summarizer.behindWarnSegments")
	}
	c.rng("retention.keepVerifiedDays", s.Retention.KeepVerifiedDays, 1, 365)
	c.rng("retention.abandonedBranchDays", s.Retention.AbandonedBranchDays, 1, 365)
	c.rng("barrier.capSecondsPerMinute", s.Barrier.CapSecondsPerMinute, 1, 60)
	if s.RestorePoints.BarrierBudgetSeconds > s.Barrier.CapSecondsPerMinute {
		c.add("restorePoints.barrierBudgetSeconds", "must not exceed barrier.capSecondsPerMinute: a single hold could never be granted")
	}
	if len(c.problems) == 0 {
		return nil
	}
	return &ValidationError{Problems: c.problems}
}

// ErrUnknownField is returned for a field the document does not have.
var ErrUnknownField = errors.New("unknown setting")

// Merge applies a patch (a JSON object with the fields to change, nested as the document is) to base and validates the result. A field that the document does not
// have is refused (a typing error must not be taken for a change that was made), and so is a value of the wrong type. base is not changed.
func Merge(base Settings, patch []byte) (Settings, error) {
	out := base
	dec := json.NewDecoder(bytes.NewReader(patch))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		if strings.Contains(err.Error(), "unknown field") {
			return base, fmt.Errorf("%w: %s", ErrUnknownField, strings.TrimPrefix(err.Error(), "json: unknown field "))
		}
		return base, fmt.Errorf("settings patch: %w", err)
	}
	if dec.More() {
		return base, errors.New("settings patch: more than one JSON value")
	}
	if err := out.Validate(); err != nil {
		return base, err
	}
	return out, nil
}

// Marshal returns the stored form of the document (the value of the row backup.settings).
func (s Settings) Marshal() ([]byte, error) { return json.Marshal(s) }

// Parse reads a stored document: a missing field takes its default (a document written by an older version stays valid when a setting is added), an unknown field
// is refused, and the result is validated.
func Parse(stored []byte) (Settings, error) {
	if len(bytes.TrimSpace(stored)) == 0 {
		return Defaults(), nil
	}
	return Merge(Defaults(), stored)
}

// ParseUnvalidated reads a stored document as strictly as Parse (a missing field takes its default; an unknown name, a value of the wrong type or a second JSON value
// is an error) but does not validate the values. It is the start of the repair of a document that Parse refused only because a value is out of its range or two values
// disagree: every value of the document is read, none is dropped or replaced by a default on the way, and the caller validates the result after the patch.
func ParseUnvalidated(stored []byte) (Settings, error) {
	out := Defaults()
	if len(bytes.TrimSpace(stored)) == 0 {
		return out, nil
	}
	dec := json.NewDecoder(bytes.NewReader(stored))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return Defaults(), fmt.Errorf("stored settings: %w", err)
	}
	if dec.More() {
		return Defaults(), errors.New("stored settings: more than one JSON value")
	}
	return out, nil
}

// ServerOverride is the per-server override of the settings that have the level "server" (section 7); a nil field means "the cluster value". The document of a
// server is stored by the catalogue, and a null in a PUT removes the override.
type ServerOverride struct {
	PushParallelism        *int `json:"pushParallelism,omitempty"`
	AutoAbandonPercent     *int `json:"autoAbandonAtPercentOfWalDisk,omitempty"`
	HelperDeadlineSecs     *int `json:"helperDeadlineSeconds,omitempty"`
	RateLimitMBps          *int `json:"rateLimitMegabytesPerSecond,omitempty"`
	AssumedReplayMBps      *int `json:"assumedReplayMegabytesPerSecond,omitempty"`
	ScratchPerServer       *int `json:"scratchPerServer,omitempty"`
	ScratchMemoryMegabytes *int `json:"scratchMemoryMegabytes,omitempty"`
	ScratchReservePercent  *int `json:"scratchReservePercent,omitempty"`
	MaxGigabytes           *int `json:"verificationMaxGigabytes,omitempty"`
}

// Apply returns the cluster settings with the override of one server laid over them, validated as a whole.
func (o ServerOverride) Apply(base Settings) (Settings, error) {
	s := base
	set := func(dst *int, v *int) {
		if v != nil {
			*dst = *v
		}
	}
	set(&s.Archive.PushParallelism, o.PushParallelism)
	set(&s.Archive.AutoAbandonPercent, o.AutoAbandonPercent)
	set(&s.Archive.HelperDeadlineSecs, o.HelperDeadlineSecs)
	set(&s.Backup.RateLimitMegabytesPerSec, o.RateLimitMBps)
	set(&s.Restore.AssumedReplayMegabytesPerSecond, o.AssumedReplayMBps)
	set(&s.Restore.ScratchPerServer, o.ScratchPerServer)
	set(&s.Restore.ScratchMemoryMegabytes, o.ScratchMemoryMegabytes)
	set(&s.Restore.ScratchReservePercent, o.ScratchReservePercent)
	set(&s.Verification.MaxGigabytes, o.MaxGigabytes)
	if err := s.Validate(); err != nil {
		return base, err
	}
	return s, nil
}

// RetentionPolicy is the policy of a repository (the row of backup_retention): section 6.1 names the fields and section 7 the defaults.
type RetentionPolicy struct {
	FullCount           int `json:"fullCount"`
	FullDays            int `json:"fullDays"`
	IncrementalPerFull  int `json:"incrementalPerFull"`
	ArchiveDays         int `json:"archiveDays"`
	KeepRestorePoints   int `json:"keepRestorePoints"`
	KeepVerifiedDays    int `json:"keepVerifiedDays"`
	AbandonedBranchDays int `json:"abandonedBranchDays"`
}

// DefaultRetention is the policy of a repository with none of its own: two fulls, fourteen days, six incrementals per full, and the archive follows the oldest
// backup that is kept (ArchiveDays 0).
func DefaultRetention() RetentionPolicy {
	return RetentionPolicy{FullCount: 2, FullDays: 14, IncrementalPerFull: 6, ArchiveDays: 0, KeepRestorePoints: 0, KeepVerifiedDays: 30, AbandonedBranchDays: 14}
}

// Validate checks that the policy keeps at least one full backup.
func (p RetentionPolicy) Validate() error {
	var c checker
	c.rng("retention.fullCount", p.FullCount, 1, 1000)
	c.rng("retention.fullDays", p.FullDays, 1, 3650)
	c.rng("retention.incrementalPerFull", p.IncrementalPerFull, 0, 1000)
	c.rng("retention.archiveDays", p.ArchiveDays, 0, 3650)
	c.rng("retention.keepRestorePoints", p.KeepRestorePoints, 0, 100000)
	c.rng("retention.keepVerifiedDays", p.KeepVerifiedDays, 1, 365)
	c.rng("retention.abandonedBranchDays", p.AbandonedBranchDays, 1, 365)
	if len(c.problems) == 0 {
		return nil
	}
	return &ValidationError{Problems: c.problems}
}

// Names returns the dotted names of every setting of the document, sorted: the list the contract and the console read.
func Names() []string {
	b, _ := json.Marshal(Defaults())
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	var out []string
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		if o, ok := v.(map[string]any); ok {
			for k, x := range o {
				walk(join(prefix, k), x)
			}
			return
		}
		out = append(out, prefix)
	}
	walk("", m)
	sort.Strings(out)
	return out
}

func join(prefix, k string) string {
	if prefix == "" {
		return k
	}
	return prefix + "." + k
}

// ServerSettingNames are the settings that an administrator may override for one server (design 7: the rate, the parallelism, the scratch memory and the reserve). The other
// settings of the level "server" stay the cluster's value on every server.
var ServerSettingNames = []string{"pushParallelism", "rateLimitMegabytesPerSecond", "scratchMemoryMegabytes", "scratchReservePercent"}

// ErrServerSetting is the refusal of a PUT of the settings of one server: a name that may not be overridden, or a value that is not a whole number or null.
var ErrServerSetting = errors.New("server settings")

// slot returns the field of an override that a name stands for.
func (o *ServerOverride) slot(name string) **int {
	switch name {
	case "pushParallelism":
		return &o.PushParallelism
	case "rateLimitMegabytesPerSecond":
		return &o.RateLimitMBps
	case "scratchMemoryMegabytes":
		return &o.ScratchMemoryMegabytes
	case "scratchReservePercent":
		return &o.ScratchReservePercent
	}
	return nil
}

// Empty says whether the override changes nothing.
func (o ServerOverride) Empty() bool { return o == ServerOverride{} }

// MergeServer lays a PUT body over the override that is stored for a server: a name with a number sets that value, a name with null removes it (the cluster value applies again),
// a name that is not left out stays as it was. The result is validated against the cluster settings as a whole. A name that may not be overridden is ErrServerSetting.
func MergeServer(cur ServerOverride, patch []byte, base Settings) (ServerOverride, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(patch, &raw); err != nil || raw == nil {
		return cur, fmt.Errorf("%w: the body is not a JSON object", ErrServerSetting)
	}
	out := cur
	names := make([]string, 0, len(raw))
	for n := range raw {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		dst := out.slot(n)
		if dst == nil {
			return cur, fmt.Errorf("%w: %q cannot be set for one server", ErrServerSetting, n)
		}
		v := bytes.TrimSpace(raw[n])
		if string(v) == "null" {
			*dst = nil
			continue
		}
		var x int
		if err := json.Unmarshal(v, &x); err != nil {
			return cur, fmt.Errorf("%w: %q is not a whole number or null", ErrServerSetting, n)
		}
		*dst = &x
	}
	if _, err := out.Apply(base); err != nil {
		return cur, err
	}
	return out, nil
}
