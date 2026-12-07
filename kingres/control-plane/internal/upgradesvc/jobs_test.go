// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// jt is the version that the server of the test runs.
var jt = "0.2.0"

type jTopo struct{}

func (jTopo) Servers(context.Context) ([]ServerInfo, error) {
	return []ServerInfo{{ID: "10.0.0.1", Version: jt, Platform: "deb-amd64"}}, nil
}
func (jTopo) Major(context.Context) (int, error) { return 18, nil }

type jTasks struct {
	started []string
	open    map[string]*task.Task
}

func (j *jTasks) Start(_ context.Context, kind, _, _ string, in any, _ string) (task.Task, error) {
	j.started = append(j.started, kind)
	return task.Task{ID: int64(len(j.started)), Kind: kind}, nil
}
func (j *jTasks) Get(context.Context, int64) (task.Task, error) { return task.Task{}, task.ErrNotFound }
func (j *jTasks) Resume(context.Context, int64) error           { return nil }
func (j *jTasks) Cancel(context.Context, int64) error           { return nil }
func (j *jTasks) Unfinished(_ context.Context, kind string) (*task.Task, error) {
	return j.open[kind], nil
}

type jSource struct {
	calls int
	fail  error
}

func (j *jSource) List(context.Context, int, string, string) ([]githubrel.Release, string, bool, error) {
	j.calls++
	if j.fail != nil {
		return nil, "", false, j.fail
	}
	return []githubrel.Release{{Tag: "kingres-0.3.0-pg18", Version: "0.3.0", Major: 18}}, "", false, nil
}

type jPlanner struct{}

func (jPlanner) Preflight(context.Context, string, string) (Preflight, error) {
	return Preflight{}, nil
}
func (jPlanner) BuildInput(context.Context, StartRequest) (clusterupgrade.Input, error) {
	return clusterupgrade.Input{}, nil
}
func (jPlanner) FetchInput(_ context.Context, v string) (clusterupgrade.FetchInput, error) {
	return clusterupgrade.FetchInput{Version: v, Major: 18}, nil
}

func jobService(t *testing.T) (*Service, *jTasks, *jSource, *MemRepo, *time.Time) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tasks := &jTasks{open: map[string]*task.Task{}}
	src := &jSource{}
	repo := NewMemRepo()
	dir := t.TempDir()
	s := &Service{Repo: repo, Topo: jTopo{}, Tasks: tasks, Source: src, Planner: jPlanner{}, Uploads: &Uploads{Root: dir + "/uploads"}, Store: &upgradestore.Store{Root: dir + "/store"}}
	s.Now = func() time.Time { return now }
	s.WireUploads()
	return s, tasks, src, repo, &now
}

func TestTheCheckRunsOnlyWhenEnabledAndDue(t *testing.T) {
	ctx := context.Background()
	s, _, src, repo, now := jobService(t)
	if _, err := s.Tick(ctx); err != nil || src.calls != 0 {
		t.Fatalf("a cluster that never turned the check on asked GitHub: %d %v", src.calls, err)
	}
	if err := repo.PutSettings(ctx, Settings{CheckEnabled: true, CheckIntervalSeconds: 7200}); err != nil {
		t.Fatal(err)
	}
	if did, _ := s.Tick(ctx); src.calls != 1 || !strings.Contains(strings.Join(did, ","), "checked") {
		t.Fatalf("the first check: %d %v", src.calls, did)
	}
	*now = now.Add(time.Hour)
	s.Tick(ctx)
	if src.calls != 1 {
		t.Errorf("asked again before the interval: %d", src.calls)
	}
	*now = now.Add(time.Hour + time.Minute)
	s.Tick(ctx)
	if src.calls != 2 {
		t.Errorf("not asked after the interval: %d", src.calls)
	}
	// GitHub cannot be reached: the pass says so, the time of the attempt counts, and the next try is after the interval
	src.fail = errors.New("no route")
	*now = now.Add(3 * time.Hour)
	did, err := s.Tick(ctx)
	if err != nil || !strings.Contains(strings.Join(did, ","), "check failed") || src.calls != 3 {
		t.Fatalf("%v %v %d", did, err, src.calls)
	}
	*now = now.Add(10 * time.Minute)
	s.Tick(ctx)
	if src.calls != 3 {
		t.Errorf("a failed check was repeated at once: %d", src.calls)
	}
}

func TestTheFetchRunsOnlyWhenEnabledAndNothingIsUnfinished(t *testing.T) {
	ctx := context.Background()
	s, tasks, _, repo, _ := jobService(t)
	if err := repo.PutRelease(ctx, ReleaseRec{Version: "0.3.0", Source: "github"}); err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx)
	if len(tasks.started) != 0 {
		t.Fatalf("fetched without the setting: %v", tasks.started)
	}
	_ = repo.PutSettings(ctx, Settings{CheckIntervalSeconds: 86400, FetchEnabled: true})
	tasks.open[clusterupgrade.Kind] = &task.Task{ID: 5, Kind: clusterupgrade.Kind}
	s.Tick(ctx)
	if len(tasks.started) != 0 {
		t.Fatalf("fetched while a run is unfinished: %v", tasks.started)
	}
	delete(tasks.open, clusterupgrade.Kind)
	if did, _ := s.Tick(ctx); len(tasks.started) != 1 || tasks.started[0] != clusterupgrade.KindFetch || !strings.Contains(strings.Join(did, ","), "fetching 0.3.0") {
		t.Fatalf("%v %v", tasks.started, did)
	}
	// stored: nothing to fetch
	if _, err := s.Store.Put("0.3.0", 18, "f", strings.NewReader("x"), -1); err != nil {
		t.Fatal(err)
	}
	_ = repo.PutRelease(ctx, ReleaseRec{Version: "0.3.0", Source: "github", Stored: true})
	tasks.started = nil
	s.Tick(ctx)
	if len(tasks.started) != 0 {
		t.Errorf("fetched what is stored: %v", tasks.started)
	}
}

func TestTheJanitorKeepsWhatIsUsedAndEverythingWhileMixed(t *testing.T) {
	defer func() { jt = "0.2.0" }()
	ctx := context.Background()
	s, tasks, _, repo, _ := jobService(t)
	// 0.1.0 is older than the oldest server (0.2.0): installed already, nothing to upgrade to. The others are newer.
	for _, v := range []string{"0.1.0", "0.3.0", "0.4.0", "0.5.0"} {
		if _, err := s.Store.Put(v, 18, "f", strings.NewReader("x"), -1); err != nil {
			t.Fatal(err)
		}
		old(t, s, v)
	}
	s.Tick(ctx)
	if got, _ := s.Store.List("0.1.0", 18); len(got) != 0 {
		t.Errorf("a release that every server runs already was kept: %v", got)
	}
	for _, v := range []string{"0.3.0", "0.4.0", "0.5.0"} {
		if got, _ := s.Store.List(v, 18); len(got) != 1 {
			t.Errorf("a release that the cluster can still be upgraded to was removed: %s", v)
		}
	}
	// the cluster is at 0.4.0: what is not newer goes, unless a task uses it
	jt = "0.4.0"
	tasks.open[clusterupgrade.Kind] = &task.Task{ID: 5, Kind: clusterupgrade.Kind, Input: []byte(`{"version":"0.3.0"}`)}
	s.Tick(ctx)
	if got, _ := s.Store.List("0.3.0", 18); len(got) != 1 {
		t.Error("the release of an unfinished run was removed")
	}
	if got, _ := s.Store.List("0.4.0", 18); len(got) != 0 {
		t.Error("a release that is installed everywhere stays for ever")
	}
	// mixed: everything stays
	delete(tasks.open, clusterupgrade.Kind)
	if err := repo.SetMixed(ctx, "0.5.0"); err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx)
	for _, v := range []string{"0.3.0", "0.5.0"} {
		if got, _ := s.Store.List(v, 18); len(got) != 1 {
			t.Errorf("a release was removed while the cluster is mixed: %s", v)
		}
	}
	_ = repo.ClearState(ctx)
	jt = "0.5.0"
	s.Tick(ctx)
	if got, _ := s.Store.List("0.5.0", 18); len(got) != 0 {
		t.Errorf("a release stayed after the state was cleared and every server runs it: %v", got)
	}
}

// old makes the files of a release a few days old: a release that was written a moment ago is never removed.
func old(t *testing.T, s *Service, v string) {
	t.Helper()
	dir, _ := s.Store.Dir(v, 18)
	past := time.Now().Add(-72 * time.Hour)
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		_ = os.Chtimes(filepath.Join(dir, e.Name()), past, past)
	}
	_ = os.Chtimes(dir, past, past)
}

// The flow of the console: fetch, look, start. The release that a fetch brought is there when the administrator starts, however many ticks pass, and one that was written a
// moment ago is never taken; a release whose files are gone is marked so and fetched again.
func TestAFetchedReleaseIsStillThereWhenTheRunStarts(t *testing.T) {
	defer func() { jt = "0.2.0" }()
	ctx := context.Background()
	s, _, _, repo, _ := jobService(t)
	jt = "0.2.0"
	if _, err := s.Store.Put("0.3.0", 18, "f", strings.NewReader("x"), -1); err != nil {
		t.Fatal(err)
	}
	_ = repo.PutRelease(ctx, ReleaseRec{Version: "0.3.0", Source: "github", Stored: true, Verified: true})
	for i := 0; i < 3; i++ {
		if _, err := s.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.Store.List("0.3.0", 18); len(got) != 1 {
		t.Fatalf("the fetched release was removed by the janitor: %v", got)
	}
	// a release that is as old as the oldest server is not an upgrade; one that a few days of waiting made old is still newer than the cluster
	old(t, s, "0.3.0")
	_, _ = s.Tick(ctx)
	if got, _ := s.Store.List("0.3.0", 18); len(got) != 1 {
		t.Error("a release that is newer than the cluster was removed for its age")
	}
	// the files are removed by hand: the record follows
	_ = s.Store.Delete("0.3.0", 18)
	_, _ = s.Tick(ctx)
	recs, _ := repo.Releases(ctx)
	if len(recs) != 1 || recs[0].Stored || recs[0].Verified {
		t.Errorf("a release without files is still marked stored: %+v", recs)
	}
}

func TestTheJanitorOfTheUploadsRemovesTheOnesThatReceivedNothing(t *testing.T) {
	s, _, _, _, now := jobService(t)
	s.Uploads.Now = func() time.Time { return *now }
	up, err := s.Uploads.Create(CreateUploadRequest{FileName: SumsName, SizeBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	// young: kept
	s.Tick(context.Background())
	if _, err := s.Uploads.Get(up.UploadID); err != nil {
		t.Fatalf("a young upload was removed: %v", err)
	}
	old := now.Add(-49 * time.Hour) // the clock of the service is fixed, so the age is read from it, not from the real clock
	if err := os.Chtimes(s.Uploads.dir(up.UploadID)+"/data", old, old); err != nil {
		t.Fatal(err)
	}
	s.Tick(context.Background())
	if _, err := s.Uploads.Get(up.UploadID); err == nil {
		t.Error("an upload that received nothing for 48 hours was kept")
	}
}

// The janitor tells the other servers which releases stay: the same rule as for the own store, and a failure of one is told in the answer of the job, not an error.
func TestTheJanitorAsksTheOtherServersToCleanWithTheSameRule(t *testing.T) {
	jt = "0.5.0"
	defer func() { jt = "0.2.0" }()
	ctx := context.Background()
	s, tasks, _, repo, _ := jobService(t)
	_ = repo.PutRelease(ctx, ReleaseRec{Version: "0.4.0", Source: "github"})
	_ = repo.PutRelease(ctx, ReleaseRec{Version: "0.5.0", Source: "github"})
	tasks.open[clusterupgrade.Kind] = &task.Task{ID: 5, Kind: clusterupgrade.Kind, Input: []byte(`{"version":"0.4.0"}`)}
	var kept []string
	var fail error
	s.Clean = func(_ context.Context, keep func(string, int) bool) error {
		for _, v := range []string{"0.4.0", "0.5.0"} {
			if keep(v, 18) {
				kept = append(kept, v)
			}
		}
		return fail
	}
	did, err := s.Tick(ctx)
	if err != nil || len(kept) != 1 || kept[0] != "0.4.0" {
		t.Fatalf("kept %v did %v err %v", kept, did, err)
	}
	fail = errors.New("server 10.0.0.3: down")
	did, err = s.Tick(ctx)
	if err != nil || !strings.Contains(strings.Join(did, ";"), "10.0.0.3") {
		t.Errorf("%v %v", did, err)
	}
}

// A scheduled fetch that does not end with the release stored waits twice as long each time (ten minutes, twenty, ...), and starts from ten again when the release is stored.
func TestAFailingScheduledFetchBacksOff(t *testing.T) {
	ctx := context.Background()
	s, tasks, _, repo, now := jobService(t)
	_ = repo.PutRelease(ctx, ReleaseRec{Version: "0.3.0", Source: "github"})
	_ = repo.PutSettings(ctx, Settings{CheckIntervalSeconds: 86400, FetchEnabled: true})
	started := func() int { n := len(tasks.started); return n }
	s.Tick(ctx)
	if started() != 1 {
		t.Fatalf("the first attempt: %v", tasks.started)
	}
	s.Tick(ctx) // the task was not unfinished and the release is not stored: the same minute
	*now = now.Add(5 * time.Minute)
	s.Tick(ctx)
	if started() != 1 {
		t.Errorf("an attempt after 5 minutes: %v", tasks.started)
	}
	*now = now.Add(6 * time.Minute) // 11 minutes since the first
	s.Tick(ctx)
	if started() != 2 {
		t.Fatalf("the second attempt after 10 minutes: %v", tasks.started)
	}
	*now = now.Add(15 * time.Minute) // 15 since the second: it needs 20
	s.Tick(ctx)
	if started() != 2 {
		t.Errorf("the third attempt came after 15 of 20 minutes: %v", tasks.started)
	}
	*now = now.Add(6 * time.Minute)
	s.Tick(ctx)
	if started() != 3 {
		t.Errorf("the third attempt after 21 minutes: %v", tasks.started)
	}
	// stored: the failures are forgotten
	if _, err := s.Store.Put("0.3.0", 18, "f", strings.NewReader("x"), -1); err != nil {
		t.Fatal(err)
	}
	_ = repo.PutRelease(ctx, ReleaseRec{Version: "0.3.0", Source: "github", Stored: true})
	s.Tick(ctx)
	if s.back.fails["0.3.0"] != 0 {
		t.Errorf("the failures stay: %v", s.back.fails)
	}
}

type limitedSource struct {
	calls int
	until time.Time
}

func (l *limitedSource) List(context.Context, int, string, string) ([]githubrel.Release, string, bool, error) {
	l.calls++
	return nil, "", false, &githubrel.RateLimitError{Until: l.until}
}

// GitHub names the time of the next request: the scheduled check and fetch wait for it, and "check now" still asks.
func TestTheScheduledJobsWaitForTheRateLimitOfGitHub(t *testing.T) {
	ctx := context.Background()
	s, _, _, repo, now := jobService(t)
	src := &limitedSource{until: now.Add(40 * time.Minute)}
	s.Source = src
	_ = repo.PutSettings(ctx, Settings{CheckEnabled: true, CheckIntervalSeconds: 3600, FetchEnabled: true})
	s.Tick(ctx)
	if src.calls != 1 {
		t.Fatalf("the first check: %d", src.calls)
	}
	*now = now.Add(2 * time.Hour) // the interval passed, the limit not yet over? it is: the limit was 40 minutes
	src.until = now.Add(30 * time.Minute)
	s.Tick(ctx)
	if src.calls != 2 {
		t.Fatalf("the check after the limit and the interval: %d", src.calls)
	}
	*now = now.Add(2 * time.Hour)
	// held off again by the second answer until now-1.5h+30m: over. Make a fresh limit that has not passed.
	s.holdOff(now.Add(time.Hour))
	s.Tick(ctx)
	if src.calls != 2 {
		t.Errorf("a check while GitHub refuses: %d", src.calls)
	}
	if _, err := s.Check(ctx); err == nil {
		t.Error("check now should report the refusal")
	}
	if src.calls != 3 {
		t.Errorf("check now asked %d times", src.calls)
	}
}

// The notes are cut on a character boundary: a three-byte character on the limit is dropped, never split.
func TestTheNotesAreCutOnACharacterBoundary(t *testing.T) {
	s := strings.Repeat("a", 59999) + "\u0627\u0628" // the first letter takes the bytes 59999 and 60000
	got := cut(s, 60000)
	if !utf8.ValidString(got) || len(got) > 60000 || len(got) != 59999 {
		t.Errorf("%d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	if cut("short", 60000) != "short" {
		t.Error("a short text was changed")
	}
	if got := cut(strings.Repeat("\U0001F600", 20), 10); !utf8.ValidString(got) || len(got) != 8 {
		t.Errorf("%q", got)
	}
}
