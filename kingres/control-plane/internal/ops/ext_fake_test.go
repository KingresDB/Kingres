// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The fakes of extension management: a cluster of servers whose state is in memory. The registry of these tests is a fixture, never the curated list.

var (
	dGood = strings.Repeat("a", 64)
	dBad  = strings.Repeat("b", 64)
)

func fixtureRegistry(t *testing.T) *extregistry.Registry {
	t.Helper()
	ver := func(v string) []extregistry.MajorVersions {
		return []extregistry.MajorVersions{{Major: 18, Versions: []string{v, "9.9"}, Default: v}}
	}
	base := func(name string) extregistry.Entry {
		return extregistry.Entry{Name: name, Summary: name, Status: extregistry.StatusSupported, Classes: []string{"pureTypes"}, Placement: extregistry.PlacementEverywhere,
			Versions: ver("1.0"), Bundled: true, Contrib: true, TestedVersion: "1.0"}
	}
	pure := base("fx_pure")
	files := base("fx_files")
	files.Contrib, files.Files = false, []extregistry.BundledFile{{Major: 18, Path: "$extdir/fx_files/fx_files.so", SHA256: dGood}, {Major: 18, Path: "$extdir/fx_files/fx_files.control", SHA256: dGood}}
	unb := base("fx_unbundled")
	unb.Bundled, unb.Contrib = false, false
	pre := base("fx_preload")
	pre.Classes, pre.Preload, pre.PreloadRank, pre.NeedsPreload = []string{"preload"}, []string{"fxlib"}, 5, true
	pre.Settings = []extregistry.RequiredSetting{{Name: "fxlib.mode", Value: "on", Why: "the library needs its mode on"}}
	pre2 := base("fx_second")
	pre2.Classes, pre2.Preload, pre2.PreloadRank = []string{"preload"}, []string{"fxlib2"}, 7
	free := base("fx_free")
	free.NeedsFree, free.Limits = []string{extregistry.FeatureSharding}, []string{"a limit"}
	locker := base("fx_locker")
	locker.Locks, locker.Conflicts = []string{extregistry.FeatureColumnar}, []extregistry.Conflict{{Feature: extregistry.FeatureColumnar, Text: "owns the columnar tables"}}
	sig := base("fx_signed")
	sig.Contrib, sig.Classes, sig.Preload, sig.PreloadRank, sig.NeedsPreload = false, []string{"preload"}, []string{"fxsig"}, 9, true
	sig.Files = []extregistry.BundledFile{{Major: 18, Path: "$extdir/fx_signed/fxsig.so", SHA256: dGood}, {Major: 18, Path: "$extdir/fx_signed/fx_signed.control", SHA256: dGood}}
	pure.Description = "A pure fixture: types and functions only."
	pure.ExtensionConflicts = []extregistry.ExtensionConflict{{Name: "fx_files", Text: "Both do the same fixture job."}}
	files.ExtensionConflicts = []extregistry.ExtensionConflict{{Name: "fx_pure", Text: "Both do the same fixture job, said from this side."}}
	req := base("fx_req")
	req.Requires = []string{"fx_pure"}
	ref := extregistry.Entry{Name: "fx_refused", Summary: "refused", Status: extregistry.StatusRefused, Classes: []string{"refused"}, Overlaps: "sharding", Placement: extregistry.PlacementEverywhere,
		Reason: "Duplicates KingresDB sharding.", SQLState: "KE002", AlsoRefuses: []string{"fx_refused_*"}}
	r, err := extregistry.New(extregistry.File{Revision: 1, Entries: []extregistry.Entry{pure, files, unb, pre, pre2, sig, free, locker, req, ref}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// fakeCP is the state of the servers, shared by every fake of a test.
type fakeCP struct {
	mu       sync.Mutex
	states   map[string]*extServerState
	down     map[string]bool
	features map[string]featureUse
	featErr  error
	// featErrOn, featuresOn, depsErr and depsOn are what one server says differently from the others.
	featErrOn  map[string]bool
	featuresOn map[string]map[string]featureUse
	depsErr    map[string]bool
	depsOn     map[string][]api.ExtensionDependent
	calls2     int
	deps       map[string][]api.ExtensionDependent // extension -> dependents
	applied    map[string]int
	// extOn is true when the sharding extension has the cluster-wide functions.
	extOn bool
	calls []string
}

func newFakeCP(servers ...string) *fakeCP {
	f := &fakeCP{states: map[string]*extServerState{}, down: map[string]bool{}, features: map[string]featureUse{}, deps: map[string][]api.ExtensionDependent{}, applied: map[string]int{}, extOn: true,
		featErrOn: map[string]bool{}, featuresOn: map[string]map[string]featureUse{}, depsErr: map[string]bool{}, depsOn: map[string][]api.ExtensionDependent{}}
	for _, s := range servers {
		f.states[s] = &extServerState{Server: s, Reachable: true, Major: 18, Available: map[string]string{"fx_pure": "1.0", "fx_files": "1.0", "fx_preload": "1.0", "fx_second": "1.0", "fx_free": "1.0", "fx_locker": "1.0", "fx_req": "1.0"},
			Installed: map[string]extInstalled{"kingres_shard": {Version: "0.8", Schema: "kingres"}}, Preload: []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "pg_stat_statements", "kingres_ldap_password", "fxlib"},
			PreloadConfigured: []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "pg_stat_statements", "kingres_ldap_password", "fxlib"},
			Settings:          map[string]string{"fxlib.mode": "on"},
			Digests:           map[string]string{"$extdir/fx_files/fx_files.so": dGood, "$extdir/fx_files/fx_files.control": dGood}}
	}
	for _, f2 := range extregistry.Features {
		f.features[f2] = featureUse{Known: true}
	}
	return f
}

func (f *fakeCP) ServerState(_ context.Context, server, _ string, _ []string) (extServerState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down[server] {
		return extServerState{}, fmt.Errorf("server %s: %w", server, peerclient.ErrUnreachable)
	}
	s := *f.states[server]
	s.Installed = map[string]extInstalled{}
	for k, v := range f.states[server].Installed {
		s.Installed[k] = v
	}
	return s, nil
}

func (f *fakeCP) FeatureUse(_ context.Context, server, _ string) (map[string]featureUse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls2++
	if f.featErr != nil {
		return nil, f.featErr
	}
	if f.featErrOn[server] {
		return nil, errors.New("the catalogue of " + server + " cannot be read")
	}
	out := map[string]featureUse{}
	for k, v := range f.features {
		out[k] = v
	}
	for k, v := range f.featuresOn[server] {
		out[k] = v
	}
	return out, nil
}

func (f *fakeCP) Dependents(_ context.Context, server, _, ext string) (int, []api.ExtensionDependent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.depsErr[server] {
		return 0, nil, errors.New("the dependents of " + server + " cannot be read")
	}
	d := append(append([]api.ExtensionDependent(nil), f.deps[ext]...), f.depsOn[server+"|"+ext]...)
	return len(d), d, nil
}

// fakeExtSide is the sharding extension of phase 15: it changes the installed extensions of every server.
type fakeExtSide struct {
	f        *fakeCP
	failOn   string
	restored []string
	// ensureErr is what EnsureGrants answers
	ensureErr error
}

func (x *fakeExtSide) EnsureGrants(_ context.Context, _, name string) error {
	x.f.calls = append(x.f.calls, "grants "+name)
	return x.ensureErr
}

func (x *fakeExtSide) Available(context.Context, string) (bool, error) { return x.f.extOn, nil }

func (x *fakeExtSide) each(fn func(s *extServerState)) {
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	for _, s := range x.f.states {
		fn(s)
	}
}

func (x *fakeExtSide) SwitchOn(_ context.Context, _, name, version, schema string) error {
	x.f.calls = append(x.f.calls, "on "+name)
	if x.failOn == "on" {
		return errors.New("a node is down")
	}
	if version == "" {
		version = "1.0"
	}
	x.each(func(s *extServerState) { s.Installed[name] = extInstalled{Version: version, Schema: schema} })
	return nil
}

func (x *fakeExtSide) Update(_ context.Context, _, name, version string) error {
	x.f.calls = append(x.f.calls, "update "+name)
	x.each(func(s *extServerState) {
		s.Installed[name] = extInstalled{Version: version, Schema: s.Installed[name].Schema}
	})
	return nil
}

func (x *fakeExtSide) SwitchOff(_ context.Context, _, name string) error {
	x.f.calls = append(x.f.calls, "off "+name)
	x.each(func(s *extServerState) { delete(s.Installed, name) })
	return nil
}

func (x *fakeExtSide) RestorePoint(_ context.Context, name string) (string, error) {
	x.f.calls = append(x.f.calls, "restore "+name)
	x.restored = append(x.restored, name)
	return name, nil
}

// fakePreloadBackend is the instance manager of one server.
type fakePreloadBackend struct {
	f           *fakeCP
	server      string
	libs        map[string]bool
	scratchBad  string // a library name that does not load
	libSHA      string // the digest of the library file in the library directory ("" means dGood)
	extFiles    map[string]string
	extraErr    error
	failSet     error // SetExtraPreload fails with it
	extra       []string
	prev        []string
	restarts    []int
	failOld     map[int]bool    // instance -> it does not come back with a list that lacks fxlib2 (the old list)
	restartErr  map[int]error   // instance -> the error that its restart answers
	restartErrs map[int][]error // instance -> the errors that its next restarts answer, in order (then the restart goes on as usual)
	failWith    map[int]string  // instance -> a library that keeps it from coming back; "*" for always
	// onRestartFail is called when a restart fails (a test starts its failover there).
	onRestartFail func()
	log           *[]string
}

func (b *fakePreloadBackend) Library(_ context.Context, n string) (instance.LibraryFile, error) {
	sha := b.libSHA
	if sha == "" {
		sha = dGood
	}
	return instance.LibraryFile{Name: n, Exists: b.libs[n], SHA256: sha}, nil
}

func (b *fakePreloadBackend) ExtensionFile(rel string) (string, error) { return b.extFiles[rel], nil }

func (b *fakePreloadBackend) ExtraPreload() ([]string, error) { return b.extra, b.extraErr }

func (b *fakePreloadBackend) ScratchStart(_ context.Context, libs []string) (instance.ScratchResult, error) {
	for _, l := range libs {
		if l == b.scratchBad {
			return instance.ScratchResult{OK: false, Log: `FATAL: could not access file "` + l + `"`}, nil
		}
	}
	return instance.ScratchResult{OK: true}, nil
}

func (b *fakePreloadBackend) SetExtraPreload(l []string) error {
	if b.failSet != nil && containsLib(l, "fxlib2") { // only the new list cannot be written; the previous one can
		return b.failSet
	}
	if reflect.DeepEqual(append([]string(nil), b.extra...), append([]string(nil), l...)) {
		*b.log = append(*b.log, "write "+b.server+" "+strings.Join(l, ",")+" (unchanged)")
		return nil
	}
	b.prev, b.extra = b.extra, append([]string(nil), l...)
	*b.log = append(*b.log, "write "+b.server+" "+strings.Join(l, ","))
	return nil
}

func (b *fakePreloadBackend) Refresh(context.Context) error {
	b.f.mu.Lock()
	defer b.f.mu.Unlock()
	s := b.f.states[b.server]
	s.PreloadConfigured = append([]string{"kingres_shard", "kingres_ledger", "kingres_columnar", "pg_stat_statements", "kingres_ldap_password"}, b.extra...)
	return nil
}

func (b *fakePreloadBackend) Restart(_ context.Context, id int) error {
	*b.log = append(*b.log, fmt.Sprintf("restart %s %d", b.server, id))
	b.restarts = append(b.restarts, id)
	if q := b.restartErrs[id]; len(q) > 0 {
		b.restartErrs[id] = q[1:]
		if q[0] != nil {
			return q[0]
		}
	}
	if e := b.restartErr[id]; e != nil {
		return e
	}
	if b.failOld[id] && !containsLib(b.extra, "fxlib2") {
		return errors.New("the instance did not come back with the old list")
	}
	if lib := b.failWith[id]; lib == "*" || (lib != "" && containsLib(b.extra, lib)) {
		if b.onRestartFail != nil {
			b.onRestartFail()
		}
		return errors.New("the instance did not come back")
	}
	b.f.mu.Lock()
	defer b.f.mu.Unlock()
	s := b.f.states[b.server]
	s.Preload = append([]string(nil), s.PreloadConfigured...)
	return nil
}

type fakePreloadStore struct {
	libs []string
	log  *[]string
	prog preloadProgress
}

func (s *fakePreloadStore) Progress(context.Context) (preloadProgress, error) { return s.prog, nil }
func (s *fakePreloadStore) SetProgress(_ context.Context, p preloadProgress) error {
	s.prog = p
	return nil
}

func (s *fakePreloadStore) Get(context.Context) ([]string, error) { return s.libs, nil }
func (s *fakePreloadStore) Set(_ context.Context, l []string) error {
	s.libs = append([]string(nil), l...)
	*s.log = append(*s.log, "record "+strings.Join(l, ","))
	return nil
}

type fakeTopology struct{ ins []extregistry.Instance }

func (t fakeTopology) Instances(context.Context) ([]extregistry.Instance, error) { return t.ins, nil }

// extCluster is a set of servers with an Ops each; the first is the leader.
type extCluster struct {
	cp       *fakeCP
	ops      map[string]*Ops
	backends map[string]*fakePreloadBackend
	ext      *fakeExtSide
	store    *fakePreloadStore
	log      []string
	ids      []string
	engine   *task.Engine
	clk      *testClock
}

type extFanout struct {
	c    *extCluster
	self string
}

func (f extFanout) Others(context.Context) ([]OtherServer, error) {
	var out []OtherServer
	for _, id := range f.c.ids {
		if id != f.self {
			out = append(out, OtherServer{ID: id})
		}
	}
	return out, nil
}

func (f extFanout) Apply(ctx context.Context, server, kind string, params any) error {
	if f.c.cp.down[server] {
		return fmt.Errorf("server %s: %w", server, peerclient.ErrUnreachable)
	}
	f.c.cp.mu.Lock()
	f.c.cp.applied[kind]++
	f.c.cp.mu.Unlock()
	raw, _ := json.Marshal(params)
	err := f.c.ops[server].ApplyLocal(ctx, kind, raw)
	var ce *internalapi.CallError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ce):
		return &peerclient.APIError{Status: ce.Status, Code: ce.Code, Message: ce.Message}
	}
	return &peerclient.APIError{Status: 422, Code: "apply_failed", Message: err.Error()}
}

func (f extFanout) Register(context.Context, string, OtherServer) error { return nil }

func newExtCluster(t *testing.T, ids ...string) *extCluster {
	t.Helper()
	c := &extCluster{cp: newFakeCP(ids...), ops: map[string]*Ops{}, backends: map[string]*fakePreloadBackend{}, ids: ids}
	c.ext = &fakeExtSide{f: c.cp}
	c.store = &fakePreloadStore{log: &c.log, libs: []string{"fxlib"}}
	reg := fixtureRegistry(t)
	var topo []extregistry.Instance
	for i, id := range ids {
		topo = append(topo, extregistry.Instance{Server: id, ID: i + 1, Role: "primary", Group: i, HasStandby: true},
			extregistry.Instance{Server: id, ID: 10 + i, Role: "standby", Group: (i + 1) % len(ids)})
	}
	for _, id := range ids {
		be := &fakePreloadBackend{f: c.cp, server: id, libs: map[string]bool{"fxlib": true, "fxlib2": true, "fxsig": true}, failWith: map[int]string{}, failOld: map[int]bool{}, extra: []string{"fxlib"}, extFiles: map[string]string{"fx_signed/fxsig.so": dGood}, log: &c.log}
		c.backends[id] = be
		o := &Ops{ServerHost: id, Log: slog.New(slog.DiscardHandler), ExtRegistry: reg, extReaderOverride: c.cp, clusterExtOverride: c.ext,
			extDatabaseExistsOverride: func(_ context.Context, db string) error {
				if db != "shop" {
					return errors.New("no such database")
				}
				return nil
			},
			preloadStoreOverride: c.store, preloadTopologyOverride: fakeTopology{ins: topo}, preloadBackendOverride: be,
			preloadFailoverOverride: func(context.Context) (string, error) { return "", nil },
			databaseNamesOverride:   func(context.Context) ([]string, error) { return []string{"postgres", "shop"}, nil },
			storedConfigOverride:    func(context.Context, []string, bool) (map[string]string, error) { return map[string]string{}, nil }}
		o.Fanout = extFanout{c: c, self: id}
		c.ops[id] = o
	}
	clk := &testClock{t: time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)}
	e, err := task.NewEngine(task.NewMemStoreClock(clk.Now), c.ops[ids[0]].Definitions(), task.Options{Holder: "A", Now: clk.Now, Lease: 30 * time.Second, StoreTries: 1})
	if err != nil {
		t.Fatal(err)
	}
	c.ops[ids[0]].SetEngine(e)
	c.engine = e
	c.clk = clk
	return c
}

func (c *extCluster) leader() *Ops { return c.ops[c.ids[0]] }

// install makes an extension installed on every server without a task.
func (c *extCluster) install(name, version string) {
	for _, s := range c.cp.states {
		s.Installed[name] = extInstalled{Version: version, Schema: "public"}
	}
}

// submit makes a task of the engine from a Prepare result and runs it.
func (c *extCluster) run(t *testing.T, kind, subjType, subjID string, in any) task.Task {
	t.Helper()
	tk, err := c.engine.Submit(context.Background(), kind, task.Subject{Type: subjType, ID: subjID}, in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return runTask(t, c.engine, tk.ID)
}

func containsLib(l []string, x string) bool {
	for _, y := range l {
		if y == x {
			return true
		}
	}
	return false
}
