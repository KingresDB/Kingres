// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package warmup is the control-plane side of Warm-up (phase 20, design memory-warmup-phase20.md): the settings document and its
// switches, the policy store and, in later increments, the planner, the supervisor and the keeper.
//
// Rule 1 of the design: off means nothing. The switches are never copied into a process-wide variable. Every decision reads the
// document "warmup" of kingres_cp.cluster_setting at the moment it decides (Reader.Read), and the answer has three values: on, off, and
// unreadable. A read that fails is not "off": nothing new is started, but nothing is stopped or closed either.
package warmup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// SettingKey is the key of the document in kingres_cp.cluster_setting.
const SettingKey = "warmup"

// Part is one switch of the feature besides the master switch.
type Part string

// The parts. The master switch is checked for every part; WalMove is separate in one more way (switching the master on never
// switches it on, and a move needs both).
const (
	// PartMaster stands for the master switch alone (an operation that needs no part of its own).
	PartMaster      Part = "enabled"
	PartManual      Part = "manual"
	PartAutoPrewarm Part = "autoPrewarm"
	PartKeeper      Part = "keeper"
	PartAdvice      Part = "advice"
	PartProfiles    Part = "profiles"
	PartWalMove     Part = "walMove"
)

// Parts lists every part, in the order of the contract.
var Parts = []Part{PartManual, PartAutoPrewarm, PartKeeper, PartAdvice, PartProfiles, PartWalMove}

// Switch is a bare switch.
type Switch struct {
	Enabled bool `json:"enabled"`
}

// AutoPrewarm is the member "autoPrewarm".
type AutoPrewarm struct {
	Enabled         bool `json:"enabled"`
	StopWaitSeconds int  `json:"stopWaitSeconds"`
}

// KeeperEvents are the events that bring a pass forward.
type KeeperEvents struct {
	Start        bool `json:"start"`
	Promotion    bool `json:"promotion"`
	MoveEnd      bool `json:"moveEnd"`
	NewPartition bool `json:"newPartition"`
}

// Keeper is the member "keeper".
type Keeper struct {
	Enabled                   bool         `json:"enabled"`
	IntervalSeconds           int          `json:"intervalSeconds"`
	ProbeSeconds              int          `json:"probeSeconds"`
	MaxPassMinutes            int          `json:"maxPassMinutes"`
	AfterStartDelaySeconds    int          `json:"afterStartDelaySeconds"`
	BufferReadIntervalSeconds int          `json:"bufferReadIntervalSeconds"`
	BufferReadSecondsPerGiB   int          `json:"bufferReadSecondsPerGiB"`
	BufferReadTimeoutSeconds  int          `json:"bufferReadTimeoutSeconds"`
	LossCheckSeconds          int          `json:"lossCheckSeconds"`
	LossTriggerPercent        int          `json:"lossTriggerPercent"`
	MaxRewarmMegabytesPerHour int          `json:"maxRewarmMegabytesPerHour"`
	WarmSyncApplyStandbys     bool         `json:"warmSyncApplyStandbys"`
	Events                    KeeperEvents `json:"events"`
	WarmStandbys              bool         `json:"warmStandbys"`
	HysteresisPercent         int          `json:"hysteresisPercent"`
	MaxFailureBackoffMinutes  int          `json:"maxFailureBackoffMinutes"`
}

// WalMove is the member "walMove".
type WalMove struct {
	Enabled         bool `json:"enabled"`
	StopWaitMinutes int  `json:"stopWaitMinutes"`
	OrphanMinutes   int  `json:"orphanMinutes"`
}

// Window is a time of day, as the windows of the rebalance (from later than to wraps over midnight).
type Window struct {
	From     string `json:"from"`
	To       string `json:"to"`
	TimeZone string `json:"timeZone"`
}

// Limits is the member "limits".
type Limits struct {
	ReadLimitMegabytesPerSecond int      `json:"readLimitMegabytesPerSecond"`
	ChunkBlocks                 int      `json:"chunkBlocks"`
	ChunkTargetMillis           int      `json:"chunkTargetMillis"`
	ChunkStatementTimeoutMs     int      `json:"chunkStatementTimeoutMs"`
	LockTimeoutMs               int      `json:"lockTimeoutMs"`
	SliceMillis                 int      `json:"sliceMillis"`
	MaxStandbyLagBytes          *int64   `json:"maxStandbyLagBytes"`
	MaxReplayDelayMillis        int      `json:"maxReplayDelayMillis"`
	MaxRelationsPerPolicy       int      `json:"maxRelationsPerPolicy"`
	Hours                       []Window `json:"hours"`
	MaxWaitMinutes              int      `json:"maxWaitMinutes"`
	MaxPauseMinutes             int      `json:"maxPauseMinutes"`
}

// Budget is the member "budget".
type Budget struct {
	BudgetPercent              int `json:"budgetPercent"`
	ServerMemoryCeilingPercent int `json:"serverMemoryCeilingPercent"`
	OSReservePercent           int `json:"osReservePercent"`
	BackendWorkMemFactor       int `json:"backendWorkMemFactor"`
	BackendBaseMegabytes       int `json:"backendBaseMegabytes"`
}

// Alerts is the member "alerts".
type Alerts struct {
	BelowTargetMinutes int `json:"belowTargetMinutes"`
}

// Settings is the document "warmup" (schema WarmupSettings without the members that are only in an answer: servers and warnings).
type Settings struct {
	Enabled          bool        `json:"enabled"`
	Generation       int64       `json:"generation"`
	PausedUntil      *time.Time  `json:"pausedUntil"`
	Manual           Switch      `json:"manual"`
	AutoPrewarm      AutoPrewarm `json:"autoPrewarm"`
	Keeper           Keeper      `json:"keeper"`
	Advice           Switch      `json:"advice"`
	Profiles         Switch      `json:"profiles"`
	WalMove          WalMove     `json:"walMove"`
	Limits           Limits      `json:"limits"`
	Budget           Budget      `json:"budget"`
	Alerts           Alerts      `json:"alerts"`
	RunRetentionDays int         `json:"runRetentionDays"`
}

// Default is the document of a cluster that never wrote one: every switch off, every limit at its provisional default.
func Default() Settings {
	return Settings{
		AutoPrewarm: AutoPrewarm{StopWaitSeconds: 10},
		Keeper: Keeper{
			IntervalSeconds: 300, ProbeSeconds: 30, MaxPassMinutes: 60, AfterStartDelaySeconds: 60,
			BufferReadIntervalSeconds: 300, BufferReadSecondsPerGiB: 60, BufferReadTimeoutSeconds: 60,
			LossCheckSeconds: 300, LossTriggerPercent: 5, MaxRewarmMegabytesPerHour: 4096,
			Events:       KeeperEvents{Start: true, Promotion: true, MoveEnd: true, NewPartition: true},
			WarmStandbys: true, HysteresisPercent: 5, MaxFailureBackoffMinutes: 360,
		},
		WalMove: WalMove{StopWaitMinutes: 30, OrphanMinutes: 10},
		Limits: Limits{
			ReadLimitMegabytesPerSecond: 64, ChunkBlocks: 1024, ChunkTargetMillis: 100, ChunkStatementTimeoutMs: 1000,
			LockTimeoutMs: 100, SliceMillis: 1000, MaxReplayDelayMillis: 200, MaxRelationsPerPolicy: 20000,
			Hours: []Window{}, MaxWaitMinutes: 30, MaxPauseMinutes: 240,
		},
		Budget:           Budget{BudgetPercent: 50, ServerMemoryCeilingPercent: 50, OSReservePercent: 10, BackendWorkMemFactor: 2, BackendBaseMegabytes: 8},
		Alerts:           Alerts{BelowTargetMinutes: 15},
		RunRetentionDays: 14,
	}
}

// PartEnabled says whether the part may work: the master switch and the switch of the part are both on.
func (s Settings) PartEnabled(p Part) bool {
	if !s.Enabled {
		return false
	}
	switch p {
	case PartMaster:
		return true
	case PartManual:
		return s.Manual.Enabled
	case PartAutoPrewarm:
		return s.AutoPrewarm.Enabled
	case PartKeeper:
		return s.Keeper.Enabled
	case PartAdvice:
		return s.Advice.Enabled
	case PartProfiles:
		return s.Profiles.Enabled
	case PartWalMove:
		return s.WalMove.Enabled
	}
	return false
}

// Paused says whether pauseAllWarming holds the reads of the feature at the given time.
func (s Settings) Paused(now time.Time) bool {
	return s.PausedUntil != nil && now.Before(*s.PausedUntil)
}

// intRule is the allowed range and the tested range of one integer setting.
type intRule struct {
	path       string // JSON pointer
	min, max   int
	tmin, tmax int // the tested range; both zero when the tested range is the allowed one
	get        func(*Settings) *int
}

// The ranges of section 6 of the design. A value outside [min, max] is refused (400); a value inside it and outside [tmin, tmax] is
// accepted with a warning.
var intRules = []intRule{
	{"/autoPrewarm/stopWaitSeconds", 1, 60, 0, 0, func(s *Settings) *int { return &s.AutoPrewarm.StopWaitSeconds }},
	{"/keeper/intervalSeconds", 60, 86400, 0, 0, func(s *Settings) *int { return &s.Keeper.IntervalSeconds }},
	{"/keeper/probeSeconds", 10, 600, 0, 0, func(s *Settings) *int { return &s.Keeper.ProbeSeconds }},
	{"/keeper/maxPassMinutes", 5, 720, 0, 0, func(s *Settings) *int { return &s.Keeper.MaxPassMinutes }},
	{"/keeper/afterStartDelaySeconds", 0, 3600, 0, 0, func(s *Settings) *int { return &s.Keeper.AfterStartDelaySeconds }},
	{"/keeper/bufferReadIntervalSeconds", 60, 86400, 0, 0, func(s *Settings) *int { return &s.Keeper.BufferReadIntervalSeconds }},
	{"/keeper/bufferReadSecondsPerGiB", 0, 3600, 0, 0, func(s *Settings) *int { return &s.Keeper.BufferReadSecondsPerGiB }},
	{"/keeper/bufferReadTimeoutSeconds", 5, 600, 0, 0, func(s *Settings) *int { return &s.Keeper.BufferReadTimeoutSeconds }},
	{"/keeper/lossCheckSeconds", 0, 3600, 0, 0, func(s *Settings) *int { return &s.Keeper.LossCheckSeconds }},
	{"/keeper/lossTriggerPercent", 1, 50, 0, 0, func(s *Settings) *int { return &s.Keeper.LossTriggerPercent }},
	{"/keeper/maxRewarmMegabytesPerHour", 0, 1048576, 0, 0, func(s *Settings) *int { return &s.Keeper.MaxRewarmMegabytesPerHour }},
	{"/keeper/hysteresisPercent", 0, 20, 0, 0, func(s *Settings) *int { return &s.Keeper.HysteresisPercent }},
	{"/keeper/maxFailureBackoffMinutes", 5, 1440, 0, 0, func(s *Settings) *int { return &s.Keeper.MaxFailureBackoffMinutes }},
	{"/walMove/stopWaitMinutes", 5, 240, 0, 0, func(s *Settings) *int { return &s.WalMove.StopWaitMinutes }},
	{"/walMove/orphanMinutes", 2, 120, 0, 0, func(s *Settings) *int { return &s.WalMove.OrphanMinutes }},
	{"/limits/readLimitMegabytesPerSecond", 1, 1024, 1, 256, func(s *Settings) *int { return &s.Limits.ReadLimitMegabytesPerSecond }},
	{"/limits/chunkBlocks", 32, 8192, 32, 2048, func(s *Settings) *int { return &s.Limits.ChunkBlocks }},
	{"/limits/chunkTargetMillis", 20, 1000, 20, 150, func(s *Settings) *int { return &s.Limits.ChunkTargetMillis }},
	{"/limits/chunkStatementTimeoutMs", 100, 5000, 100, 1000, func(s *Settings) *int { return &s.Limits.ChunkStatementTimeoutMs }},
	{"/limits/lockTimeoutMs", 10, 1000, 10, 200, func(s *Settings) *int { return &s.Limits.LockTimeoutMs }},
	{"/limits/sliceMillis", 200, 5000, 200, 1000, func(s *Settings) *int { return &s.Limits.SliceMillis }},
	{"/limits/maxReplayDelayMillis", 50, 60000, 50, 1000, func(s *Settings) *int { return &s.Limits.MaxReplayDelayMillis }},
	{"/limits/maxRelationsPerPolicy", 1000, 200000, 1000, 50000, func(s *Settings) *int { return &s.Limits.MaxRelationsPerPolicy }},
	{"/limits/maxWaitMinutes", 1, 1440, 0, 0, func(s *Settings) *int { return &s.Limits.MaxWaitMinutes }},
	{"/limits/maxPauseMinutes", 5, 1440, 0, 0, func(s *Settings) *int { return &s.Limits.MaxPauseMinutes }},
	{"/budget/budgetPercent", 5, 90, 5, 60, func(s *Settings) *int { return &s.Budget.BudgetPercent }},
	{"/budget/serverMemoryCeilingPercent", 10, 60, 10, 50, func(s *Settings) *int { return &s.Budget.ServerMemoryCeilingPercent }},
	{"/budget/osReservePercent", 5, 50, 0, 0, func(s *Settings) *int { return &s.Budget.OSReservePercent }},
	{"/budget/backendWorkMemFactor", 1, 8, 0, 0, func(s *Settings) *int { return &s.Budget.BackendWorkMemFactor }},
	{"/budget/backendBaseMegabytes", 1, 64, 0, 0, func(s *Settings) *int { return &s.Budget.BackendBaseMegabytes }},
	{"/alerts/belowTargetMinutes", 1, 1440, 0, 0, func(s *Settings) *int { return &s.Alerts.BelowTargetMinutes }},
	{"/runRetentionDays", 1, 365, 0, 0, func(s *Settings) *int { return &s.RunRetentionDays }},
}

// Range returns the allowed range of the integer setting at the JSON pointer, for the tests that compare it with the contract.
func Range(path string) (min, max int, ok bool) {
	for _, r := range intRules {
		if r.path == path {
			return r.min, r.max, true
		}
	}
	return 0, 0, false
}

// Warning is a setting outside its tested range.
type Warning struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

var hhmm = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Validate checks every range of the document. fields are the errors of a request (400); conflicts say that members disagree (422);
// warnings are the members outside their tested range. A document that never failed Validate is the only one that is stored.
func (s Settings) Validate() (fields []problem.FieldError, conflicts []problem.FieldError, warnings []Warning) {
	for _, r := range intRules {
		p := r.get(&s)
		if *p < r.min || *p > r.max {
			fields = append(fields, problem.FieldError{Field: r.path, Message: fmt.Sprintf("must be %d to %d", r.min, r.max), Code: "out_of_range"})
			continue
		}
		if r.tmax != 0 && (*p < r.tmin || *p > r.tmax) {
			warnings = append(warnings, Warning{Field: r.path, Message: fmt.Sprintf("outside the tested range %d to %d: the limits of a chunk and of the rate may not hold as stated", r.tmin, r.tmax)})
		}
	}
	if v := s.Keeper.LossCheckSeconds; v != 0 && v < 60 {
		fields = append(fields, problem.FieldError{Field: "/keeper/lossCheckSeconds", Message: "must be 0 (off) or 60 to 3600", Code: "out_of_range"})
	}
	if v := s.Limits.MaxStandbyLagBytes; v != nil && *v < 0 {
		fields = append(fields, problem.FieldError{Field: "/limits/maxStandbyLagBytes", Message: "must not be negative", Code: "out_of_range"})
	}
	if len(s.Limits.Hours) > 4 {
		fields = append(fields, problem.FieldError{Field: "/limits/hours", Message: "at most 4 windows", Code: "out_of_range"})
	}
	for i, w := range s.Limits.Hours {
		at := fmt.Sprintf("/limits/hours/%d", i)
		if !hhmm.MatchString(w.From) {
			fields = append(fields, problem.FieldError{Field: at + "/from", Message: "must be HH:MM", Code: "pattern"})
		}
		if !hhmm.MatchString(w.To) {
			fields = append(fields, problem.FieldError{Field: at + "/to", Message: "must be HH:MM", Code: "pattern"})
		}
		if _, err := time.LoadLocation(w.TimeZone); err != nil || w.TimeZone == "" {
			fields = append(fields, problem.FieldError{Field: at + "/timeZone", Message: "must be an IANA time zone name", Code: "enum"})
		}
	}
	if len(fields) == 0 && s.Limits.ChunkStatementTimeoutMs < s.Limits.ChunkTargetMillis {
		conflicts = append(conflicts, problem.FieldError{Field: "/limits/chunkStatementTimeoutMs", Message: "must not be below limits.chunkTargetMillis", Code: "warmup_setting_conflict"})
	}
	if len(fields) == 0 && s.Limits.MaxPauseMinutes < 5 {
		conflicts = append(conflicts, problem.FieldError{Field: "/limits/maxPauseMinutes", Message: "must be at least 5", Code: "warmup_setting_conflict"})
	}
	return fields, conflicts, warnings
}

// readOnly are the members of an answer that a request may not carry.
var readOnly = map[string]bool{"pausedUntil": true, "servers": true, "warnings": true}

// ErrStaleGeneration means the update carried a generation that is not the stored one.
var ErrStaleGeneration = errors.New("warmup: the generation is not the stored one")

// Apply merges a partial update (a JSON object) into the current settings and validates the result. Nested objects merge, any other
// value replaces (a list of hours is replaced whole), an unknown member and a member of the wrong type are field errors, and a member that
// is read-only in the contract is refused. A "generation" in the update, when present, must be the stored one. The returned document has
// the generation raised by one. The problem is nil when the update is accepted.
func Apply(cur Settings, patch []byte) (Settings, []Warning, *problem.Problem) {
	var pm map[string]json.RawMessage
	if err := json.Unmarshal(patch, &pm); err != nil || pm == nil {
		return cur, nil, problem.Validation("The settings update is not a JSON object.", problem.FieldError{Field: "/", Message: "must be a JSON object", Code: "type"})
	}
	if len(pm) == 0 {
		return cur, nil, problem.Validation("The settings update is empty.", problem.FieldError{Field: "/", Message: "at least one property is required", Code: "required"})
	}
	var errs []problem.FieldError
	for k := range pm {
		if readOnly[k] {
			errs = append(errs, problem.FieldError{Field: "/" + k, Message: "is read-only", Code: "read_only"})
		}
	}
	if len(errs) > 0 {
		return cur, nil, problem.Validation("The settings update is invalid.", errs...)
	}
	if g, ok := pm["generation"]; ok {
		var n int64
		if err := json.Unmarshal(g, &n); err != nil || n < 0 {
			return cur, nil, problem.Validation("The settings update is invalid.", problem.FieldError{Field: "/generation", Message: "must be a non-negative integer", Code: "type"})
		}
		if n != cur.Generation {
			return cur, nil, problem.New(problem.RevisionConflict, fmt.Sprintf("The settings were changed (generation %d); read them again.", cur.Generation))
		}
		delete(pm, "generation")
		if len(pm) == 0 {
			return cur, nil, problem.Validation("The settings update is empty.", problem.FieldError{Field: "/", Message: "at least one property is required", Code: "required"})
		}
	}
	base, err := json.Marshal(cur)
	if err != nil {
		return cur, nil, problem.New(problem.InternalError, "The settings could not be encoded.")
	}
	var bm map[string]any
	_ = json.Unmarshal(base, &bm)
	patchAny := map[string]any{}
	for k, v := range pm {
		var x any
		dec := json.NewDecoder(bytes.NewReader(v))
		dec.UseNumber()
		if err := dec.Decode(&x); err != nil {
			return cur, nil, problem.Validation("The settings update is invalid.", problem.FieldError{Field: "/" + k, Message: "is not valid JSON", Code: "type"})
		}
		patchAny[k] = x
	}
	merged := mergeObjects(bm, patchAny)
	raw, _ := json.Marshal(merged)
	next := Settings{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&next); err != nil {
		return cur, nil, problem.Validation("The settings update is invalid.", decodeError(err))
	}
	next.PausedUntil = cur.PausedUntil
	fields, conflicts, warnings := next.Validate()
	if len(fields) > 0 {
		return cur, nil, problem.Validation("The settings update is invalid.", fields...)
	}
	if len(conflicts) > 0 {
		p := problem.New(problem.WarmupSettingConflict, "The settings disagree: "+conflicts[0].Message+".")
		p.Errors = conflicts
		return cur, nil, p
	}
	next.Generation = cur.Generation + 1
	return next, warnings, nil
}

func mergeObjects(base, patch map[string]any) map[string]any {
	for k, v := range patch {
		pm, pok := v.(map[string]any)
		bm, bok := base[k].(map[string]any)
		if pok && bok {
			base[k] = mergeObjects(bm, pm)
			continue
		}
		base[k] = v
	}
	return base
}

// decodeError turns an error of the strict decoder into the field error of the request.
func decodeError(err error) problem.FieldError {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		return problem.FieldError{Field: "/" + strings.ReplaceAll(te.Field, ".", "/"), Message: "has the wrong type", Code: "type"}
	}
	if msg := err.Error(); strings.HasPrefix(msg, "json: unknown field ") {
		name := strings.Trim(strings.TrimPrefix(msg, "json: unknown field "), `"`)
		return problem.FieldError{Field: "/" + name, Message: "is not a setting", Code: "unknown_property"}
	}
	return problem.FieldError{Field: "/", Message: "is not valid", Code: "type"}
}

// Parse reads a stored document. An absent or empty document is Default(); a stored member that is missing keeps its default (a
// document written by an older build), and one that no longer validates is an error: it is never silently replaced.
func Parse(raw []byte) (Settings, error) {
	s := Default()
	if len(bytes.TrimSpace(raw)) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return Default(), fmt.Errorf("warmup: the stored settings are not readable: %w", err)
	}
	if s.Limits.Hours == nil {
		s.Limits.Hours = []Window{}
	}
	return s, nil
}
