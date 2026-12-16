// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

func (c *extCluster) install1(t *testing.T, name, version string) (any, error) {
	return c.leader().PrepareInstallExtension(context.Background(), "admin", "shop", api.InstallExtensionRequest{Name: name, Version: version})
}

func TestInstallTaskHasTheStepsOfTheDesign(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	in, err := c.install1(t, "fx_pure", "")
	if err != nil {
		t.Fatal(err)
	}
	tk, err := c.engine.Submit(context.Background(), KindExtensionInstall, task.Subject{Type: "extension", ID: "shop/fx_pure"}, in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{stepExtRegistry, "Check the packages on server a", "Check the packages on server b", "Check the requirements on server a", "Check the requirements on server b",
		stepExtCreate, "Read back on server a", "Read back on server b", stepExtRecord}
	if got := stepNames(tk); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("steps %v, want %v", got, want)
	}
}

func TestInstallTaskInstallsOnEveryServer(t *testing.T) {
	c := newExtCluster(t, "a", "b", "c")
	in, err := c.install1(t, "fx_files", "9.9")
	if err != nil {
		t.Fatal(err)
	}
	got := c.run(t, KindExtensionInstall, "extension", "shop/fx_files", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for id, s := range c.cp.states {
		if in := s.Installed["fx_files"]; in.Version != "9.9" {
			t.Errorf("server %s has %+v", id, in)
		}
	}
	if len(c.cp.calls) != 1 || c.cp.calls[0] != "on fx_files" {
		t.Errorf("the extension side was called %v", c.cp.calls)
	}
	// The packages, the requirements and the read back reached the other servers through the internal API.
	if c.cp.applied[ApplyExtensionPackages] != 2 || c.cp.applied[ApplyExtensionRequirements] != 2 || c.cp.applied[ApplyExtensionReadBack] != 2 {
		t.Errorf("applied %v", c.cp.applied)
	}
}

func TestInstallIsUnsupportedWhereTheExtensionSideDoesNotExist(t *testing.T) {
	c := newExtCluster(t, "a")
	c.cp.extOn = false
	_, err := c.install1(t, "fx_pure", "")
	wantCode(t, err, problem.UnsupportedOp)
	// A refusal still says why it is refused: the check of the registry comes before the check of the extension side.
	_, err = c.install1(t, "fx_refused", "")
	wantCode(t, err, problem.ExtensionRefused)
	_, err = c.install1(t, "stranger", "")
	wantCode(t, err, problem.ExtensionNotListed)
	// The update and the removal answer the same.
	c.install("fx_pure", "1.0")
	_, err = c.leader().PrepareUpdateExtension(context.Background(), "admin", "shop", "fx_pure", api.UpdateExtensionRequest{Version: "9.9"})
	wantCode(t, err, problem.UnsupportedOp)
	_, err = c.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_pure")
	wantCode(t, err, problem.UnsupportedOp)
	// A task that is already started on a server that lost the extension side ends with the same answer, not with a half change.
	c.cp.extOn = true
	in, _ := c.install1(t, "fx_second", "")
	c.cp.extOn = false
	got := c.run(t, KindExtensionInstall, "extension", "shop/fx_second", in)
	if got.State != task.Failed || len(c.cp.calls) != 0 {
		t.Fatalf("%s %+v calls %v", got.State, got.Error, c.cp.calls)
	}
}

func TestInstallRefusals(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(c *extCluster)
		ext     string
		version string
		code    problem.Code
		escape  bool
	}{
		{"refused", nil, "fx_refused", "", problem.ExtensionRefused, false},
		{"refused with the escape hatch", nil, "fx_refused", "", problem.ExtensionRefused, true},
		{"unlisted", nil, "stranger", "", problem.ExtensionNotListed, false},
		{"not bundled", nil, "fx_unbundled", "", problem.ExtensionNotListed, false},
		{"a version the registry does not list", nil, "fx_pure", "7.7", problem.ExtensionNotListed, false},
		{"already installed", func(c *extCluster) { c.install("fx_pure", "1.0") }, "fx_pure", "", problem.AlreadyExists, false},
		{"a file is missing", func(c *extCluster) { c.cp.states["b"].Digests["$extdir/fx_files/fx_files.control"] = "" }, "fx_files", "", problem.ServerRequirementMissing, false},
		{"a file has another digest", func(c *extCluster) { c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = dBad }, "fx_files", "", problem.ExtensionVersionMismatch, false},
		{"the library is not loaded", func(c *extCluster) { c.cp.states["b"].Preload = nil }, "fx_preload", "", problem.ServerRequirementMissing, false},
		{"a feature is in use", func(c *extCluster) {
			c.cp.features["sharding"] = featureUse{Known: true, Count: 3, Objects: []string{"t"}}
		}, "fx_free", "", problem.FeatureLocked, false},
		{"a server cannot be read", func(c *extCluster) { c.cp.down["b"] = true }, "fx_pure", "", problem.ServerRequirementMissing, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newExtCluster(t, "a", "b")
			c.leader().ExtAllowUnlisted = tc.escape
			if tc.setup != nil {
				tc.setup(c)
			}
			_, err := c.install1(t, tc.ext, tc.version)
			p := wantCode(t, err, tc.code)
			if p.Detail == "" {
				t.Error("a refusal has a detail")
			}
		})
	}
	// A bad name or schema is a validation error; an unknown database is not found.
	c := newExtCluster(t, "a")
	_, err := c.leader().PrepareInstallExtension(context.Background(), "admin", "shop", api.InstallExtensionRequest{Name: "Bad;Name"})
	wantCode(t, err, problem.ValidationFailed)
	_, err = c.leader().PrepareInstallExtension(context.Background(), "admin", "shop", api.InstallExtensionRequest{Name: "fx_pure", Schema: "bad;schema"})
	wantCode(t, err, problem.ValidationFailed)
}

func TestInstallRefusalCarriesTheBlockers(t *testing.T) {
	c := newExtCluster(t, "a")
	c.cp.features["sharding"] = featureUse{Known: true, Count: 3, Objects: []string{"public.t1", "public.t2", "public.t3"}}
	_, err := c.install1(t, "fx_free", "")
	p := wantCode(t, err, problem.FeatureLocked)
	bl, ok := p.Reasons.([]api.TableBlocker)
	if !ok || bl[0].Code != blkFeatureInUse || len(bl) != 3 || bl[2].Object != "public.t3" || !strings.Contains(p.Detail, "(SQLSTATE KE006)") {
		t.Fatalf("problem %+v", p)
	}
}

// The escape hatch lets an unlisted extension through the registry check and nothing else; the task says so and the input carries the flag for the audit.
func TestEscapeHatchAcceptsAnUnlistedExtensionAsUnsupported(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.leader().ExtAllowUnlisted = true
	for _, o := range c.ops {
		o.ExtAllowUnlisted = true
	}
	in, err := c.install1(t, "stranger", "")
	if err != nil {
		t.Fatal(err)
	}
	if !UnsupportedExtensionTask(in) {
		t.Fatal("the audit must be able to see that the extension is unsupported")
	}
	got := c.run(t, KindExtensionInstall, "extension", "shop/stranger", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if UnsupportedExtensionTask("not a task input") {
		t.Fatal("only an install input is unsupported")
	}
	// A listed extension is not marked.
	in, _ = c.install1(t, "fx_pure", "")
	if UnsupportedExtensionTask(in) {
		t.Fatal("a listed extension is supported")
	}
	// A locked feature is not overridden: an installed extension that locks a feature still refuses what needs it free.
	c.install("fx_locker", "1.0")
	c.cp.features["sharding"] = featureUse{Known: true, Count: 1, Objects: []string{"t"}}
	_, err = c.install1(t, "fx_free", "")
	wantCode(t, err, problem.FeatureLocked)
	// Without the escape hatch the same request is refused.
	c2 := newExtCluster(t, "a")
	_, err = c2.install1(t, "stranger", "")
	wantCode(t, err, problem.ExtensionNotListed)
}

func TestInstallTaskFailuresNameTheStepAndCode(t *testing.T) {
	// A digest that changed after the request: the package step of the task finds it.
	c := newExtCluster(t, "a", "b")
	in, _ := c.install1(t, "fx_files", "")
	c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = dBad
	got := c.run(t, KindExtensionInstall, "extension", "shop/fx_files", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.ExtensionVersionMismatch) || strings.Contains(got.Error.Message, "SQLSTATE") || !strings.Contains(got.Error.Message, "b") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if len(c.cp.calls) != 0 {
		t.Fatal("nothing is created when a check fails")
	}
	// A missing file.
	c = newExtCluster(t, "a", "b")
	in, _ = c.install1(t, "fx_files", "")
	c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = ""
	got = c.run(t, KindExtensionInstall, "extension", "shop/fx_files", in)
	if got.Error == nil || got.Error.Code != string(problem.ServerRequirementMissing) || strings.Contains(got.Error.Message, "SQLSTATE") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	// The library is lost between the request and the run.
	c = newExtCluster(t, "a", "b")
	in, _ = c.install1(t, "fx_preload", "")
	c.cp.states["a"].Preload = nil
	got = c.run(t, KindExtensionInstall, "extension", "shop/fx_preload", in)
	if got.Error == nil || got.Error.Code != string(problem.ServerRequirementMissing) || !strings.Contains(got.Error.Message, "fxlib") || len(c.cp.calls) != 0 {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	// A required extension that is not installed.
	c = newExtCluster(t, "a")
	in = extTaskParams{Database: "shop", Name: "fx_req", Servers: []string{"a"}, Major: 18, Actor: "admin"}
	got = c.run(t, KindExtensionInstall, "extension", "shop/fx_req", in)
	if got.Error == nil || got.Error.Code != string(problem.ServerRequirementMissing) || !strings.Contains(got.Error.Message, "fx_pure") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	// The extension side fails: the task fails at the create step and nothing is read back.
	c = newExtCluster(t, "a", "b")
	c.ext.failOn = "on"
	in, _ = c.install1(t, "fx_pure", "")
	got = c.run(t, KindExtensionInstall, "extension", "shop/fx_pure", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Step != stepExtCreate {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	// A server that the create did not reach fails the create step by its name (issue 90: it said done and the read back failed).
	c = newExtCluster(t, "a", "b")
	in, _ = c.install1(t, "fx_pure", "")
	c.ext.failOn = ""
	bad := &badSwitch{fakeExtSide: c.ext}
	for _, o := range c.ops {
		o.clusterExtOverride = bad
	}
	got = c.run(t, KindExtensionInstall, "extension", "shop/fx_pure", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.ServerRequirementMissing) || got.Error.Step != stepExtCreate || !strings.Contains(got.Error.Message, "server b") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

// badSwitch installs on the first server only: the read back of the other finds it missing.
type badSwitch struct{ *fakeExtSide }

func (b *badSwitch) SwitchOn(_ context.Context, _, name, version, schema string) error {
	b.f.mu.Lock()
	defer b.f.mu.Unlock()
	b.f.states["a"].Installed[name] = extInstalled{Version: "1.0", Schema: schema}
	return nil
}

func TestUpdateTask(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.install("fx_pure", "1.0")
	in, err := c.leader().PrepareUpdateExtension(context.Background(), "admin", "shop", "fx_pure", api.UpdateExtensionRequest{Version: "9.9"})
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := c.engine.Submit(context.Background(), KindExtensionUpdate, task.Subject{Type: "extension", ID: "shop/fx_pure"}, in, "admin")
	names := stepNames(tk)
	idx := func(n string) int {
		for i, x := range names {
			if x == n {
				return i
			}
		}
		return -1
	}
	if !(idx(stepExtVersion) > idx("Check the requirements on server b") && idx(stepExtRestore) > idx(stepExtVersion) && idx(stepExtUpdate) > idx(stepExtRestore) && idx("Read back on server a") > idx(stepExtUpdate)) {
		t.Fatalf("the order of the steps is %v", names)
	}
	got := runTask(t, c.engine, tk.ID)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if len(c.cp.calls) != 2 || !strings.HasPrefix(c.cp.calls[0], "restore ext-fx_pure-") || c.cp.calls[1] != "update fx_pure" {
		t.Errorf("calls %v: the restore point comes before the update", c.cp.calls)
	}
	if c.cp.states["b"].Installed["fx_pure"].Version != "9.9" {
		t.Error("b was not updated")
	}
}

func TestUpdateRefusals(t *testing.T) {
	c := newExtCluster(t, "a")
	ctx := context.Background()
	upd := func(name, v string) error {
		_, err := c.leader().PrepareUpdateExtension(ctx, "admin", "shop", name, api.UpdateExtensionRequest{Version: v})
		return err
	}
	wantCode(t, upd("fx_pure", "9.9"), problem.NotFound) // not installed
	c.install("fx_pure", "9.9")
	wantCode(t, upd("fx_pure", "1.0"), problem.ExtensionVersionMismatch) // a downgrade has no tested path
	wantCode(t, upd("fx_pure", "9.9"), problem.ExtensionVersionMismatch) // the same version
	c.install("fx_second", "1.0")
	wantCode(t, upd("fx_second", "5.5"), problem.ExtensionNotListed) // a version the registry does not list
	wantCode(t, upd("fx_second", ""), problem.ValidationFailed)
	c.install("fx_files", "1.0")
	c.cp.states["a"].Digests["$extdir/fx_files/fx_files.so"] = dBad
	wantCode(t, upd("fx_files", "9.9"), problem.ExtensionVersionMismatch) // the files differ
}

func TestRemoveTask(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.install("fx_pure", "1.0")
	in, err := c.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_pure")
	if err != nil {
		t.Fatal(err)
	}
	got := c.run(t, KindExtensionRemove, "extension", "shop/fx_pure", in)
	if got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	for id, s := range c.cp.states {
		if _, ok := s.Installed["fx_pure"]; ok {
			t.Errorf("server %s still has it", id)
		}
	}
	if len(c.cp.calls) != 1 || c.cp.calls[0] != "off fx_pure" {
		t.Errorf("calls %v", c.cp.calls)
	}
}

func TestRemoveRefusesDependentsAndNeverCascades(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.install("fx_pure", "1.0")
	c.cp.deps["fx_pure"] = []api.ExtensionDependent{{Kind: "column", Name: "table public.t column c"}, {Kind: "index", Name: "index i"}}
	_, err := c.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_pure")
	p := wantCode(t, err, problem.ExtensionHasDependents)
	if !strings.Contains(p.Detail, "(SQLSTATE KE008)") || !strings.Contains(p.Detail, "2 objects") {
		t.Errorf("detail %q", p.Detail)
	}
	// The dry run lists them.
	plan, err := c.leader().PlanRemoveExtension(context.Background(), "shop", "fx_pure")
	if err != nil {
		t.Fatal(err)
	}
	if plan.CanRemove || plan.Count != 2 || len(plan.Dependents) != 2 || plan.Dependents[0].Name > plan.Dependents[1].Name {
		t.Errorf("plan %+v", plan)
	}
	// A dependent that appears after the request stops the task at its first step and drops nothing.
	c.cp.deps["fx_pure"] = nil
	in, _ := c.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_pure")
	c.cp.deps["fx_pure"] = []api.ExtensionDependent{{Kind: "view", Name: "view v"}}
	got := c.run(t, KindExtensionRemove, "extension", "shop/fx_pure", in)
	if got.State != task.Failed || got.Error == nil || got.Error.Code != string(problem.ExtensionHasDependents) || len(c.cp.calls) != 0 {
		t.Fatalf("%s %+v calls %v", got.State, got.Error, c.cp.calls)
	}
	// Dry run of an extension with nothing depending on it, of one that is not installed, and of one of KingresDB.
	c.cp.deps["fx_pure"] = nil
	if plan, _ := c.leader().PlanRemoveExtension(context.Background(), "shop", "fx_pure"); !plan.CanRemove || plan.Count != 0 || plan.Dependents == nil {
		t.Errorf("plan %+v", plan)
	}
	_, err = c.leader().PlanRemoveExtension(context.Background(), "shop", "fx_second")
	wantCode(t, err, problem.NotFound)
	_, err = c.leader().PlanRemoveExtension(context.Background(), "shop", "kingres_shard")
	wantCode(t, err, problem.ExtensionRefused)
	_, err = c.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_second")
	wantCode(t, err, problem.NotFound)
}

func TestExtensionTasksExcludeEachOther(t *testing.T) {
	c := newExtCluster(t, "a")
	in, _ := c.install1(t, "fx_pure", "")
	if _, err := c.engine.Submit(context.Background(), KindExtensionInstall, task.Subject{Type: "extension", ID: "shop/fx_pure"}, in, "admin"); err != nil {
		t.Fatal(err)
	}
	_, err := c.install1(t, "fx_pure", "")
	wantCode(t, err, problem.OperationInProgress)
	// Another extension of the same database is not held up.
	if _, err := c.install1(t, "fx_second", ""); err != nil {
		t.Fatalf("another extension: %v", err)
	}
}

// The local side of the tasks answers over the internal API with the codes of the contract.
func TestApplyKindsAnswerWithCodes(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.states["b"].Digests["$extdir/fx_files/fx_files.so"] = dBad
	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	err := c.ops["b"].ApplyLocal(context.Background(), ApplyExtensionPackages, raw(extCheckOp{Database: "shop", Name: "fx_files"}))
	var ce *internalapi.CallError
	if !asCallError(err, &ce) || ce.Code != string(problem.ExtensionVersionMismatch) || ce.Status != 409 || ce.SQLState != "KE003" || strings.Contains(ce.Message, "SQLSTATE") {
		t.Fatalf("package check: %v", err)
	}
	err = c.ops["b"].ApplyLocal(context.Background(), ApplyExtensionPackages, raw(extCheckOp{Database: "shop", Name: "stranger"}))
	if !asCallError(err, &ce) || ce.Code != string(problem.ExtensionNotListed) || ce.Status != 422 {
		t.Fatalf("unlisted: %v", err)
	}
	// A listed extension that is not bundled in this package is refused by the server too.
	err = c.ops["b"].ApplyLocal(context.Background(), ApplyExtensionPackages, raw(extCheckOp{Database: "shop", Name: "fx_unbundled"}))
	if !asCallError(err, &ce) || ce.Code != string(problem.ExtensionNotListed) || ce.Status != 422 || !strings.Contains(ce.Message, "not bundled") {
		t.Fatalf("not bundled: %v", err)
	}
	err = c.ops["b"].ApplyLocal(context.Background(), ApplyExtensionPackages, raw(extCheckOp{Database: "shop", Name: "fx_refused"}))
	if !asCallError(err, &ce) || ce.Code != string(problem.ExtensionRefused) || ce.Status != 422 {
		t.Fatalf("refused: %v", err)
	}
	if err := c.ops["a"].ApplyLocal(context.Background(), ApplyExtensionPackages, raw(extCheckOp{Database: "shop", Name: "fx_files"})); err != nil {
		t.Fatalf("a good server: %v", err)
	}
	// An unknown member, a bad database and a bad name are refused before anything is read.
	if err := c.ops["a"].ApplyLocal(context.Background(), ApplyExtensionPackages, []byte(`{"database":"shop","name":"fx_files","extra":1}`)); err == nil {
		t.Error("an unknown member was accepted")
	}
	if err := c.ops["a"].ApplyLocal(context.Background(), ApplyExtensionReadBack, raw(extCheckOp{Database: "template1", Name: "fx_files"})); err == nil {
		t.Error("a protected database was accepted")
	}
	if err := c.ops["a"].ApplyLocal(context.Background(), ApplyExtensionReadBack, raw(extCheckOp{Database: "shop", Name: "Bad;"})); err == nil {
		t.Error("a bad extension name was accepted")
	}
	// The read back: present at the version, or absent.
	c.install("fx_pure", "1.0")
	for _, tc := range []struct {
		op   extCheckOp
		code string
	}{
		{extCheckOp{Database: "shop", Name: "fx_pure", Present: true, Version: "1.0"}, ""},
		{extCheckOp{Database: "shop", Name: "fx_pure", Present: true, Version: "2.0"}, string(problem.ExtensionVersionMismatch)},
		{extCheckOp{Database: "shop", Name: "fx_second", Present: true}, string(problem.ExtensionMissing)},
		{extCheckOp{Database: "shop", Name: "fx_pure", Present: false}, string(problem.ExtensionHasDependents)},
		{extCheckOp{Database: "shop", Name: "fx_second", Present: false}, ""},
	} {
		err := c.ops["a"].ApplyLocal(context.Background(), ApplyExtensionReadBack, raw(tc.op))
		switch {
		case tc.code == "" && err != nil:
			t.Errorf("%+v: %v", tc.op, err)
		case tc.code != "" && (!asCallError(err, &ce) || ce.Code != tc.code):
			t.Errorf("%+v: %v, want code %s", tc.op, err, tc.code)
		}
	}
}

func asCallError(err error, target **internalapi.CallError) bool {
	if err == nil {
		return false
	}
	ce, ok := err.(*internalapi.CallError)
	if ok {
		*target = ce
	}
	return ok
}
