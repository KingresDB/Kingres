// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// imageFacts is the facts of a healthy cluster of two servers that run from the container image under the operator, started by the operator.
func imageFacts() Facts {
	f := goodFacts()
	f.Variant, f.Driver = VariantImage, DriverOperator
	f.FileSizes = nil
	for i := range f.Servers {
		s := &f.Servers[i]
		s.FromImage, s.Orchestrator, s.ImageRun = true, "kubernetes", true
		s.HelperPresent, s.HelperVersion, s.Platform = false, "", "deb-amd64"
		s.StoreVerified, s.DryRunOK, s.InstalledOptional = false, false, nil
		s.DiskFreeStore, s.DiskFreeOpt = 0, 0 // an image has no store and no tree: these numbers must not count
	}
	return f
}

func TestAnImageClusterStartedByTheOperatorPassesTheChecks(t *testing.T) {
	p := Evaluate(imageFacts(), "0.3.0")
	if !p.Startable {
		t.Fatalf("%+v", p.Checks)
	}
	if s, why := statusOf(p, "P3"); s != "ok" || !strings.Contains(why, "operator") {
		t.Errorf("P3: %s %s", s, why)
	}
	if s, _ := statusOf(p, "P2"); s != "ok" {
		t.Errorf("P2 asks for a helper that an image has not: %s", s)
	}
	if s, _ := statusOf(p, "P8"); s != "ok" {
		t.Errorf("P8 asks for a store: %s", s)
	}
}

func TestTheImageChecksBlockForTheirOwnReasons(t *testing.T) {
	cases := []struct {
		name, id, want string
		mod            func(*Facts)
	}{
		{"a start from the console", "P3", "change the resource", func(f *Facts) { f.Driver = DriverConsole }},
		{"no driver at all", "P3", "change the resource", func(f *Facts) { f.Driver = "" }},
		{"a server that is not under Kubernetes", "P3", "orchestrator kubernetes", func(f *Facts) { f.Servers[1].Orchestrator = "none" }},
		{"a server of a version that has no image run", "P3", "no image run", func(f *Facts) { f.Servers[0].ImageRun = false }},
		{"no manifest", "P3", "no manifest", func(f *Facts) { f.Manifest = nil }},
		{"no trusted signer", "P2", "no key that the servers trust", func(f *Facts) { f.SignedByTrusted = false }},
		{"a server that does not answer", "P1", "does not answer", func(f *Facts) { f.Servers[1].Reachable = false }},
		{"a server stopped on purpose", "P1", "stopped on purpose", func(f *Facts) { f.Servers[0].StoppedOnPurpose = true }},
		{"the data volume is nearly full", "P8", "data", func(f *Facts) { f.Servers[0].DiskFreeData = 1 << 30 }},
		{"a downgrade", "P4", "is newer", func(f *Facts) { f.Servers[0].Version = "0.9.0" }},
		{"a skipped version", "P4", "from 0.2.0 at the earliest", func(f *Facts) { f.Servers[0].Version = "0.1.0" }},
		{"the internal API changes", "P4", "internal API", func(f *Facts) { f.Manifest.InternalVersion = "2" }},
		{"a critical alert", "P6", "critical", func(f *Facts) { f.CriticalAlerts = 1 }},
	}
	for _, c := range cases {
		f := imageFacts()
		c.mod(&f)
		p := Evaluate(f, "0.3.0")
		s, why := statusOf(p, c.id)
		if s != "blocked" || !strings.Contains(why, c.want) {
			t.Errorf("%s: %s is %s %q, want blocked with %q", c.name, c.id, s, why, c.want)
		}
		if p.Startable {
			t.Errorf("%s: the start is offered", c.name)
		}
	}
}

// A cluster that mixes servers from images and from packages is refused with each side named, whoever starts it.
func TestAMixedClusterIsRefusedWithTheServersNamed(t *testing.T) {
	for _, driver := range []string{DriverConsole, DriverOperator} {
		f := goodFacts()
		f.Variant, f.Driver = VariantMixed, driver
		f.Servers[0].FromImage = true
		p := Evaluate(f, "0.3.0")
		s, why := statusOf(p, "P3")
		if s != "blocked" || !strings.Contains(why, "10.0.0.1") || !strings.Contains(why, "10.0.0.2") || !strings.Contains(why, "mixes") {
			t.Errorf("%s: P3 is %s %q", driver, s, why)
		}
	}
}

// An operator cannot start the upgrade of a cluster that runs from packages: nobody replaces a package for it.
func TestTheOperatorDoesNotStartAPackageRun(t *testing.T) {
	f := goodFacts()
	f.Variant, f.Driver = VariantPackages, DriverOperator
	p := Evaluate(f, "0.3.0")
	if s, why := statusOf(p, "P3"); s != "blocked" || !strings.Contains(why, "no operator") {
		t.Errorf("P3 is %s %q", s, why)
	}
	// and the console start of the same cluster is what it was
	f.Driver = DriverConsole
	if p := Evaluate(f, "0.3.0"); !p.Startable {
		t.Errorf("%+v", p.Checks)
	}
}

func TestTheDriverMembersOfAStart(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	ok := StartRequest{Version: "0.3.0", Confirm: "0.3.0", ConfirmBackup: true, Driver: DriverOperator, ApprovedBy: "alice@example.org", ImageDigest: digest}
	if e := driverErrors(ok); len(e) != 0 {
		t.Errorf("a good operator start: %v", e)
	}
	if e := driverErrors(StartRequest{Version: "0.3.0"}); len(e) != 0 {
		t.Errorf("a console start with none: %v", e)
	}
	bad := map[string]StartRequest{
		"/approvedBy":  {Driver: DriverOperator, ImageDigest: digest},
		"/imageDigest": {Driver: DriverOperator, ApprovedBy: "alice"},
		"/driver":      {Driver: "robot"},
	}
	for field, req := range bad {
		found := false
		for _, e := range driverErrors(req) {
			found = found || e.Field == field
		}
		if !found {
			t.Errorf("%s: not refused: %+v", field, req)
		}
	}
	for name, req := range map[string]StartRequest{"approvedBy": {ApprovedBy: "x"}, "imageDigest": {ImageDigest: digest}, "console explicit": {Driver: DriverConsole, ApprovedBy: "x"}} {
		if len(driverErrors(req)) == 0 {
			t.Errorf("%s without driver operator was accepted", name)
		}
	}
	for _, d := range []string{"sha256:abc", "sha256:" + strings.Repeat("A", 64), strings.Repeat("a", 64), "latest"} {
		if len(driverErrors(StartRequest{Driver: DriverOperator, ApprovedBy: "a", ImageDigest: d})) == 0 {
			t.Errorf("the digest %q was accepted", d)
		}
	}
	if len(driverErrors(StartRequest{Driver: DriverOperator, ApprovedBy: "a\nb", ImageDigest: digest})) == 0 {
		t.Error("a name with a line break was accepted")
	}
	if len(driverErrors(StartRequest{Driver: DriverOperator, ApprovedBy: strings.Repeat("a", 257), ImageDigest: digest})) == 0 {
		t.Error("a name of 257 characters was accepted")
	}
}

// imageTasks answers Unfinished for the image kind only.
func imageService(t *testing.T, detail string, state task.State) *Service {
	s, tasks, _, _, _ := jobService(t)
	tasks.open[clusterupgrade.KindImage] = &task.Task{ID: 7, Kind: clusterupgrade.KindImage, State: state, Detail: detail}
	s.Topo = imageTopo{}
	return s
}

type imageTopo struct{}

func (imageTopo) Servers(context.Context) ([]ServerInfo, error) {
	return []ServerInfo{
		{ID: "kdb-0.kingres-hl.db.svc", Version: "0.3.0", FromImage: true, Orchestrator: "kubernetes", ImageRun: true},
		{ID: "kdb-1.kingres-hl.db.svc", Version: "0.3.0", FromImage: true, Orchestrator: "kubernetes", ImageRun: true},
	}, nil
}
func (imageTopo) Major(context.Context) (int, error) { return 18, nil }

func TestTheStatusOfAnImageRunSaysWhatItAwaitsOnlyWhileItGoesOn(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	marker := "waiting for server kdb-0.kingres-hl.db.svc to run the new image [awaiting kdb-0.kingres-hl.db.svc since 2026-12-05T10:00:00Z] [wait await-image/kdb-0.kingres-hl.db.svc began 2026-12-05T10:00:00Z]"
	for _, st := range []task.State{task.Running, task.Pending} {
		got, err := imageService(t, marker, st).Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Variant != VariantImage || got.Awaiting == nil || got.Awaiting.ServerID != "kdb-0.kingres-hl.db.svc" || !got.Awaiting.Since.Equal(at) {
			t.Errorf("%s: %+v %+v", st, got, got.Awaiting)
		}
		if !got.ImageRun || !got.Servers[0].FromImage || got.Servers[0].Orchestrator != "kubernetes" {
			t.Errorf("%s: %+v", st, got.Servers)
		}
	}
	// a paused, failed, cancelled or done run publishes nothing, even if its detail still has the words (the guard of the design)
	for _, st := range []task.State{task.Paused, task.Failed, task.Done} {
		got, err := imageService(t, marker, st).Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.Awaiting != nil {
			t.Errorf("%s publishes %+v", st, got.Awaiting)
		}
		if got.Variant != VariantImage {
			t.Errorf("%s: variant %q", st, got.Variant)
		}
	}
	// no run at all: no variant, no awaiting
	s, _, _, _, _ := jobService(t)
	s.Topo = imageTopo{}
	got, err := s.Status(ctx)
	if err != nil || got.Variant != "" || got.Awaiting != nil || got.TaskID != nil {
		t.Errorf("%+v %v", got, err)
	}
	// a server of an older version that does not say it has the image run: the cluster has none
	s, _, _, _, _ = jobService(t) // jTopo has one server without the flag
	if got, _ := s.Status(ctx); got.ImageRun {
		t.Errorf("imageRun is true for a server that did not say it")
	}
}

func TestEitherKindIsARunAndNothingElseIs(t *testing.T) {
	for _, k := range []string{clusterupgrade.Kind, clusterupgrade.KindImage} {
		if !isRun(task.Task{Kind: k}) {
			t.Errorf("%s is not a run", k)
		}
	}
	for _, k := range []string{clusterupgrade.KindFetch, "rebalance", ""} {
		if isRun(task.Task{Kind: k}) {
			t.Errorf("%q is a run", k)
		}
	}
}

// startPlanner is a planner whose preflight passes and whose input is the one of the variant it is given; it remembers the driver the preflight was asked about.
type startPlanner struct {
	image  bool
	driver string
}

func (p *startPlanner) Preflight(_ context.Context, v, driver string) (Preflight, error) {
	p.driver = driver
	return Preflight{Version: v, Checks: []Check{{ID: "P1", Status: "ok"}}}, nil
}
func (p *startPlanner) BuildInput(_ context.Context, req StartRequest) (clusterupgrade.Input, error) {
	in := clusterupgrade.Input{Version: req.Version, Servers: []clusterupgrade.Server{{ID: "a", Platform: "deb-amd64", Files: []string{"x.deb"}}}}
	if p.image {
		in = clusterupgrade.Input{Version: req.Version, Servers: []clusterupgrade.Server{{ID: "a"}}, Variant: clusterupgrade.VariantImage, Driver: req.Driver, ApprovedBy: req.ApprovedBy, ImageDigest: req.ImageDigest}
	}
	return in, nil
}
func (p *startPlanner) FetchInput(context.Context, string) (clusterupgrade.FetchInput, error) {
	return clusterupgrade.FetchInput{}, nil
}

func TestTheStartPicksTheKindOfTheVariantAndAsksThePreflightAboutTheDriver(t *testing.T) {
	ctx := context.Background()
	digest := "sha256:" + strings.Repeat("b", 64)
	for _, image := range []bool{false, true} {
		s, tasks, _, repo, _ := jobService(t)
		if err := repo.PutRelease(ctx, ReleaseRec{Version: "0.3.0", Source: "upload", Stored: true, Verified: true}); err != nil {
			t.Fatal(err)
		}
		pl := &startPlanner{image: image}
		s.Planner = pl
		req := StartRequest{Version: "0.3.0", Confirm: "0.3.0", ConfirmBackup: true}
		want := clusterupgrade.Kind
		if image {
			req.Driver, req.ApprovedBy, req.ImageDigest = DriverOperator, "alice", digest
			want = clusterupgrade.KindImage
		}
		if _, err := s.Start(ctx, req, "operator"); err != nil {
			t.Fatalf("image=%v: %v", image, err)
		}
		if len(tasks.started) != 1 || tasks.started[0] != want {
			t.Errorf("image=%v: started %v, want %s", image, tasks.started, want)
		}
		if image && pl.driver != DriverOperator || !image && pl.driver != DriverConsole {
			t.Errorf("image=%v: the preflight was asked about the driver %q", image, pl.driver)
		}
	}
	// a request that names an approver without the driver is refused before anything is read
	s, tasks, _, _, _ := jobService(t)
	s.Planner = &startPlanner{}
	if _, err := s.Start(ctx, StartRequest{Version: "0.3.0", Confirm: "0.3.0", ConfirmBackup: true, ApprovedBy: "alice"}, "x"); err == nil || len(tasks.started) != 0 {
		t.Errorf("approvedBy without the operator driver: %v %v", err, tasks.started)
	}
}

// One run of either kind at a time: an unfinished image run refuses a start of the package kind and the other way round.
func TestOneRunOfEitherKindAtATime(t *testing.T) {
	ctx := context.Background()
	for _, open := range []string{clusterupgrade.Kind, clusterupgrade.KindImage} {
		s, tasks, _, repo, _ := jobService(t)
		_ = repo.PutRelease(ctx, ReleaseRec{Version: "0.3.0", Source: "upload", Stored: true, Verified: true})
		s.Planner = &startPlanner{}
		tasks.open[open] = &task.Task{ID: 3, Kind: open, State: task.Running}
		_, err := s.Start(ctx, StartRequest{Version: "0.3.0", Confirm: "0.3.0", ConfirmBackup: true}, "x")
		wantProblem(t, err, "upgrade_in_progress")
		if len(tasks.started) != 0 {
			t.Errorf("%s open: a run started: %v", open, tasks.started)
		}
	}
}
