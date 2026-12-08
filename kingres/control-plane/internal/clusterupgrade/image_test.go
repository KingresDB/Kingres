// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

func imageServers3() []Server {
	return []Server{{ID: "10.0.0.1"}, {ID: "10.0.0.2"}, {ID: "10.0.0.3"}}
}

// newImageRig is the rig of the image run: the kind KindImage, an input with the variant image and servers without a platform or files.
func newImageRig(t *testing.T, f *fake, mod func(*Input)) *rig {
	t.Helper()
	in := Input{Version: "0.4.0", Servers: imageServers3(), SysdbVersion: 61, Variant: VariantImage}
	if mod != nil {
		mod(&in)
	}
	clk := newFClock()
	engClk := newFClock()
	st := task.NewMemStoreClock(engClk.Now)
	def := DefinitionImage(Deps{Cluster: f, Clock: clk.Clock(), Timing: DefaultTiming()})
	eng, err := task.NewEngine(st, []task.Definition{def, Definition(Deps{Cluster: f, Clock: clk.Clock(), Timing: DefaultTiming()})}, task.Options{Holder: "A", Lease: 30 * time.Second, Now: engClk.Now, StoreTries: 1, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, f: f, clk: clk, engClk: engClk, st: st, eng: eng, in: in, ctx: context.Background()}
	tk, err := eng.Submit(r.ctx, KindImage, task.Subject{Type: SubjectType, ID: SubjectID}, in, "operator")
	if err != nil {
		t.Fatal(err)
	}
	r.task = tk
	return r
}

// old is the health of a server that still runs the old version: it answers, and is not at the target.
func old() Health {
	h := ready()
	h.VersionIsTarget = false
	h.Detail = "its kingresd runs the old version"
	return h
}

func down() Health { return Health{Detail: "it does not answer"} }

// After the golden of the package list, this is the golden of the image list. A change is a new kind (cluster.upgrade.image.v2). To write the file for the first time:
// KINGRES_UPDATE_GOLDEN=1 go test ./internal/clusterupgrade.
func TestImageStepListIsFrozen(t *testing.T) {
	in := Input{Version: "0.4.0", Servers: imageServers3(), SysdbVersion: 61, Variant: VariantImage}
	got := strings.Join(StepNames(in), "\n") + "\n"
	const path = "testdata/steps-image.golden"
	if os.Getenv("KINGRES_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Fatalf("the image step list changed; it is frozen (a change is a new kind).\n got:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, "Receive") || strings.Contains(got, "Install") {
		t.Errorf("an image run has no receive and no install:\n%s", got)
	}
}

// The package list is not touched by the existence of the image kind.
func TestThePackageListIsTheSameWithTheVariantAbsent(t *testing.T) {
	in := Input{Version: "0.3.0", Servers: servers3(), SysdbVersion: 61}
	got := StepNames(in)
	if got[1] != StepReceive+"10.0.0.1" || got[6] != StepInstall+"10.0.0.1" || len(got) != 1+3+2+6+7 {
		t.Errorf("%v", got)
	}
}

func TestTheDefinitionsRefuseTheOtherVariant(t *testing.T) {
	pkg := Definition(Deps{Cluster: newFake()})
	img := DefinitionImage(Deps{Cluster: newFake()})
	imgIn, _ := json.Marshal(Input{Version: "0.4.0", Servers: imageServers3(), Variant: VariantImage})
	pkgIn, _ := json.Marshal(Input{Version: "0.3.0", Servers: servers3()})
	if _, err := pkg.Dynamic(imgIn); err == nil {
		t.Error("the package kind accepted an image input")
	}
	if _, err := img.Dynamic(pkgIn); err == nil {
		t.Error("the image kind accepted a package input")
	}
	if s, err := img.Dynamic(imgIn); err != nil || len(s) != 3+6+7 {
		t.Errorf("%d steps, %v", len(s), err)
	}
	if img.Kind != KindImage || pkg.Kind != Kind {
		t.Errorf("%s %s", img.Kind, pkg.Kind)
	}
}

func TestAnImageInputValidates(t *testing.T) {
	good := Input{Version: "0.4.0", Servers: imageServers3(), Variant: VariantImage}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	withFiles := good
	withFiles.Servers = []Server{{ID: "a", Platform: "deb-amd64", Files: []string{"x.deb"}}}
	unknown := good
	unknown.Variant = "iso"
	for name, in := range map[string]Input{"files on an image run": withFiles, "unknown variant": unknown} {
		if err := in.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// a package input still needs its files
	pkg := Input{Version: "0.3.0", Servers: []Server{{ID: "a"}}}
	if err := pkg.Validate(); err == nil {
		t.Error("a package run without files was accepted")
	}
}

func TestTheAwaitingMarkerRoundTrips(t *testing.T) {
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"kdb-0.kingres-hl.db.svc", "10.0.0.1", "fd00::1"} {
		got, ok := ParseAwaiting("waiting for something " + awaitMarker(id, at) + " [wait await-image/" + id + " began 2026-12-05T10:00:00Z]")
		if !ok || got.Server != id || !got.Since.Equal(at) {
			t.Errorf("%s: %+v %v", id, got, ok)
		}
	}
	for _, d := range []string{"", "paused at the request of an administrator", "[awaiting x since yesterday]", "[awaiting  since 2026-12-05T10:00:00Z]"} {
		if _, ok := ParseAwaiting(d); ok {
			t.Errorf("%q has a marker", d)
		}
	}
}

// A happy run: nothing is received or installed, the state is mixed before the first await, each server is awaited until it reports the target, and the rest of the run is the
// package run's.
func TestAnImageRunAwaitsEachServerInOrder(t *testing.T) {
	f := newFake()
	for _, s := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		// the await step reads the server, and then each of the next reads; the Wait step reads last
		f.health[s] = []Health{old(), down(), down(), ready()}
	}
	f.leader = "10.0.0.3"
	r := newImageRig(t, f, nil)
	got := r.run()
	if got.State != task.Done {
		t.Fatalf("%s %+v\n%s", got.State, got.Error, strings.Join(f.calls(), "\n"))
	}
	for _, bad := range []string{"Verify", "Install ", "Status "} {
		if f.count(bad) != 0 {
			t.Errorf("%s was called: %v", bad, f.calls())
		}
	}
	order := []string{"Preflight", "RecordStart", "RestorePoint", "RoutingOff", "MarkMixed 0.4.0", "Observe 10.0.0.2", "Observe 10.0.0.3", "Migrate", "UpdateExtensions", "RoutingBack", "FinalCheck", "ClearMixed", "CleanStore"}
	at := -1
	for _, want := range order {
		i := f.index(want)
		if i < 0 || i < at {
			t.Fatalf("%q is missing or out of order (%d after %d):\n%s", want, i, at, strings.Join(f.calls(), "\n"))
		}
		at = i
	}
	if f.mixed {
		t.Error("the state is still mixed")
	}
	// the state is set after the routing settings are off and before the first server is replaced
	if f.index("MarkMixed") < f.index("RoutingOff") {
		t.Errorf("the state was set before the routing settings were switched off: %v", f.calls())
	}
}

// The marker is in the detail of the task while the run waits for a server, names that server, and is gone when the run is paused.
func TestTheWaitPublishesTheServerAndThePauseTakesItAway(t *testing.T) {
	f := newFake()
	f.health["10.0.0.1"] = []Health{old()} // the last entry repeats: the server never runs the new image
	f.health["10.0.0.2"] = []Health{ready()}
	f.health["10.0.0.3"] = []Health{ready()}
	r := newImageRig(t, f, nil)
	var first Awaiting
	seen := false
	for i := 0; i < 50 && !seen; i++ {
		if _, err := r.eng.RunOnce(r.ctx); err != nil {
			t.Fatal(err)
		}
		if a, ok := ParseAwaiting(r.get().Detail); ok {
			first, seen = a, true
		}
		_ = r.clk.Sleep(r.ctx, DefaultTiming().Poll)
		_ = r.engClk.Sleep(r.ctx, time.Minute)
	}
	if !seen || first.Server != "10.0.0.1" {
		t.Fatalf("no marker for the first server: %+v %v", first, seen)
	}
	if !f.mixed {
		t.Error("a server is awaited and the state is not mixed")
	}
	// the marker keeps its Since while the same wait goes on
	for i := 0; i < 5; i++ {
		_, _ = r.eng.RunOnce(r.ctx)
		_ = r.clk.Sleep(r.ctx, DefaultTiming().Poll)
		_ = r.engClk.Sleep(r.ctx, time.Minute)
		if a, ok := ParseAwaiting(r.get().Detail); ok && !a.Since.Equal(first.Since) {
			t.Fatalf("the identity of the wait moved while it went on: %v %v", first.Since, a.Since)
		}
	}
	// the wait times out: the run pauses, says why, and publishes nothing
	got := r.run()
	if got.State != task.Paused {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if _, ok := ParseAwaiting(got.Detail); ok {
		t.Errorf("a paused run still publishes a marker: %s", got.Detail)
	}
	for _, want := range []string{"10.0.0.1", "did not run the new image", "30m0s", "resume"} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("the pause reason lacks %q: %s", want, got.Detail)
		}
	}
	if f.count("Observe 10.0.0.2") != 0 {
		t.Errorf("the next server was touched: %v", f.calls())
	}
	// the pod comes back and the run is resumed: the wait is a new one (a new Since), and it ends
	f.mu.Lock()
	f.health["10.0.0.1"] = []Health{old(), ready()}
	f.mu.Unlock()
	r.resume()
	next := false
	for i := 0; i < 50 && !next; i++ {
		if _, err := r.eng.RunOnce(r.ctx); err != nil {
			t.Fatal(err)
		}
		if a, ok := ParseAwaiting(r.get().Detail); ok {
			if a.Since.Equal(first.Since) {
				t.Fatalf("a resumed run kept the identity of the old wait")
			}
			next = true
		}
		if s := r.get().State; s != task.Running && s != task.Pending {
			break
		}
		_ = r.clk.Sleep(r.ctx, DefaultTiming().Poll)
		_ = r.engClk.Sleep(r.ctx, time.Minute)
	}
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

func TestAServerStoppedOnPurposeIsNotAwaited(t *testing.T) {
	f := newFake()
	h := old()
	h.StoppedOnPurpose = true
	f.health["10.0.0.1"] = []Health{h}
	r := newImageRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "stopped on purpose") {
		t.Fatalf("%s %s", got.State, got.Detail)
	}
	if f.count("MarkMixed") != 0 {
		t.Error("the state was set for a server that is not awaited")
	}
	if _, ok := ParseAwaiting(got.Detail); ok {
		t.Error("a marker for a server stopped on purpose")
	}
}

// A server that already runs the target is passed (a run to the same target again, or after a resume), and the state is not set for it.
func TestAServerAtTheTargetIsSkippedByTheAwait(t *testing.T) {
	f := newFake("10.0.0.1", "10.0.0.2", "10.0.0.3") // all ready already
	r := newImageRig(t, f, nil)
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("MarkMixed") != 0 {
		t.Errorf("the state was set although every server ran the target: %v", f.calls())
	}
}

// A cancel that arrived before the first wait ends the run, and the state is not set.
func TestACancelBeforeTheFirstAwaitEndsTheRun(t *testing.T) {
	f := newFake()
	f.health["10.0.0.1"] = []Health{old()}
	r := newImageRig(t, f, nil)
	f.pause = false
	f.onStatus = nil
	// run to the first wait, then cancel before it began: cancel the task now, which is before the step ran
	if err := r.eng.Cancel(r.ctx, r.task.ID); err != nil {
		t.Fatal(err)
	}
	got := r.run()
	if got.State != task.Failed || got.Error == nil || got.Error.Code != task.CodeCanceled {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	if f.count("MarkMixed") != 0 {
		t.Errorf("%v", f.calls())
	}
}

// The manager leader's server is last: a failover that moved the leader onto a server that still has servers after it pauses the run once, as the package run does.
func TestAMovedLeaderPausesTheImageRunOnce(t *testing.T) {
	f := newFake()
	f.leader = "10.0.0.1"
	for _, s := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		f.health[s] = []Health{old(), ready()}
	}
	r := newImageRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "manager leader") {
		t.Fatalf("%s %s", got.State, got.Detail)
	}
	if f.mixed {
		t.Error("the state was set before the pause")
	}
	r.resume()
	if got := r.run(); got.State != task.Done {
		t.Fatalf("%s %+v %s", got.State, got.Error, got.Detail)
	}
}

// The wait for a server's own kingresd is not enough: Wait still needs the standbys in sync, as in the package run.
func TestWaitStillGuardsTheNextServer(t *testing.T) {
	f := newFake()
	notSynced := ready()
	notSynced.StandbysInSync = false
	notSynced.Detail = "a standby is not in sync"
	f.health["10.0.0.1"] = []Health{old(), notSynced}
	f.health["10.0.0.2"] = []Health{old(), ready()}
	r := newImageRig(t, f, nil)
	got := r.run()
	if got.State != task.Paused || !strings.Contains(got.Detail, "10.0.0.1") || !strings.Contains(got.Detail, "standby") {
		t.Fatalf("%s %s", got.State, got.Detail)
	}
	if f.count("Observe 10.0.0.2") != 0 {
		t.Errorf("the next server was touched while the first was not back: %v", f.calls())
	}
}

// The fetch of an image cluster brings the signed files only: no platform is needed and no server verifies anything.
func TestTheFetchOfAnImageClusterHasOneStep(t *testing.T) {
	in := FetchInput{Version: "0.4.0", Major: 18, Servers: []Server{{ID: "a"}, {ID: "b"}}, Variant: VariantImage}
	if err := in.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(in)
	steps, err := FetchDefinition(&fakeFetcher{}).Dynamic(raw)
	if err != nil || len(steps) != 1 || steps[0].Name != StepFetch {
		t.Fatalf("%d steps %v", len(steps), err)
	}
	// without the variant the platform is still required
	pkg := FetchInput{Version: "0.4.0", Major: 18, Servers: []Server{{ID: "a"}}}
	if err := pkg.Validate(); err == nil {
		t.Error("a package fetch without a platform was accepted")
	}
	dup := FetchInput{Version: "0.4.0", Major: 18, Servers: []Server{{ID: "a"}, {ID: "a"}}, Variant: VariantImage}
	if err := dup.Validate(); err == nil {
		t.Error("a server listed twice was accepted")
	}
}
