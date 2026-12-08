// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package clonesnap holds what phase 23 (clone and snapshot of a database and of a table, design/clone-snapshot-phase23.md) shares between its operations: the settings
// document with its ranges and defaults (section 6), and its store in kingres_cp.cluster_setting. The three switches are off by default (rule 1); a change applies to the
// next task, never to a running one, which keeps the values it read at its start.
package clonesnap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Key is the key of the settings document in kingres_cp.cluster_setting.
const Key = "cloneSnapshot"

const (
	// KiB, MiB, GiB and TiB are binary sizes.
	KiB int64 = 1 << 10
	MiB       = KiB << 10
	GiB       = MiB << 10
	TiB       = GiB << 10
)

// Clone is the group "clone.*" of the settings.
type Clone struct {
	Enabled                 bool   `json:"enabled"`
	Strategy                string `json:"strategy"`
	FileCopyMethod          string `json:"fileCopyMethod"`
	WalLogBelowBytes        int64  `json:"walLogBelowBytes"`
	RequireSharedBlocks     bool   `json:"requireSharedBlocks"`
	MaxClosedSeconds        int    `json:"maxClosedSeconds"`
	QuietSeconds            int    `json:"quietSeconds"`
	FreeSpacePercent        int    `json:"freeSpacePercent"`
	MaxStandbyReplaySeconds int    `json:"maxStandbyReplaySeconds"`
	TemplateMaxBytes        int64  `json:"templateMaxBytes"`
}

// DatabaseSnapshots is the group "databaseSnapshots.*".
type DatabaseSnapshots struct {
	Enabled         bool `json:"enabled"`
	MaxPerDatabase  int  `json:"maxPerDatabase"`
	MaxBytesPercent int  `json:"maxBytesPercent"`
	ExpireAfterDays int  `json:"expireAfterDays"`
}

// TableSnapshots is the group "tableSnapshots.*".
type TableSnapshots struct {
	Enabled            bool  `json:"enabled"`
	MaxPerTable        int   `json:"maxPerTable"`
	MaxBytes           int64 `json:"maxBytes"`
	LockWaitSeconds    int   `json:"lockWaitSeconds"`
	MaxLockHoldSeconds int   `json:"maxLockHoldSeconds"`
	MaxCopySeconds     int   `json:"maxCopySeconds"`
}

// Settings is the document kingres_cp.cluster_setting holds under Key, and the body of the settings operations.
type Settings struct {
	Clone             Clone             `json:"clone"`
	DatabaseSnapshots DatabaseSnapshots `json:"databaseSnapshots"`
	TableSnapshots    TableSnapshots    `json:"tableSnapshots"`
}

// Default returns the settings of a cluster that has never changed them: all three parts off. The numbers are provisional until the measurements of section 26 of the
// design (T1, T2, T24).
func Default() Settings {
	return Settings{
		Clone: Clone{
			Strategy: "auto", FileCopyMethod: "auto", WalLogBelowBytes: 2 * GiB, MaxClosedSeconds: 1800, QuietSeconds: 60, FreeSpacePercent: 15,
			MaxStandbyReplaySeconds: 60, TemplateMaxBytes: 10 * GiB,
		},
		DatabaseSnapshots: DatabaseSnapshots{MaxPerDatabase: 5, MaxBytesPercent: 30, ExpireAfterDays: 0},
		TableSnapshots:    TableSnapshots{MaxPerTable: 3, MaxBytes: 50 * GiB, LockWaitSeconds: 30, MaxLockHoldSeconds: 600, MaxCopySeconds: 3600},
	}
}

// Range is the allowed range of a number setting, for the console and for the messages of a refusal.
type Range struct {
	Path     string
	Min, Max int64
}

// Ranges lists every number setting with its range, in the order of the design (section 6).
func Ranges() []Range {
	return []Range{
		{"clone.walLogBelowBytes", 0, TiB},
		{"clone.maxClosedSeconds", 30, 86400},
		{"clone.quietSeconds", 5, 600},
		{"clone.freeSpacePercent", 5, 50},
		{"clone.maxStandbyReplaySeconds", 5, 3600},
		{"clone.templateMaxBytes", 0, 100 * TiB},
		{"databaseSnapshots.maxPerDatabase", 1, 50},
		{"databaseSnapshots.maxBytesPercent", 5, 80},
		{"databaseSnapshots.expireAfterDays", 0, 3650},
		{"tableSnapshots.maxPerTable", 1, 20},
		{"tableSnapshots.maxBytes", MiB, 100 * TiB},
		{"tableSnapshots.lockWaitSeconds", 1, 600},
		{"tableSnapshots.maxLockHoldSeconds", 5, 7200},
		{"tableSnapshots.maxCopySeconds", 30, 86400},
	}
}

// Strategies and copy methods.
var (
	strategies  = []string{"auto", "fileCopy", "walLog"}
	copyMethods = []string{"auto", "clone", "copy"}
)

// FieldError is one refused field, in the shape of the problem body of the contract (path as a JSON pointer, a message, a code).
type FieldError struct {
	Path    string
	Message string
	Code    string
}

// Validate checks every setting against its range and enumeration and returns one error per refused field, in the order of the document.
func (s Settings) Validate() []FieldError {
	var errs []FieldError
	num := func(path string, v int64) {
		for _, r := range Ranges() {
			if r.Path == path {
				if v < r.Min || v > r.Max {
					errs = append(errs, FieldError{"/" + dotToPointer(path), fmt.Sprintf("must be %d to %d", r.Min, r.Max), "out_of_range"})
				}
				return
			}
		}
		panic("clonesnap: no range for " + path)
	}
	enum := func(path, v string, allowed []string) {
		for _, a := range allowed {
			if v == a {
				return
			}
		}
		errs = append(errs, FieldError{"/" + dotToPointer(path), fmt.Sprintf("must be one of %v", allowed), "enum"})
	}
	c, d, t := s.Clone, s.DatabaseSnapshots, s.TableSnapshots
	enum("clone.strategy", c.Strategy, strategies)
	enum("clone.fileCopyMethod", c.FileCopyMethod, copyMethods)
	num("clone.walLogBelowBytes", c.WalLogBelowBytes)
	num("clone.maxClosedSeconds", int64(c.MaxClosedSeconds))
	num("clone.quietSeconds", int64(c.QuietSeconds))
	num("clone.freeSpacePercent", int64(c.FreeSpacePercent))
	num("clone.maxStandbyReplaySeconds", int64(c.MaxStandbyReplaySeconds))
	num("clone.templateMaxBytes", c.TemplateMaxBytes)
	num("databaseSnapshots.maxPerDatabase", int64(d.MaxPerDatabase))
	num("databaseSnapshots.maxBytesPercent", int64(d.MaxBytesPercent))
	num("databaseSnapshots.expireAfterDays", int64(d.ExpireAfterDays))
	num("tableSnapshots.maxPerTable", int64(t.MaxPerTable))
	num("tableSnapshots.maxBytes", t.MaxBytes)
	num("tableSnapshots.lockWaitSeconds", int64(t.LockWaitSeconds))
	num("tableSnapshots.maxLockHoldSeconds", int64(t.MaxLockHoldSeconds))
	num("tableSnapshots.maxCopySeconds", int64(t.MaxCopySeconds))
	return errs
}

func dotToPointer(path string) string {
	out := make([]byte, 0, len(path))
	for i := 0; i < len(path); i++ {
		if path[i] == '.' {
			out = append(out, '/')
		} else {
			out = append(out, path[i])
		}
	}
	return string(out)
}

// Update is a change of the settings: every member is optional, and a member that is sent replaces the whole group member it names, field by field. Unknown fields are
// refused at decoding.
type Update struct {
	Clone             *CloneUpdate             `json:"clone,omitempty"`
	DatabaseSnapshots *DatabaseSnapshotsUpdate `json:"databaseSnapshots,omitempty"`
	TableSnapshots    *TableSnapshotsUpdate    `json:"tableSnapshots,omitempty"`
}

// CloneUpdate is the optional members of Clone.
type CloneUpdate struct {
	Enabled                 *bool   `json:"enabled,omitempty"`
	Strategy                *string `json:"strategy,omitempty"`
	FileCopyMethod          *string `json:"fileCopyMethod,omitempty"`
	WalLogBelowBytes        *int64  `json:"walLogBelowBytes,omitempty"`
	RequireSharedBlocks     *bool   `json:"requireSharedBlocks,omitempty"`
	MaxClosedSeconds        *int    `json:"maxClosedSeconds,omitempty"`
	QuietSeconds            *int    `json:"quietSeconds,omitempty"`
	FreeSpacePercent        *int    `json:"freeSpacePercent,omitempty"`
	MaxStandbyReplaySeconds *int    `json:"maxStandbyReplaySeconds,omitempty"`
	TemplateMaxBytes        *int64  `json:"templateMaxBytes,omitempty"`
}

// DatabaseSnapshotsUpdate is the optional members of DatabaseSnapshots.
type DatabaseSnapshotsUpdate struct {
	Enabled         *bool `json:"enabled,omitempty"`
	MaxPerDatabase  *int  `json:"maxPerDatabase,omitempty"`
	MaxBytesPercent *int  `json:"maxBytesPercent,omitempty"`
	ExpireAfterDays *int  `json:"expireAfterDays,omitempty"`
}

// TableSnapshotsUpdate is the optional members of TableSnapshots.
type TableSnapshotsUpdate struct {
	Enabled            *bool  `json:"enabled,omitempty"`
	MaxPerTable        *int   `json:"maxPerTable,omitempty"`
	MaxBytes           *int64 `json:"maxBytes,omitempty"`
	LockWaitSeconds    *int   `json:"lockWaitSeconds,omitempty"`
	MaxLockHoldSeconds *int   `json:"maxLockHoldSeconds,omitempty"`
	MaxCopySeconds     *int   `json:"maxCopySeconds,omitempty"`
}

// Empty tells that the update names no group.
func (u Update) Empty() bool {
	return u.Clone == nil && u.DatabaseSnapshots == nil && u.TableSnapshots == nil
}

// Change is the old and the new value of one setting.
type Change struct {
	Old any `json:"old"`
	New any `json:"new"`
}

// Changes lists the settings whose value differs, by name ("clone.enabled"), for the audit event of a change. The settings hold no secret.
func Changes(before, after Settings) map[string]Change {
	flat := func(s Settings) map[string]any {
		b, _ := json.Marshal(s)
		var m map[string]map[string]any
		_ = json.Unmarshal(b, &m)
		out := map[string]any{}
		for g, members := range m {
			for k, v := range members {
				out[g+"."+k] = v
			}
		}
		return out
	}
	b, a := flat(before), flat(after)
	out := map[string]Change{}
	for k, nv := range a {
		if ov := b[k]; ov != nv {
			out[k] = Change{Old: ov, New: nv}
		}
	}
	return out
}

// ParseUpdate decodes a request body strictly: unknown fields, trailing data and an empty update are refused.
func ParseUpdate(body []byte) (Update, error) {
	var u Update
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		return Update{}, err
	}
	if dec.More() {
		return Update{}, errors.New("unexpected data after the settings")
	}
	if u.Empty() {
		return Update{}, errors.New("at least one group (clone, databaseSnapshots, tableSnapshots) is required")
	}
	return u, nil
}

// Apply returns the settings with the update applied. The result is not validated: Validate does that, so that every refused field is reported at once.
func (s Settings) Apply(u Update) Settings {
	if c := u.Clone; c != nil {
		setB(&s.Clone.Enabled, c.Enabled)
		setS(&s.Clone.Strategy, c.Strategy)
		setS(&s.Clone.FileCopyMethod, c.FileCopyMethod)
		setI64(&s.Clone.WalLogBelowBytes, c.WalLogBelowBytes)
		setB(&s.Clone.RequireSharedBlocks, c.RequireSharedBlocks)
		setI(&s.Clone.MaxClosedSeconds, c.MaxClosedSeconds)
		setI(&s.Clone.QuietSeconds, c.QuietSeconds)
		setI(&s.Clone.FreeSpacePercent, c.FreeSpacePercent)
		setI(&s.Clone.MaxStandbyReplaySeconds, c.MaxStandbyReplaySeconds)
		setI64(&s.Clone.TemplateMaxBytes, c.TemplateMaxBytes)
	}
	if d := u.DatabaseSnapshots; d != nil {
		setB(&s.DatabaseSnapshots.Enabled, d.Enabled)
		setI(&s.DatabaseSnapshots.MaxPerDatabase, d.MaxPerDatabase)
		setI(&s.DatabaseSnapshots.MaxBytesPercent, d.MaxBytesPercent)
		setI(&s.DatabaseSnapshots.ExpireAfterDays, d.ExpireAfterDays)
	}
	if t := u.TableSnapshots; t != nil {
		setB(&s.TableSnapshots.Enabled, t.Enabled)
		setI(&s.TableSnapshots.MaxPerTable, t.MaxPerTable)
		setI64(&s.TableSnapshots.MaxBytes, t.MaxBytes)
		setI(&s.TableSnapshots.LockWaitSeconds, t.LockWaitSeconds)
		setI(&s.TableSnapshots.MaxLockHoldSeconds, t.MaxLockHoldSeconds)
		setI(&s.TableSnapshots.MaxCopySeconds, t.MaxCopySeconds)
	}
	return s
}

func setB(dst *bool, v *bool) {
	if v != nil {
		*dst = *v
	}
}
func setS(dst *string, v *string) {
	if v != nil {
		*dst = *v
	}
}
func setI(dst *int, v *int) {
	if v != nil {
		*dst = *v
	}
}
func setI64(dst *int64, v *int64) {
	if v != nil {
		*dst = *v
	}
}

// Load reads the settings: the document of the store laid over the defaults, so that a member that a later version adds has its default in a document that an
// earlier version wrote, and a key that is not there gives the defaults. A document that cannot be read is an error (the part is not guessed to be on or off).
func Load(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) (Settings, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT value FROM kingres_cp.cluster_setting WHERE key = $1`, Key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return Default(), nil
	}
	if err != nil {
		return Settings{}, err
	}
	s := Default()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Settings{}, fmt.Errorf("the stored %s document cannot be read: %w", Key, err)
	}
	return s, nil
}

// Save stores the settings. The caller validates first.
func Save(ctx context.Context, q interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}, s Settings) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO kingres_cp.cluster_setting (key, value) VALUES ($1, $2::jsonb) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, Key, string(b))
	return err
}

// Paths lists the setting names that the document has, sorted: "clone.enabled", "databaseSnapshots.maxPerDatabase" and so on (for the tests and the CLI help).
func Paths() []string {
	var out []string
	var walk func(prefix string, v any)
	b, _ := json.Marshal(Default())
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	walk = func(prefix string, v any) {
		if mm, ok := v.(map[string]any); ok {
			for k, x := range mm {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				walk(p, x)
			}
			return
		}
		out = append(out, prefix)
	}
	walk("", m)
	sort.Strings(out)
	return out
}
