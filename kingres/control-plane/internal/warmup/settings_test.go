// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// memStore is a Store in memory that can be made unreadable.
type memStore struct {
	mu    sync.Mutex
	raw   []byte
	fail  error
	loads int
}

func (m *memStore) Load(context.Context) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loads++
	if m.fail != nil {
		return nil, false, m.fail
	}
	return m.raw, m.raw != nil, nil
}

func (m *memStore) Update(_ context.Context, f func([]byte) ([]byte, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	next, err := f(m.raw)
	if err != nil {
		return err
	}
	m.raw = next
	return nil
}

func problemOf(t *testing.T, err error) *problem.Problem {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want a problem, got %v", err)
	}
	return p
}

// Everything is off in a cluster that never wrote the document: the master switch and every part (rule 1).
func TestDefaultsAreOff(t *testing.T) {
	d := warmup.Default()
	if d.Enabled {
		t.Error("the master switch is on by default")
	}
	for _, p := range append(warmup.Parts, warmup.PartMaster) {
		if d.PartEnabled(p) {
			t.Errorf("part %s is enabled by default", p)
		}
	}
	if f, c, _ := d.Validate(); len(f)+len(c) != 0 {
		t.Errorf("the default document does not validate: %v %v", f, c)
	}
	// Each part is off by itself even when the master switch is on, and the master switch is needed for every part.
	for _, p := range warmup.Parts {
		s := warmup.Default()
		s.Enabled = true
		if s.PartEnabled(p) {
			t.Errorf("part %s is on with only the master switch on", p)
		}
	}
	on := map[warmup.Part]func(*warmup.Settings){
		warmup.PartManual:      func(s *warmup.Settings) { s.Manual.Enabled = true },
		warmup.PartAutoPrewarm: func(s *warmup.Settings) { s.AutoPrewarm.Enabled = true },
		warmup.PartKeeper:      func(s *warmup.Settings) { s.Keeper.Enabled = true },
		warmup.PartAdvice:      func(s *warmup.Settings) { s.Advice.Enabled = true },
		warmup.PartProfiles:    func(s *warmup.Settings) { s.Profiles.Enabled = true },
		warmup.PartWalMove:     func(s *warmup.Settings) { s.WalMove.Enabled = true },
	}
	for _, p := range warmup.Parts {
		s := warmup.Default()
		on[p](&s)
		if s.PartEnabled(p) {
			t.Errorf("part %s works with its switch on and the master switch off", p)
		}
		s.Enabled = true
		if !s.PartEnabled(p) {
			t.Errorf("part %s does not work with both switches on", p)
		}
		for _, q := range warmup.Parts {
			if q != p && s.PartEnabled(q) {
				t.Errorf("switching %s on also switched %s on", p, q)
			}
		}
	}
}

// walMove is separate: switching the master on never switches it on (and the master alone is "on" for PartMaster only).
func TestSwitchingTheMasterOnSwitchesNoPartOn(t *testing.T) {
	st := &memStore{}
	sv := &warmup.Service{Reader: &warmup.Reader{Store: st}}
	s, _, err := sv.Update(context.Background(), []byte(`{"enabled": true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Enabled || s.Generation != 1 {
		t.Fatalf("master %v generation %d", s.Enabled, s.Generation)
	}
	for _, p := range warmup.Parts {
		if s.PartEnabled(p) {
			t.Errorf("part %s is on after the master switch was switched on", p)
		}
	}
	if !s.PartEnabled(warmup.PartMaster) {
		t.Error("the master switch alone does not count as on for an operation that needs only it")
	}
}

// A read has three answers: on, off and unreadable; an unreadable read is not off.
func TestAReadHasThreeAnswers(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	r := &warmup.Reader{Store: st}
	if state, _, _ := r.Check(ctx, warmup.PartKeeper); state != warmup.Off {
		t.Errorf("no document: %v, want Off", state)
	}
	sv := &warmup.Service{Reader: r}
	if _, _, err := sv.Update(ctx, []byte(`{"enabled": true, "keeper": {"enabled": true}}`)); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := r.Check(ctx, warmup.PartKeeper); state != warmup.On {
		t.Errorf("both on: %v, want On", state)
	}
	st.fail = errors.New("connection refused")
	state, _, err := r.Check(ctx, warmup.PartKeeper)
	if state != warmup.Unreadable || err == nil {
		t.Errorf("a failed read: %v %v, want Unreadable and an error", state, err)
	}
	if _, err := r.Require(ctx, warmup.PartKeeper); problemOf(t, err).Status != 503 {
		t.Errorf("Require on a failed read answered %v, want 503", err)
	}
	st.fail = nil
	if _, err := sv.Reader.Require(ctx, warmup.PartManual); problemOf(t, err).Code != problem.WarmupDisabled {
		t.Errorf("Require for a part that is off: %v", err)
	}
}

// Require names the switch that is off and never says anything about what it would have read.
func TestRequireNamesTheSwitchThatIsOff(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	r := &warmup.Reader{Store: st}
	_, err := r.Require(ctx, warmup.PartAdvice)
	p := problemOf(t, err)
	if p.Status != 409 || p.Code != problem.WarmupDisabled || !strings.Contains(p.Detail, "master switch") {
		t.Errorf("master off: %+v", p)
	}
	sv := &warmup.Service{Reader: r}
	if _, _, err := sv.Update(ctx, []byte(`{"enabled": true}`)); err != nil {
		t.Fatal(err)
	}
	_, err = r.Require(ctx, warmup.PartAdvice)
	p = problemOf(t, err)
	if p.Code != problem.WarmupDisabled || !strings.Contains(p.Detail, `"advice"`) {
		t.Errorf("part off: %+v", p)
	}
}

// The switches are never cached: a change in the store is seen by the next read (no process-wide copy).
func TestEveryReadAsksTheStore(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	r := &warmup.Reader{Store: st}
	for i := 0; i < 3; i++ {
		_, _ = r.Read(ctx)
	}
	if st.loads != 3 {
		t.Errorf("3 reads made %d loads", st.loads)
	}
	sv := &warmup.Service{Reader: r}
	_, _, _ = sv.Update(ctx, []byte(`{"enabled": true, "manual": {"enabled": true}}`))
	if s, _ := r.Read(ctx); !s.PartEnabled(warmup.PartManual) {
		t.Fatal("the write is not seen")
	}
	// The row is changed behind the service's back, as another leader would.
	st.raw = []byte(`{"enabled": false}`)
	if s, _ := r.Read(ctx); s.PartEnabled(warmup.PartManual) {
		t.Error("a stale copy answered on after the row said off")
	}
}

func TestUpdateRanges(t *testing.T) {
	cases := []struct {
		name  string
		patch string
		field string // the pointer of the field error ("" accepted)
		warn  string // the pointer of a warning
	}{
		{"chunk blocks too small", `{"limits": {"chunkBlocks": 31}}`, "/limits/chunkBlocks", ""},
		{"chunk blocks too large", `{"limits": {"chunkBlocks": 8193}}`, "/limits/chunkBlocks", ""},
		{"chunk blocks at the minimum", `{"limits": {"chunkBlocks": 32}}`, "", ""},
		{"chunk blocks above the tested range", `{"limits": {"chunkBlocks": 4096}}`, "", "/limits/chunkBlocks"},
		{"read limit above the tested range", `{"limits": {"readLimitMegabytesPerSecond": 512}}`, "", "/limits/readLimitMegabytesPerSecond"},
		{"read limit above the allowed range", `{"limits": {"readLimitMegabytesPerSecond": 1025}}`, "/limits/readLimitMegabytesPerSecond", ""},
		{"budget above the tested range", `{"budget": {"budgetPercent": 70}}`, "", "/budget/budgetPercent"},
		{"ceiling above 60", `{"budget": {"serverMemoryCeilingPercent": 61}}`, "/budget/serverMemoryCeilingPercent", ""},
		{"ceiling of 55 is warned", `{"budget": {"serverMemoryCeilingPercent": 55}}`, "", "/budget/serverMemoryCeilingPercent"},
		{"loss check of 30 is neither off nor a period", `{"keeper": {"lossCheckSeconds": 30}}`, "/keeper/lossCheckSeconds", ""},
		{"loss check off", `{"keeper": {"lossCheckSeconds": 0}}`, "", ""},
		{"interval too short", `{"keeper": {"intervalSeconds": 59}}`, "/keeper/intervalSeconds", ""},
		{"wrong type", `{"limits": {"chunkBlocks": "big"}}`, "/limits/chunkBlocks", ""},
		{"unknown member", `{"limits": {"chunkBlock": 100}}`, "/chunkBlock", ""},
		{"unknown top member", `{"turbo": true}`, "/turbo", ""},
		{"a negative lag", `{"limits": {"maxStandbyLagBytes": -1}}`, "/limits/maxStandbyLagBytes", ""},
		{"a lag", `{"limits": {"maxStandbyLagBytes": 1048576}}`, "", ""},
		{"read-only pausedUntil", `{"pausedUntil": "2030-01-01T00:00:00Z"}`, "/pausedUntil", ""},
		{"read-only servers", `{"servers": []}`, "/servers", ""},
		{"a window with a bad time", `{"limits": {"hours": [{"from": "25:00", "to": "06:00", "timeZone": "UTC"}]}}`, "/limits/hours/0/from", ""},
		{"a window with a bad zone", `{"limits": {"hours": [{"from": "01:00", "to": "06:00", "timeZone": "Nowhere/City"}]}}`, "/limits/hours/0/timeZone", ""},
		{"a window", `{"limits": {"hours": [{"from": "22:00", "to": "06:00", "timeZone": "Asia/Tehran"}]}}`, "", ""},
		{"five windows", `{"limits": {"hours": [` + strings.Repeat(`{"from":"01:00","to":"02:00","timeZone":"UTC"},`, 4) + `{"from":"01:00","to":"02:00","timeZone":"UTC"}]}}`, "/limits/hours", ""},
		{"empty", `{}`, "/", ""},
		{"not an object", `[1]`, "/", ""},
	}
	for _, tc := range cases {
		next, warns, p := warmup.Apply(warmup.Default(), []byte(tc.patch))
		if tc.field != "" {
			if p == nil {
				t.Errorf("%s: accepted", tc.name)
				continue
			}
			if p.Status != 400 {
				t.Errorf("%s: status %d, want 400", tc.name, p.Status)
			}
			found := false
			for _, e := range p.Errors {
				if e.Field == tc.field {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: no error at %s: %+v", tc.name, tc.field, p.Errors)
			}
			continue
		}
		if p != nil {
			t.Errorf("%s: refused: %v", tc.name, p)
			continue
		}
		if next.Generation != 1 {
			t.Errorf("%s: generation %d, want 1", tc.name, next.Generation)
		}
		got := ""
		for _, w := range warns {
			got += w.Field + " "
		}
		if tc.warn == "" && got != "" || tc.warn != "" && !strings.Contains(got, tc.warn) {
			t.Errorf("%s: warnings %q, want %q", tc.name, got, tc.warn)
		}
	}
}

// Members that disagree are 422 warmup_setting_conflict, not 400.
func TestUpdateConflict(t *testing.T) {
	_, _, p := warmup.Apply(warmup.Default(), []byte(`{"limits": {"chunkTargetMillis": 500, "chunkStatementTimeoutMs": 400}}`))
	if p == nil || p.Status != 422 || p.Code != problem.WarmupSettingConflict {
		t.Fatalf("got %+v", p)
	}
	// The same pair is fine when the order is right, and the conflict is judged on the merged document.
	if _, _, p := warmup.Apply(warmup.Default(), []byte(`{"limits": {"chunkTargetMillis": 500, "chunkStatementTimeoutMs": 600}}`)); p != nil {
		t.Errorf("refused: %v", p)
	}
	cur := warmup.Default()
	cur.Limits.ChunkTargetMillis = 150
	if _, _, p := warmup.Apply(cur, []byte(`{"limits": {"chunkStatementTimeoutMs": 120}}`)); p == nil || p.Code != problem.WarmupSettingConflict {
		t.Errorf("a timeout below the target of the stored document was accepted: %v", p)
	}
}

// Nested objects merge: a member that is absent keeps its value; a list is replaced whole; the generation is checked and raised.
func TestUpdateMergesAndChecksTheGeneration(t *testing.T) {
	ctx := context.Background()
	sv := &warmup.Service{Reader: &warmup.Reader{Store: &memStore{}}}
	s, _, err := sv.Update(ctx, []byte(`{"enabled": true, "keeper": {"enabled": true, "intervalSeconds": 120}, "limits": {"hours": [{"from":"01:00","to":"05:00","timeZone":"UTC"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	s, _, err = sv.Update(ctx, []byte(`{"keeper": {"probeSeconds": 45}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Enabled || !s.Keeper.Enabled || s.Keeper.IntervalSeconds != 120 || s.Keeper.ProbeSeconds != 45 || len(s.Limits.Hours) != 1 {
		t.Errorf("the merge lost a member: %+v", s)
	}
	if s.Generation != 2 {
		t.Errorf("generation %d, want 2", s.Generation)
	}
	s, _, err = sv.Update(ctx, []byte(`{"limits": {"hours": []}}`))
	if err != nil || len(s.Limits.Hours) != 0 {
		t.Errorf("the list was not replaced: %v %+v", err, s.Limits.Hours)
	}
	if _, _, err := sv.Update(ctx, []byte(`{"generation": 1, "enabled": false}`)); problemOf(t, err).Code != problem.RevisionConflict {
		t.Errorf("a stale generation: %v", err)
	}
	if s2, _ := sv.Reader.Read(ctx); !s2.Enabled {
		t.Error("a refused update changed the document")
	}
	s, _, err = sv.Update(ctx, []byte(`{"generation": 3, "enabled": false}`))
	if err != nil || s.Enabled || s.Generation != 4 {
		t.Errorf("a current generation: %v %+v", err, s)
	}
	// null for the lag means "follow rebalance"; it round-trips.
	s, _, err = sv.Update(ctx, []byte(`{"limits": {"maxStandbyLagBytes": 5}}`))
	if err != nil || s.Limits.MaxStandbyLagBytes == nil || *s.Limits.MaxStandbyLagBytes != 5 {
		t.Fatalf("lag: %v %+v", err, s.Limits.MaxStandbyLagBytes)
	}
	s, _, err = sv.Update(ctx, []byte(`{"limits": {"maxStandbyLagBytes": null}}`))
	if err != nil || s.Limits.MaxStandbyLagBytes != nil {
		t.Errorf("null did not clear the lag: %v %+v", err, s.Limits.MaxStandbyLagBytes)
	}
}

// A document written by an older build, with members missing, keeps the defaults of the missing ones; a damaged document is an error,
// never silently the default (which would read as "off").
func TestParse(t *testing.T) {
	s, err := warmup.Parse([]byte(`{"enabled": true, "keeper": {"enabled": true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.Keeper.IntervalSeconds != 300 || !s.Keeper.Events.Start || s.Limits.ChunkBlocks != 1024 {
		t.Errorf("defaults lost: %+v", s.Keeper)
	}
	if s, err = warmup.Parse(nil); err != nil || s.Enabled {
		t.Errorf("an absent document: %v %v", s.Enabled, err)
	}
	if _, err = warmup.Parse([]byte(`{"enabled": `)); err == nil {
		t.Error("a damaged document was read")
	}
	st := &memStore{raw: []byte(`{"enabled": `)}
	if _, err := (&warmup.Reader{Store: st}).Read(context.Background()); err == nil {
		t.Error("the reader answered for a damaged document")
	}
}

// pauseAllWarming sets pausedUntil within the allowed time and 0 ends it.
func TestPauseAll(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r := &warmup.Reader{Store: &memStore{}, Now: func() time.Time { return now }}
	sv := &warmup.Service{Reader: r}
	s, err := sv.PauseAll(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	if s.PausedUntil == nil || !s.PausedUntil.Equal(now.Add(30*time.Minute)) || !s.Paused(now) || s.Paused(now.Add(31*time.Minute)) {
		t.Errorf("pause: %v", s.PausedUntil)
	}
	if _, err := sv.PauseAll(ctx, 241); problemOf(t, err).Status != 400 {
		t.Errorf("a pause above limits.maxPauseMinutes: %v", err)
	}
	s, err = sv.PauseAll(ctx, 0)
	if err != nil || s.PausedUntil != nil {
		t.Errorf("end of the pause: %v %v", err, s.PausedUntil)
	}
	// An update never sets or clears the pause.
	if _, err := sv.PauseAll(ctx, 10); err != nil {
		t.Fatal(err)
	}
	s, _, err = sv.Update(ctx, []byte(`{"enabled": true}`))
	if err != nil || s.PausedUntil == nil {
		t.Errorf("an update changed the pause: %v %v", err, s.PausedUntil)
	}
}

// OnChange sees the document before and after, once per stored change, and not for a refused one.
func TestOnChange(t *testing.T) {
	ctx := context.Background()
	var calls []bool
	sv := &warmup.Service{Reader: &warmup.Reader{Store: &memStore{}}, OnChange: func(_ context.Context, before, after warmup.Settings) {
		calls = append(calls, before.Enabled != after.Enabled)
	}}
	_, _, _ = sv.Update(ctx, []byte(`{"enabled": true}`))
	_, _, _ = sv.Update(ctx, []byte(`{"limits": {"chunkBlocks": 1}}`)) // refused
	_, _, _ = sv.Update(ctx, []byte(`{"keeper": {"intervalSeconds": 100}}`))
	if len(calls) != 2 || !calls[0] || calls[1] {
		t.Errorf("OnChange calls: %v", calls)
	}
}

// The stored document is exactly what the contract names: a round trip of the default keeps every member.
func TestDocumentRoundTrip(t *testing.T) {
	raw, err := json.Marshal(warmup.Default())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, k := range []string{"enabled", "generation", "pausedUntil", "manual", "autoPrewarm", "keeper", "advice", "profiles", "walMove", "limits", "budget", "alerts", "runRetentionDays"} {
		if _, ok := m[k]; !ok {
			t.Errorf("member %s is missing", k)
		}
	}
	for _, rule := range []string{"/limits/chunkBlocks", "/budget/budgetPercent", "/keeper/intervalSeconds"} {
		if _, _, ok := warmup.Range(rule); !ok {
			t.Errorf("no range for %s", rule)
		}
	}
}
