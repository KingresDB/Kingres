// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cdcsettings holds the cluster settings of phase 25 (change data capture, design section 15) and the switch of rule C1: the feature is off until cdc.enabled
// is on, and the switch is read from the system database at the moment of every decision, never cached.
//
// The table below is the single list of the settings; the contract schema, the console and the tests follow it. A value outside its range is refused with the field
// named. Nothing here connects to a source.
package cdcsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// KeyPrefix is the prefix of the keys of kingres_cp.cluster_setting that belong to this feature.
const KeyPrefix = "cdc."

// KeyEnabled is the key of the switch (rule C1).
const KeyEnabled = KeyPrefix + "enabled"

const (
	kib = int64(1) << 10
	mib = kib << 10
	gib = mib << 10
	tib = gib << 10
)

// Kind is the type of a setting.
type Kind int

// The kinds.
const (
	Bool Kind = iota
	Int
	Enum
)

// Setting is one line of the table of section 15.
type Setting struct {
	// Name is the name below the prefix, with dots for the groups (snapshot.chunkRows).
	Name     string
	Kind     Kind
	Min, Max int64
	Def      int64
	// Choices and DefText are for an Enum.
	Choices []string
	DefText string
	// Host settings live in a file of the package, not in the system database; they are listed so that the documentation check sees them and are never stored or validated here.
	Host bool
}

// Table is the list of the settings.
var Table = []Setting{
	{Name: "enabled", Kind: Bool},
	{Name: "paused", Kind: Bool},
	{Name: "maxMirrors", Kind: Int, Min: 1, Max: 16, Def: 4},
	{Name: "giveWay", Kind: Bool, Def: 1},
	{Name: "applyGroupTx", Kind: Int, Min: 1, Max: 1000, Def: 100},
	{Name: "applyBatchRows", Kind: Int, Min: 1, Max: 10000, Def: 500},
	{Name: "applyMaxTps", Kind: Int, Min: 0, Max: 100000, Def: 0},
	{Name: "heartbeatSeconds", Kind: Int, Min: 10, Max: 3600, Def: 60},
	{Name: "frameMaxBytes", Kind: Int, Min: mib, Max: 64 * mib, Def: 8 * mib},
	{Name: "inflightBytes", Kind: Int, Min: 4 * mib, Max: gib, Def: 32 * mib},
	{Name: "maxTransactionBytes", Kind: Int, Min: 64 * mib, Max: 64 * gib, Def: 8 * gib},
	{Name: "pauseDisconnectMinutes", Kind: Int, Min: 1, Max: 1440, Def: 10},
	{Name: "runnerMaxRestarts", Kind: Int, Min: 1, Max: 100, Def: 10},
	{Name: "snapshot.incrementalMinBytes", Kind: Int, Min: gib, Max: 10 * tib, Def: 10 * gib},
	{Name: "snapshot.chunkRows", Kind: Int, Min: 100, Max: 1000000, Def: 10000},
	{Name: "snapshot.maxMBps", Kind: Int, Min: 0, Max: 10000, Def: 100},
	{Name: "snapshot.workers", Kind: Int, Min: 1, Max: 8, Def: 2},
	{Name: "cutoverWaitMinutes", Kind: Int, Min: 1, Max: 1440, Def: 30},
	{Name: "cutover.readyMaxMinutes", Kind: Int, Min: 1, Max: 1440, Def: 30},
	{Name: "cutover.quietSeconds", Kind: Int, Min: 5, Max: 600, Def: 30},
	{Name: "cutover.sequenceMargin", Kind: Int, Min: 0, Max: 1000000000, Def: 1000},
	{Name: "cutover.verifyWorkers", Kind: Int, Min: 1, Max: 8, Def: 2},
	{Name: "cutover.maxMBps", Kind: Int, Min: 0, Max: 10000, Def: 100},
	{Name: "retentionPassSeconds", Kind: Int, Min: 30, Max: 3600, Def: 300},
	{Name: "retentionMinSeconds", Kind: Int, Min: 3600, Max: 2592000, Def: 86400},
	{Name: "structurePollSeconds", Kind: Int, Min: 10, Max: 3600, Def: 60},
	{Name: "guardAuditSeconds", Kind: Int, Min: 10, Max: 3600, Def: 60},
	{Name: "guardRepair", Kind: Bool},
	{Name: "requireNoOtherSuperusers", Kind: Bool},
	{Name: "drift.mode", Kind: Enum, Choices: []string{"off", "sample"}, DefText: "off"},
	{Name: "positionFullEvery", Kind: Int, Min: 10, Max: 100000, Def: 1000},
	{Name: "drift.intervalMinutes", Kind: Int, Min: 10, Max: 10080, Def: 1440},
	{Name: "drift.rangeRows", Kind: Int, Min: 100, Max: 1000000, Def: 10000},
	{Name: "maxRetainedWalBytes", Kind: Int, Min: gib, Max: tib, Def: 20 * gib},
	{Name: "lagWarnSeconds", Kind: Int, Min: 10, Max: 86400, Def: 300},
	{Name: "connectTimeoutSeconds", Kind: Int, Min: 2, Max: 120, Def: 10},
	{Name: "retentionDays", Kind: Int, Min: 1, Max: 365, Def: 30},
	{Name: "runnerHeapMB", Kind: Int, Min: 128, Max: 16384, Def: 512, Host: true},
}

var byName = func() map[string]*Setting {
	m := make(map[string]*Setting, len(Table))
	for i := range Table {
		m[Table[i].Name] = &Table[i]
	}
	return m
}()

// ErrUnknown is wrapped by the error of a setting that is not in the table (a row of a newer version is not an error of the data).
var ErrUnknown = errors.New("unknown setting")

// Settings is the effective value of every cluster setting.
type Settings struct {
	nums  map[string]int64
	texts map[string]string
}

// Defaults returns the settings of a cluster that never changed them: the feature is off.
func Defaults() Settings {
	s := Settings{nums: map[string]int64{}, texts: map[string]string{}}
	for _, st := range Table {
		if st.Host {
			continue
		}
		if st.Kind == Enum {
			s.texts[st.Name] = st.DefText
		} else {
			s.nums[st.Name] = st.Def
		}
	}
	return s
}

// Int returns a numeric setting; it panics on a name that is not in the table (a programming error, caught by the tests).
func (s Settings) Int(name string) int64 {
	st := byName[name]
	if st == nil || st.Kind == Enum || st.Host {
		panic("cdcsettings: not a numeric cluster setting: " + name)
	}
	return s.nums[name]
}

// Bool returns a switch.
func (s Settings) Bool(name string) bool {
	st := byName[name]
	if st == nil || st.Kind != Bool {
		panic("cdcsettings: not a switch: " + name)
	}
	return s.nums[name] == 1
}

// Text returns an enumerated setting.
func (s Settings) Text(name string) string {
	st := byName[name]
	if st == nil || st.Kind != Enum {
		panic("cdcsettings: not an enumerated setting: " + name)
	}
	return s.texts[name]
}

// Enabled is the switch of rule C1.
func (s Settings) Enabled() bool { return s.Bool("enabled") }

func parse(st *Setting, key string, raw []byte) (num int64, text string, err error) {
	if string(bytes.TrimSpace(raw)) == "null" {
		return 0, "", fmt.Errorf("the setting %s holds a null", key)
	}
	switch st.Kind {
	case Bool:
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return 0, "", fmt.Errorf("the setting %s is not true or false", key)
		}
		if b {
			num = 1
		}
		return num, "", nil
	case Enum:
		var v string
		if json.Unmarshal(raw, &v) != nil {
			return 0, "", fmt.Errorf("the setting %s is not one of %s", key, strings.Join(st.Choices, ", "))
		}
		for _, c := range st.Choices {
			if c == v {
				return 0, v, nil
			}
		}
		return 0, "", fmt.Errorf("the setting %s is not one of %s", key, strings.Join(st.Choices, ", "))
	}
	var n int64
	if json.Unmarshal(raw, &n) != nil || n < st.Min || n > st.Max {
		return 0, "", fmt.Errorf("the setting %s is not a number from %d to %d", key, st.Min, st.Max)
	}
	return n, "", nil
}

// Apply sets one value from a row of kingres_cp.cluster_setting. A key of another feature is not its concern (nil). A damaged row changes nothing, and the error names the
// setting and never the value.
func (s *Settings) Apply(key string, raw []byte) error {
	name, ok := strings.CutPrefix(key, KeyPrefix)
	if !ok {
		return nil
	}
	st := byName[name]
	if st == nil || st.Host {
		return fmt.Errorf("the setting %s is unknown: %w", key, ErrUnknown)
	}
	n, t, err := parse(st, key, raw)
	if err != nil {
		return err
	}
	if st.Kind == Enum {
		s.texts[name] = t
	} else {
		s.nums[name] = n
	}
	return nil
}

// Querier is the part of a pgx connection or transaction that the reader needs.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Load reads the settings from kingres_cp.cluster_setting. A damaged row keeps the default (the store that reads it for the console logs it).
func Load(ctx context.Context, q Querier) (Settings, error) {
	out := Defaults()
	r, err := q.Query(ctx, `SELECT key, value FROM kingres_cp.cluster_setting WHERE key LIKE 'cdc.%'`)
	if err != nil {
		return out, err
	}
	defer r.Close()
	for r.Next() {
		var k string
		var v []byte
		if err := r.Scan(&k, &v); err != nil {
			return out, err
		}
		_ = out.Apply(k, v)
	}
	return out, r.Err()
}

// FieldError is one problem of an update, with the name of the field.
type FieldError struct {
	Field string
	Msg   string
}

// ErrDisabled is the answer of every entry point while the switch is off (403 cdc_disabled).
var ErrDisabled = errors.New("cdc_disabled")

// ErrReadFailed is returned by Gate when the switch cannot be read: new work stops and nothing is closed (rule C1).
var ErrReadFailed = errors.New("the cdc switch cannot be read")

// Gate reads the switch at this moment from the system database and returns ErrDisabled when it is off. It is the check of every request, step, keeper pass, connection to
// be opened and start of a runner; nothing is cached, so a new leader cannot act on a stale value.
func Gate(ctx context.Context, q Querier) error {
	r, err := q.Query(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, KeyEnabled)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrReadFailed, err)
	}
	defer r.Close()
	on := false
	if r.Next() {
		var v []byte
		if err := r.Scan(&v); err != nil {
			return fmt.Errorf("%w: %v", ErrReadFailed, err)
		}
		_ = json.Unmarshal(v, &on)
	}
	if err := r.Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrReadFailed, err)
	}
	if !on {
		return ErrDisabled
	}
	return nil
}

// ErrMirrorActive is the 409 mirror_active answer: the switch cannot go off while a mirror is in an active state.
var ErrMirrorActive = errors.New("mirror_active")

// CheckSwitchOff decides whether cdc.enabled may be set to false: not while a mirror is active (states other than draft, preflight, ready, stopped, finished and failed).
func CheckSwitchOff(activeMirrors int) error {
	if activeMirrors > 0 {
		return fmt.Errorf("%w: %d mirrors are active; stop them first (kingres-cli cdc mirror stop --all)", ErrMirrorActive, activeMirrors)
	}
	return nil
}

// CheckSwitchOn decides whether cdc.enabled may be set to true: the package of a Debezium kind is no part of it since 2026-12-12 (the caller passes nil); while a stored secret is needed, every server reports
// sealed (phase 24's R4).
func CheckSwitchOn(serversWithoutCapability []string, sealedMissing []string) error {
	if len(serversWithoutCapability) > 0 {
		return fmt.Errorf("these servers do not report the cdc capability: %s", strings.Join(serversWithoutCapability, ", "))
	}
	if len(sealedMissing) > 0 {
		return fmt.Errorf("these servers do not report a sealed credential store: %s", strings.Join(sealedMissing, ", "))
	}
	return nil
}

// Validate checks an update (name below the prefix to raw JSON) and returns the values to store by full key, or the problems in the order of the table. An update that sets
// nothing is refused. A host setting is not a cluster setting.
func Validate(update map[string]json.RawMessage) (map[string]any, []FieldError) {
	set := map[string]any{}
	var errs []FieldError
	known := map[string]bool{}
	for i := range Table {
		st := &Table[i]
		raw, ok := update[st.Name]
		if !ok {
			continue
		}
		known[st.Name] = true
		if st.Host {
			errs = append(errs, FieldError{st.Name, "is a setting of the server's package file, not of the cluster"})
			continue
		}
		n, t, err := parse(st, st.Name, raw)
		if err != nil {
			errs = append(errs, FieldError{st.Name, err.Error()})
			continue
		}
		switch st.Kind {
		case Bool:
			set[KeyPrefix+st.Name] = n == 1
		case Enum:
			set[KeyPrefix+st.Name] = t
		default:
			set[KeyPrefix+st.Name] = n
		}
	}
	var unknown []string
	for k := range update {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	for _, k := range unknown {
		errs = append(errs, FieldError{k, "is not a setting"})
	}
	if len(errs) == 0 && len(set) == 0 {
		errs = append(errs, FieldError{"", "the update sets nothing"})
	}
	return set, errs
}

// Names lists the names of the cluster settings in the order of the table (for the documentation checks).
func Names() []string {
	var out []string
	for _, s := range Table {
		if !s.Host {
			out = append(out, s.Name)
		}
	}
	return out
}
