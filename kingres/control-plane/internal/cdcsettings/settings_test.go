// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcsettings

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestDefaultsAreTheDesigns(t *testing.T) {
	d := Defaults()
	if d.Enabled() || d.Bool("paused") || d.Bool("guardRepair") || d.Bool("requireNoOtherSuperusers") {
		t.Error("the feature and its extras are off by default")
	}
	if !d.Bool("giveWay") {
		t.Error("giveWay is on")
	}
	want := map[string]int64{"maxMirrors": 4, "applyGroupTx": 100, "applyBatchRows": 500, "heartbeatSeconds": 60, "frameMaxBytes": 8 << 20, "inflightBytes": 32 << 20,
		"maxTransactionBytes": 8 << 30, "snapshot.workers": 2, "cutover.quietSeconds": 30, "cutover.sequenceMargin": 1000, "cutover.readyMaxMinutes": 30, "cutoverWaitMinutes": 30,
		"retentionDays": 30, "positionFullEvery": 1000, "maxRetainedWalBytes": 20 << 30, "guardAuditSeconds": 60, "retentionMinSeconds": 86400}
	for k, v := range want {
		if d.Int(k) != v {
			t.Errorf("%s: %d, want %d", k, d.Int(k), v)
		}
	}
	if d.Text("drift.mode") != "off" {
		t.Error("drift is off")
	}
}

func TestTableIsSane(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Table {
		if seen[s.Name] {
			t.Errorf("%s twice", s.Name)
		}
		seen[s.Name] = true
		switch s.Kind {
		case Int:
			if s.Min > s.Max || s.Def < s.Min || s.Def > s.Max {
				t.Errorf("%s: default %d outside %d..%d", s.Name, s.Def, s.Min, s.Max)
			}
		case Enum:
			ok := false
			for _, c := range s.Choices {
				ok = ok || c == s.DefText
			}
			if !ok {
				t.Errorf("%s: default not among the choices", s.Name)
			}
		}
	}
	if len(Table) < 38 {
		t.Errorf("the table has %d settings; section 15 lists 38", len(Table))
	}
}

func TestApply(t *testing.T) {
	s := Defaults()
	for _, c := range []struct {
		key, raw string
		ok       bool
	}{
		{"cdc.enabled", "true", true},
		{"cdc.maxMirrors", "8", true},
		{"cdc.maxMirrors", "17", false},
		{"cdc.maxMirrors", "null", false},
		{"cdc.maxMirrors", `"8"`, false},
		{"cdc.drift.mode", `"sample"`, true},
		{"cdc.drift.mode", `"always"`, false},
		{"cdc.enabled", "1", false},
		{"cdc.nothing", "1", false},
		{"cdc.runnerHeapMB", "512", false},
		{"liveTransfer.enabled", "true", true},
	} {
		err := s.Apply(c.key, []byte(c.raw))
		if (err == nil) != c.ok {
			t.Errorf("%s=%s: %v", c.key, c.raw, err)
		}
		if err != nil && strings.Contains(err.Error(), c.raw) && c.raw != "null" && len(c.raw) > 3 {
			t.Errorf("the error carries the value: %v", err)
		}
	}
	if !s.Enabled() || s.Int("maxMirrors") != 8 || s.Text("drift.mode") != "sample" {
		t.Errorf("applied values: %v %d %s", s.Enabled(), s.Int("maxMirrors"), s.Text("drift.mode"))
	}
	if err := s.Apply("cdc.zzz", []byte("1")); !errors.Is(err, ErrUnknown) {
		t.Error("unknown")
	}
}

func raw(m map[string]string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, v := range m {
		out[k] = json.RawMessage(v)
	}
	return out
}

func TestValidate(t *testing.T) {
	set, errs := Validate(raw(map[string]string{"enabled": "true", "cutover.quietSeconds": "45", "drift.mode": `"sample"`}))
	if len(errs) != 0 || set["cdc.enabled"] != true || set["cdc.cutover.quietSeconds"] != int64(45) || set["cdc.drift.mode"] != "sample" {
		t.Fatalf("%v %v", set, errs)
	}
	_, errs = Validate(raw(map[string]string{"cutover.quietSeconds": "4", "maxMirrors": "0", "bogus": "1", "runnerHeapMB": "256"}))
	fields := map[string]bool{}
	for _, e := range errs {
		fields[e.Field] = true
	}
	for _, f := range []string{"cutover.quietSeconds", "maxMirrors", "bogus", "runnerHeapMB"} {
		if !fields[f] {
			t.Errorf("no problem for %s: %v", f, errs)
		}
	}
	if _, errs := Validate(nil); len(errs) != 1 {
		t.Error("an update that sets nothing is refused")
	}
	if len(Names()) != len(Table)-1 {
		t.Error("Names lists the cluster settings only")
	}
}

func TestSwitchRules(t *testing.T) {
	if !errors.Is(CheckSwitchOff(1), ErrMirrorActive) || CheckSwitchOff(0) != nil {
		t.Error("the switch cannot go off with an active mirror")
	}
	if CheckSwitchOn(nil, nil) != nil || CheckSwitchOn([]string{"s2"}, nil) == nil || CheckSwitchOn(nil, []string{"s3"}) == nil {
		t.Error("the switch cannot go on until every server reports")
	}
}
