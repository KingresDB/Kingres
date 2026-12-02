// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package livetransfer holds the code of the live transfer of a database, in and out (phase 24): the cluster settings, the records
// in the system database and, in later increments, the keeper and the service. Nothing here connects to another server.
package livetransfer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// KeyPrefix is the prefix of the keys of kingres_cp.cluster_setting that belong to this feature.
const KeyPrefix = "liveTransfer."

// ErrUnknownSetting is wrapped by the error of a row under the prefix of this feature that is not a setting of it (a row of a newer or
// an older version, which is not damaged and is not an error of the data).
var ErrUnknownSetting = errors.New("unknown setting")

// KeyEnabled is the key of the switch (rule R1: it is read at the moment of every decision and never cached).
const KeyEnabled = KeyPrefix + "enabled"

const (
	kib = int64(1) << 10
	mib = kib << 10
	gib = mib << 10
	tib = gib << 10
)

// setting is one line of the table of section 7 of the design.
type setting struct {
	name     string // the JSON name, which is also the end of the key
	min, max int64  // ignored for a switch
	def      int64  // the default; for a switch 0 is false and 1 is true
	isBool   bool
}

// table is the single list of the settings; the contract schema, the types of package api and the tests all follow it.
var table = []setting{
	{name: "enabled", isBool: true},
	{name: "paused", isBool: true},
	{name: "maxActive", min: 1, max: 8, def: 2},
	{name: "copyWorkers", min: 1, max: 16, def: 4},
	{name: "copyMaxMBps", min: 0, max: 10000, def: 200},
	{name: "applyMaxTps", min: 0, max: 100000, def: 0},
	{name: "applyBatchRows", min: 1, max: 10000, def: 500},
	{name: "giveWay", isBool: true, def: 1},
	{name: "maxRetainedWalBytes", min: gib, max: tib, def: 20 * gib},
	{name: "maxIdleSlotMinutes", min: 5, max: 10080, def: 1440},
	{name: "maxTransactionBytes", min: 64 * mib, max: 64 * gib, def: 8 * gib},
	{name: "spoolQuotaBytes", min: 256 * mib, max: tib, def: 10 * gib},
	{name: "lagWarnSeconds", min: 10, max: 86400, def: 300},
	{name: "connectTimeoutSeconds", min: 2, max: 120, def: 10},
	{name: "retentionDays", min: 1, max: 365, def: 30},
	{name: "copyChunkBytes", min: 16 * mib, max: 2 * gib, def: 256 * mib},
	{name: "slotWaitSeconds", min: 30, max: 3600, def: 300},
	{name: "spoolMemBytes", min: mib, max: 4 * gib, def: 64 * mib},
	{name: "applyGroupTx", min: 1, max: 1000, def: 100},
	{name: "cutoverWaitMinutes", min: 1, max: 1440, def: 30},
	{name: "maxOutDays", min: 1, max: 90, def: 14},
	{name: "walFreeMinPercent", min: 5, max: 50, def: 15},
	{name: "slotGraceSeconds", min: 0, max: 3600, def: 300},
	{name: "observerTimeoutSeconds", min: 2, max: 120, def: 15},
	{name: "barrierWaitSeconds", min: 5, max: 600, def: 60},
}

// Names returns the JSON names of the settings in the order of the table (for the tests and the documentation checks).
func Names() []string {
	out := make([]string, len(table))
	for i, s := range table {
		out[i] = s.name
	}
	return out
}

// fieldOf returns the field of the struct value v whose JSON name is name.
func fieldOf(v reflect.Value, name string) reflect.Value {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		if strings.Split(t.Field(i).Tag.Get("json"), ",")[0] == name {
			return v.Field(i)
		}
	}
	return reflect.Value{}
}

// setNumber stores n in an int, an int64 or a pointer to one of them.
func setNumber(f reflect.Value, n int64) {
	if f.Kind() == reflect.Ptr {
		p := reflect.New(f.Type().Elem())
		p.Elem().SetInt(n)
		f.Set(p)
		return
	}
	f.SetInt(n)
}

// Defaults returns the settings of a cluster that never changed them: the feature is off.
func Defaults() api.LiveTransferSettings {
	var out api.LiveTransferSettings
	v := reflect.ValueOf(&out).Elem()
	for _, s := range table {
		f := fieldOf(v, s.name)
		if s.isBool {
			f.SetBool(s.def == 1)
		} else {
			setNumber(f, s.def)
		}
	}
	return out
}

// Apply sets one value from a row of kingres_cp.cluster_setting. A key of another feature is not its concern (nil). An unknown name, a
// value of the wrong type, a null or a value outside its range changes nothing, so a damaged row never changes what is in force, and the
// error names the setting and never the value, for the caller to log.
func Apply(s *api.LiveTransferSettings, key string, raw []byte) error {
	name, ok := strings.CutPrefix(key, KeyPrefix)
	if !ok {
		return nil
	}
	// A JSON null is a damaged row, not a zero or a false.
	if string(bytes.TrimSpace(raw)) == "null" {
		return fmt.Errorf("the setting %s holds a null", key)
	}
	v := reflect.ValueOf(s).Elem()
	for _, st := range table {
		if st.name != name {
			continue
		}
		f := fieldOf(v, name)
		if st.isBool {
			var b bool
			if json.Unmarshal(raw, &b) != nil {
				return fmt.Errorf("the setting %s is not true or false", key)
			}
			f.SetBool(b)
			return nil
		}
		var n int64
		if json.Unmarshal(raw, &n) != nil || n < st.min || n > st.max {
			return fmt.Errorf("the setting %s is not a number from %d to %d", key, st.min, st.max)
		}
		f.SetInt(n)
		return nil
	}
	return fmt.Errorf("the setting %s is unknown: %w", key, ErrUnknownSetting)
}

// Querier is the part of a pgx connection or transaction that the reader needs.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Load reads the settings from kingres_cp.cluster_setting.
func Load(ctx context.Context, q Querier) (api.LiveTransferSettings, error) {
	out := Defaults()
	r, err := q.Query(ctx, `SELECT key, value FROM kingres_cp.cluster_setting WHERE key LIKE 'liveTransfer.%'`)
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
		_ = Apply(&out, k, v) // a damaged row keeps the default; the store that reads it for the console logs it
	}
	return out, r.Err()
}

// Validate checks an update and returns the values to store by key, or the problems of the request. An update that sets nothing is
// refused. The errors come in the order of the table.
func Validate(u *api.LiveTransferSettingsUpdate) (map[string]any, []problem.FieldError) {
	set := map[string]any{}
	var errs []problem.FieldError
	v := reflect.ValueOf(u).Elem()
	for _, st := range table {
		f := fieldOf(v, st.name)
		if f.IsNil() {
			continue
		}
		if st.isBool {
			set[KeyPrefix+st.name] = f.Elem().Bool()
			continue
		}
		n := f.Elem().Int()
		if n < st.min || n > st.max {
			errs = append(errs, problem.FieldError{Field: "/liveTransfer/" + st.name, Code: "out_of_range",
				Message: fmt.Sprintf("must be %s to %s", human(st, st.min), human(st, st.max))})
			continue
		}
		set[KeyPrefix+st.name] = n
	}
	if len(set) == 0 && len(errs) == 0 {
		errs = append(errs, problem.FieldError{Field: "/liveTransfer", Message: "at least one property is required", Code: "required"})
	}
	return set, errs
}

// human writes a bound of a byte setting as MiB, GiB or TiB so that the message reads as the table does.
func human(s setting, n int64) string {
	if !strings.HasSuffix(s.name, "Bytes") {
		return fmt.Sprint(n)
	}
	switch {
	case n%tib == 0:
		return fmt.Sprintf("%d TiB", n/tib)
	case n%gib == 0:
		return fmt.Sprintf("%d GiB", n/gib)
	case n%mib == 0:
		return fmt.Sprintf("%d MiB", n/mib)
	}
	return fmt.Sprint(n)
}

// Keys returns the sorted keys of an update (for the audit event, which names the keys that changed).
func Keys(set map[string]any) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
