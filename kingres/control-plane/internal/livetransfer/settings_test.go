// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

func jsonNames(t reflect.Type) []string {
	var out []string
	for i := 0; i < t.NumField(); i++ {
		out = append(out, strings.Split(t.Field(i).Tag.Get("json"), ",")[0])
	}
	return out
}

// The table, the settings type and the update type name the same settings: a setting added to one of them and not the others fails here.
func TestTableAndTypesAgree(t *testing.T) {
	want := Names()
	if got := jsonNames(reflect.TypeOf(api.LiveTransferSettings{})); !reflect.DeepEqual(got, want) {
		t.Errorf("LiveTransferSettings fields %v, table %v", got, want)
	}
	if got := jsonNames(reflect.TypeOf(api.LiveTransferSettingsUpdate{})); !reflect.DeepEqual(got, want) {
		t.Errorf("LiveTransferSettingsUpdate fields %v, table %v", got, want)
	}
}

func TestDefaultsAreTheDesignTable(t *testing.T) {
	d := Defaults()
	if d.Enabled || d.Paused || !d.GiveWay {
		t.Errorf("switches: %+v", d)
	}
	if d.MaxActive != 2 || d.CopyWorkers != 4 || d.CopyMaxMBps != 200 || d.ApplyMaxTps != 0 || d.ApplyBatchRows != 500 ||
		d.MaxRetainedWalBytes != 20<<30 || d.MaxIdleSlotMinutes != 1440 || d.MaxTransactionBytes != 8<<30 || d.SpoolQuotaBytes != 10<<30 ||
		d.LagWarnSeconds != 300 || d.ConnectTimeoutSeconds != 10 || d.RetentionDays != 30 || d.CopyChunkBytes != 256<<20 ||
		d.SlotWaitSeconds != 300 || d.SpoolMemBytes != 64<<20 || d.ApplyGroupTx != 100 || d.CutoverWaitMinutes != 30 ||
		d.MaxOutDays != 14 || d.WalFreeMinPercent != 15 || d.SlotGraceSeconds != 300 || d.ObserverTimeoutSeconds != 15 || d.BarrierWaitSeconds != 60 {
		t.Errorf("defaults: %+v", d)
	}
	// Every default is inside its own range.
	for _, s := range table {
		if !s.isBool && (s.def < s.min || s.def > s.max) {
			t.Errorf("%s: default %d outside %d to %d", s.name, s.def, s.min, s.max)
		}
	}
}

func fieldSet(u *api.LiveTransferSettingsUpdate, name string, n int64) {
	setNumber(fieldOf(reflect.ValueOf(u).Elem(), name), n)
}

func TestEveryBoundIsEnforced(t *testing.T) {
	for _, s := range table {
		if s.isBool {
			continue
		}
		for _, c := range []struct {
			n  int64
			ok bool
		}{{s.min, true}, {s.max, true}, {s.min - 1, false}, {s.max + 1, false}} {
			var u api.LiveTransferSettingsUpdate
			fieldSet(&u, s.name, c.n)
			set, errs := Validate(&u)
			if c.ok && (len(errs) != 0 || len(set) != 1) {
				t.Errorf("%s=%d refused: %v", s.name, c.n, errs)
			}
			if !c.ok && (len(errs) != 1 || errs[0].Field != "/liveTransfer/"+s.name || errs[0].Code != "out_of_range") {
				t.Errorf("%s=%d accepted or wrong error: %v", s.name, c.n, errs)
			}
		}
	}
}

func TestValidateSwitchesAndEmpty(t *testing.T) {
	yes, no := true, false
	set, errs := Validate(&api.LiveTransferSettingsUpdate{Enabled: &yes, GiveWay: &no})
	if len(errs) != 0 || set[KeyEnabled] != true || set[KeyPrefix+"giveWay"] != false || len(set) != 2 {
		t.Errorf("%v %v", set, errs)
	}
	_, errs = Validate(&api.LiveTransferSettingsUpdate{})
	if len(errs) != 1 || errs[0].Field != "/liveTransfer" || errs[0].Code != "required" {
		t.Errorf("empty update: %v", errs)
	}
	// A bad value is reported once and does not hide the good one.
	n, m := 99, 3
	set, errs = Validate(&api.LiveTransferSettingsUpdate{MaxActive: &n, CopyWorkers: &m})
	if len(errs) != 1 || len(set) != 1 || errs[0].Message != "must be 1 to 8" {
		t.Errorf("%v %v", set, errs)
	}
}

func TestMessageNamesBytesReadably(t *testing.T) {
	v := int64(1)
	_, errs := Validate(&api.LiveTransferSettingsUpdate{MaxRetainedWalBytes: &v})
	if len(errs) != 1 || errs[0].Message != "must be 1 GiB to 1 TiB" {
		t.Errorf("%v", errs)
	}
}

func TestApplyIgnoresWhatIsNotValid(t *testing.T) {
	s := Defaults()
	bad := map[string]string{
		KeyEnabled: `"yes"`, KeyPrefix + "maxActive": `99`, KeyPrefix + "copyWorkers": `"4"`, KeyPrefix + "maxOutDays": `0`,
		KeyPrefix + "nothing": `1`, "dataTransfer.enabled": `true`, KeyPrefix + "spoolQuotaBytes": `5`,
	}
	for k, v := range bad {
		Apply(&s, k, []byte(v))
	}
	if s != Defaults() {
		t.Errorf("an invalid row changed the setting: %+v", s)
	}
	Apply(&s, KeyEnabled, []byte(`true`))
	Apply(&s, KeyPrefix+"maxActive", []byte(`8`))
	Apply(&s, KeyPrefix+"spoolQuotaBytes", []byte(`1073741824`))
	if !s.Enabled || s.MaxActive != 8 || s.SpoolQuotaBytes != 1<<30 {
		t.Errorf("%+v", s)
	}
}

func TestANullRowIsDamagedNotZero(t *testing.T) {
	s := Defaults()
	for _, k := range []string{KeyEnabled, KeyPrefix + "giveWay", KeyPrefix + "copyMaxMBps", KeyPrefix + "applyMaxTps", KeyPrefix + "maxActive"} {
		Apply(&s, k, []byte("null"))
		Apply(&s, k, []byte(" null "))
	}
	if s != Defaults() {
		t.Errorf("a null changed the setting: %+v", s)
	}
}

// A damaged row is reported by name and never with its value.
func TestADamagedRowIsReportedWithoutItsValue(t *testing.T) {
	s := Defaults()
	for k, v := range map[string]string{
		KeyEnabled: "null", KeyPrefix + "maxActive": "99", KeyPrefix + "copyWorkers": `"secret-looking-text"`, KeyPrefix + "giveWay": "7", KeyPrefix + "nothing": "1",
	} {
		err := Apply(&s, k, []byte(v))
		if err == nil || !strings.Contains(err.Error(), k) || strings.Contains(err.Error(), "secret-looking") || strings.Contains(err.Error(), ": "+v) {
			t.Errorf("%s=%s: %v", k, v, err)
		}
	}
	if err := Apply(&s, KeyPrefix+"nothing", []byte("1")); !errors.Is(err, ErrUnknownSetting) {
		t.Errorf("an unknown row: %v", err)
	}
	if err := Apply(&s, KeyPrefix+"maxActive", []byte("99")); errors.Is(err, ErrUnknownSetting) {
		t.Errorf("a damaged row is not an unknown one: %v", err)
	}
	if err := Apply(&s, "dataTransfer.enabled", []byte("true")); err != nil {
		t.Errorf("a row of another feature: %v", err)
	}
	if err := Apply(&s, KeyPrefix+"maxActive", []byte("3")); err != nil || s.MaxActive != 3 {
		t.Errorf("%v %+v", err, s)
	}
}
