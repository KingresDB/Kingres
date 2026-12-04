// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package localsettings

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// fakeMem is the instances of one server for the profile change: instance 1 is the one of the fake manager, the others live here.
type fakeMem struct {
	fi       *fakeInst
	mu       sync.Mutex
	others   map[int]instance.ManagedSettings
	stageErr map[int]error
	staged   []int
}

func (f *fakeMem) InstanceIDs() []int {
	ids := []int{1}
	for id := range f.others {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids
}

func (f *fakeMem) Settings(id int) (instance.ManagedSettings, error) {
	if id == 1 {
		return f.fi.Settings(1)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.others[id], nil
}

func (f *fakeMem) put(id int, s instance.ManagedSettings) {
	if id == 1 {
		f.fi.mu.Lock()
		f.fi.s = s
		f.fi.mu.Unlock()
		return
	}
	f.mu.Lock()
	f.others[id] = s
	f.mu.Unlock()
}

func (f *fakeMem) Stage(id int, st instance.MemoryState, taskID int64, _ string, now time.Time) error {
	if err := f.stageErr[id]; err != nil {
		return err
	}
	cur, _ := f.Settings(id)
	cur.Staged = &instance.StagedMemory{MemoryState: st, Previous: instance.StateOf(cur), StagedAt: now, TaskID: taskID}
	f.put(id, cur)
	f.staged = append(f.staged, id)
	return nil
}

func (f *fakeMem) Unstage(id int) (bool, error) {
	cur, _ := f.Settings(id)
	had := cur.Staged != nil
	cur.Staged = nil
	f.put(id, cur)
	return had, nil
}

type bounds struct {
	calls   int
	profile []bool
	params  instance.CalcParams
	err     error
}

func (b *bounds) fn(_ context.Context, profileChange bool) (instance.CalcParams, error) {
	b.calls++
	b.profile = append(b.profile, profileChange)
	if b.err != nil {
		return instance.CalcParams{}, b.err
	}
	return b.params, nil
}

// profileManager is a manager for a server with two instances (1 and 2), a quota of 4096 MiB on a machine of physicalMB.
func profileManager(t *testing.T, physicalMB int64, prof instance.Profile) (*Manager, *fakeInst, *fakeMem, *bounds) {
	t.Helper()
	base := instance.ManagedSettings{Port: 5433, MemoryMegabytes: 4096, Profile: prof}
	fi := &fakeInst{s: base, tok: "5:1"}
	mem := &fakeMem{fi: fi, others: map[int]instance.ManagedSettings{2: base}, stageErr: map[int]error{}}
	b := &bounds{params: instance.DefaultCalcParams()}
	var lv slog.LevelVar
	m, err := New(Options{DataDir: t.TempDir(), Instances: fi, PGPort: 5433, Level: &lv, Memory: mem, Bounds: b.fn,
		PhysicalMemoryMB: func() (int64, bool) { return physicalMB, true }, Now: func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) },
		CheckDirectory: func(string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return m, fi, mem, b
}

func codeOf(t *testing.T, err error, status int) problem.Code {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) || p.Status != status {
		t.Fatalf("want a %d problem, got %v", status, err)
	}
	return p.Code
}

const cacheBody = `{"memoryQuota":{"totalMegabytes":4096,"profile":"cache"}}`

// A profile is staged whole for every instance of the server; the managed settings and the configuration are not written, the answer shows what is
// in force and what waits.
func TestProfileIsStagedForEveryInstanceAndWritesNothing(t *testing.T) {
	m, fi, mem, b := profileManager(t, 64<<10, "")
	got, err := m.Update(context.Background(), []byte(cacheBody))
	if err != nil {
		t.Fatal(err)
	}
	if fi.writes != 0 {
		t.Errorf("the managed settings were written %d times", fi.writes)
	}
	if len(mem.staged) != 2 || mem.staged[0] != 1 || mem.staged[1] != 2 {
		t.Errorf("staged %v, want both instances", mem.staged)
	}
	if got.MemoryQuota.Profile != "balanced" || got.MemoryQuota.TotalMegabytes != 4096 {
		t.Errorf("in force: %+v", got.MemoryQuota)
	}
	if !got.RestartRequired || got.MemoryStaged == nil || got.MemoryStaged.MemoryQuota.Profile != "cache" {
		t.Fatalf("staged answer: %+v", got)
	}
	var sb string
	for _, s := range got.MemoryStaged.Settings {
		if s.Setting == "shared_buffers" {
			sb = s.Current + ">" + s.Staged
			if !s.RestartRequired {
				t.Error("restartRequired must be true per setting")
			}
		}
	}
	if sb != "1024MB>1638MB" {
		t.Errorf("shared_buffers change %q", sb)
	}
	if len(b.profile) != 1 || !b.profile[0] {
		t.Errorf("bounds asked as %v, want one read for a profile change", b.profile)
	}
	if st, _ := mem.Settings(2); st.Staged == nil || st.Staged.Profile != instance.ProfileCache || st.Staged.MemoryMegabytes != 4096 {
		t.Errorf("instance 2: %+v", st.Staged)
	}
}

// The bounds are read from the system database; a bound that cannot be read refuses the request and nothing is staged, and it never falls back to a
// default (design section 13, "Where the local operation reads its bounds").
func TestProfileRefusedWhenBoundsCannotBeRead(t *testing.T) {
	m, _, mem, b := profileManager(t, 64<<10, "")
	b.err = errors.New("system database unreachable")
	_, err := m.Update(context.Background(), []byte(cacheBody))
	if c := codeOf(t, err, 503); c != problem.ServiceUnavailable {
		t.Errorf("code %s", c)
	}
	if len(mem.staged) != 0 {
		t.Errorf("staged %v after a refusal", mem.staged)
	}
	// a problem from the bounds (the switch of the profiles is off) is passed on as it is
	b.err = problem.New(problem.WarmupDisabled, "off")
	_, err = m.Update(context.Background(), []byte(cacheBody))
	if c := codeOf(t, err, 409); c != problem.WarmupDisabled {
		t.Errorf("code %s", c)
	}
	if len(mem.staged) != 0 {
		t.Errorf("staged %v after a refusal", mem.staged)
	}
}

func TestProfileRefusedByTheCalculator(t *testing.T) {
	// ceiling: the 40 percent pool of cache on a 4 GiB machine whose ceiling is 30 percent raises taken above the ceiling
	m, _, mem, b := profileManager(t, 4096, "")
	b.params.CeilingPercent = 30
	_, err := m.Update(context.Background(), []byte(cacheBody))
	if c := codeOf(t, err, 409); c != problem.MemoryCeilingExceeded {
		t.Errorf("code %s", c)
	}
	// overcommitted: analytic puts a work_mem on every connection of two instances on a machine whose quota is its memory
	m2, _, mem2, _ := profileManager(t, 4096, "")
	_, err = m2.Update(context.Background(), []byte(`{"memoryQuota":{"totalMegabytes":4096,"profile":"analytic"}}`))
	if c := codeOf(t, err, 409); c != problem.MemoryOvercommitted {
		t.Errorf("code %s", c)
	}
	if len(mem.staged)+len(mem2.staged) != 0 {
		t.Error("a refused change was staged")
	}
	// the same change on a machine that can hold it is accepted: the refusal is the calculator's
	m3, _, mem3, _ := profileManager(t, 64<<10, "")
	if _, err := m3.Update(context.Background(), []byte(`{"memoryQuota":{"totalMegabytes":4096,"profile":"analytic"}}`)); err != nil {
		t.Fatal(err)
	}
	if len(mem3.staged) != 2 {
		t.Errorf("staged %v", mem3.staged)
	}
}

func TestProfileRefusedWithSharesOrAStagedChange(t *testing.T) {
	m, _, mem, b := profileManager(t, 64<<10, "")
	two, _ := mem.Settings(2)
	two.MemoryShareMB = 1024
	mem.put(2, two) // the instance 2 has a share: the server is the advice's
	_, err := m.Update(context.Background(), []byte(cacheBody))
	if c := codeOf(t, err, 409); c != problem.MemorySharesPresent {
		t.Errorf("shares: %s", c)
	}
	two.MemoryShareMB = 0
	two.Staged = &instance.StagedMemory{MemoryState: instance.MemoryState{MemoryMegabytes: 2048}}
	mem.put(2, two)
	_, err = m.Update(context.Background(), []byte(cacheBody))
	if c := codeOf(t, err, 409); c != problem.MemoryChangeStaged {
		t.Errorf("staged: %s", c)
	}
	if b.calls != 0 || len(mem.staged) != 0 {
		t.Errorf("the refusal came after the bounds were read (%d) or a stage (%v)", b.calls, mem.staged)
	}
}

// A quota alone on a server whose profile is not balanced is staged whole with the profile (never written as in 0.2.0) and is not behind the switch;
// on a plain server it is written as before and reads no bound.
func TestQuotaAloneOnAProfileServerIsStagedAndOnAPlainServerWritten(t *testing.T) {
	m, fi, mem, b := profileManager(t, 64<<10, instance.ProfileCache)
	got, err := m.Update(context.Background(), []byte(`{"memoryQuota":{"totalMegabytes":8192}}`))
	if err != nil {
		t.Fatal(err)
	}
	if fi.writes != 0 || len(mem.staged) != 2 {
		t.Errorf("writes %d staged %v", fi.writes, mem.staged)
	}
	if got.MemoryQuota.TotalMegabytes != 4096 || got.MemoryStaged == nil || got.MemoryStaged.MemoryQuota.TotalMegabytes != 8192 || got.MemoryStaged.MemoryQuota.Profile != "cache" {
		t.Errorf("answer %+v %+v", got.MemoryQuota, got.MemoryStaged)
	}
	if len(b.profile) != 1 || b.profile[0] {
		t.Errorf("a quota alone is not a profile change: %v", b.profile)
	}

	p, pfi, pmem, pb := profileManager(t, 64<<10, "")
	if _, err := p.Update(context.Background(), []byte(`{"memoryQuota":{"totalMegabytes":8192}}`)); err != nil {
		t.Fatal(err)
	}
	if pfi.writes != 1 || len(pmem.staged) != 0 || pb.calls != 0 {
		t.Errorf("plain server: writes %d staged %v bounds %d", pfi.writes, pmem.staged, pb.calls)
	}
}

func TestProfileShapeIsValidated(t *testing.T) {
	m, _, mem, b := profileManager(t, 64<<10, "")
	good := `{"sharedBuffers":0.3,"effectiveCacheSize":0.5,"maintenanceWorkMem":0.05,"maintenanceWorkMemMaxMB":512}`
	for name, tc := range map[string]struct{ body, field string }{
		"unknown profile":     {`{"memoryQuota":{"totalMegabytes":4096,"profile":"fast"}}`, "/memoryQuota/profile"},
		"empty profile":       {`{"memoryQuota":{"totalMegabytes":4096,"profile":""}}`, "/memoryQuota/profile"},
		"custom without it":   {`{"memoryQuota":{"totalMegabytes":4096,"profile":"custom"}}`, "/memoryQuota/custom"},
		"ratios with cache":   {`{"memoryQuota":{"totalMegabytes":4096,"profile":"cache","custom":` + good + `}}`, "/memoryQuota/custom"},
		"ratios no profile":   {`{"memoryQuota":{"totalMegabytes":4096,"custom":` + good + `}}`, "/memoryQuota/custom"},
		"pool above 0.40":     {`{"memoryQuota":{"totalMegabytes":4096,"profile":"custom","custom":{"sharedBuffers":0.5,"effectiveCacheSize":0.6,"maintenanceWorkMem":0.05,"maintenanceWorkMemMaxMB":512}}}`, "/memoryQuota/custom"},
		"a ratio missing":     {`{"memoryQuota":{"totalMegabytes":4096,"profile":"custom","custom":{"sharedBuffers":0.3}}}`, "/memoryQuota/custom/effectiveCacheSize"},
		"unknown ratio":       {`{"memoryQuota":{"totalMegabytes":4096,"profile":"custom","custom":{"sharedBuffers":0.3,"effectiveCacheSize":0.5,"maintenanceWorkMem":0.05,"maintenanceWorkMemMaxMB":512,"x":1}}}`, "/memoryQuota/custom"},
		"profile not string":  {`{"memoryQuota":{"totalMegabytes":4096,"profile":3}}`, "/memoryQuota/profile"},
		"cache pool above ec": {`{"memoryQuota":{"totalMegabytes":4096,"profile":"custom","custom":{"sharedBuffers":0.4,"effectiveCacheSize":0.2,"maintenanceWorkMem":0.05,"maintenanceWorkMemMaxMB":512}}}`, "/memoryQuota/custom"},
	} {
		_, err := m.Update(context.Background(), []byte(tc.body))
		fs := fieldsOf(t, err, 400)
		if len(fs) == 0 || fs[0] != tc.field {
			t.Errorf("%s: fields %v, want %s", name, fs, tc.field)
		}
	}
	if len(mem.staged) != 0 || b.calls != 0 {
		t.Error("an invalid request reached the bounds or the stage")
	}
	// the valid custom profile is staged with its ratios
	got, err := m.Update(context.Background(), []byte(`{"memoryQuota":{"totalMegabytes":4096,"profile":"custom","custom":`+good+`}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.MemoryStaged == nil || got.MemoryStaged.MemoryQuota.Custom == nil || got.MemoryStaged.MemoryQuota.Custom.SharedBuffers != 0.3 {
		t.Errorf("custom not staged: %+v", got.MemoryStaged)
	}
}

// A request that changes nothing stages nothing and reads no bound.
func TestProfileRequestThatChangesNothing(t *testing.T) {
	m, _, mem, b := profileManager(t, 64<<10, "")
	if _, err := m.Update(context.Background(), []byte(`{"memoryQuota":{"totalMegabytes":4096,"profile":"balanced"}}`)); err != nil {
		t.Fatal(err)
	}
	if len(mem.staged) != 0 || b.calls != 0 {
		t.Errorf("staged %v, bounds %d", mem.staged, b.calls)
	}
}

// A stage that fails on the second instance takes the first record back: a server is never half staged.
func TestProfileStageFailureTakesTheRecordsBack(t *testing.T) {
	m, _, mem, _ := profileManager(t, 64<<10, "")
	mem.stageErr[2] = errors.New("disk full")
	if _, err := m.Update(context.Background(), []byte(cacheBody)); err == nil {
		t.Fatal("the failure was swallowed")
	}
	if one, _ := mem.Settings(1); one.Staged != nil {
		t.Error("instance 1 keeps a record after the failure on instance 2")
	}
}

// The log directory of the same request is written even when the memory is staged, and the staged memory is not pending on a restart token.
func TestProfileWithALogDirectory(t *testing.T) {
	m, fi, mem, _ := profileManager(t, 64<<10, "")
	if _, err := m.Update(context.Background(), []byte(`{"logDirectory":"/var/log/x","memoryQuota":{"totalMegabytes":4096,"profile":"cache"}}`)); err != nil {
		t.Fatal(err)
	}
	if fi.writes != 1 || fi.s.LogDirectory != "/var/log/x" || len(mem.staged) != 2 {
		t.Errorf("writes %d dir %q staged %v", fi.writes, fi.s.LogDirectory, mem.staged)
	}
	if fi.s.MemoryMegabytes != 4096 || fi.s.Profile != "" {
		t.Errorf("the memory in force was changed: %+v", fi.s)
	}
}

// A server without the profile plumbing refuses a request with a profile instead of writing it plainly.
func TestProfileWithoutPlumbingIsRefused(t *testing.T) {
	fi := &fakeInst{s: instance.ManagedSettings{Port: 5433, MemoryMegabytes: 4096}, tok: "5:1"}
	m, _ := newManager(t, fi, t.TempDir())
	_, err := m.Update(context.Background(), []byte(cacheBody))
	codeOf(t, err, 422)
	if fi.writes != 0 {
		t.Error("written")
	}
}
