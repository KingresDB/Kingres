// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// fakeSwitcher is the part of one server in the switch-on: it records what it was asked and answers like a server with one primary and one standby.
type fakeSwitcher struct {
	mu       sync.Mutex
	host     string
	check    SwitchCheck
	enabled  int
	disabled int
	lastReq  EnableRequest
	failEn   error
	failDis  error
}

func (f *fakeSwitcher) Check(context.Context) (SwitchCheck, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.check
	c.Server, c.Helper, c.HelperOK = f.host, "/opt/kingres/bin/kingres-backup", len(c.Problems) == 0
	return c, nil
}

func (f *fakeSwitcher) Enable(_ context.Context, req EnableRequest) (SwitchReply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failEn != nil {
		return SwitchReply{}, f.failEn
	}
	f.enabled++
	f.lastReq = req
	return SwitchReply{Server: f.host, Instances: []SwitchedInstance{
		{ID: 1, Group: 0, Role: "primary", Reloaded: true, RestartPending: true, Pending: []string{"archive_mode"}},
		{ID: 2, Group: 1, Role: "standby", Reloaded: true, RestartPending: true, Pending: []string{"archive_mode", "shared_buffers"}},
	}}, nil
}

func (f *fakeSwitcher) Disable(context.Context) (SwitchReply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDis != nil {
		return SwitchReply{}, f.failDis
	}
	f.disabled++
	return SwitchReply{Server: f.host, Instances: []SwitchedInstance{{ID: 1, Group: 0, Role: "primary", Reloaded: true}}}, nil
}

// switchRig is a rig whose two servers have a fake switcher.
func switchRig(t *testing.T) (*rig, map[string]*fakeSwitcher, *engine.Fake) {
	t.Helper()
	fakeA, fakeB := engine.NewFake(), engine.NewFake()
	r := newRig(t, fakeA, fakeB, fakeA, map[int]string{0: "a", 1: "b"})
	initFake(t, r, fakeA)
	initFake(t, r, fakeB)
	sw := map[string]*fakeSwitcher{"a": {host: "a"}, "b": {host: "b"}}
	r.workers["a"].Switch, r.workers["b"].Switch = sw["a"], sw["b"]
	// the feature is off until the task switches it on
	if err := catalog.SetEnabled(context.Background(), r.sys, false); err != nil {
		t.Fatal(err)
	}
	return r, sw, fakeA
}

func (r *rig) enabled() bool {
	r.t.Helper()
	on, err := catalog.Enabled(context.Background(), r.sys)
	if err != nil {
		r.t.Fatal(err)
	}
	return on
}

// Switching on writes nothing until every server has said it can take part (design 24, mixed versions): a server of an older package set does not know the call, and a
// server that cannot be asked has not said anything. Either way the task fails with server_requirement_missing, no server is staged and the feature stays off.
func TestTheSwitchOnWritesNothingWhileAServerLacksTheRequirement(t *testing.T) {
	r, sw, _ := switchRig(t)
	in := EnableInput{RepositoryID: r.repoID, RestorePoints: RestorePointChoice{Mode: "aroundBackupsOnly"}}
	disp := r.tasks.Peers.(*Dispatcher)
	inner := disp.Call
	for name, c := range map[string]struct {
		call func(ctx context.Context, server, method, path string, in, out any) error
		want string
	}{
		"an older package set": {func(ctx context.Context, server, method, path string, in, out any) error {
			if server == "b" && strings.Contains(path, "/enable-check") {
				return &internalapi.CallError{Status: http.StatusNotFound, Code: "not_found", Message: "No such call."}
			}
			return inner(ctx, server, method, path, in, out)
		}, "package set"},
		"a server that cannot be asked": {func(ctx context.Context, server, method, path string, in, out any) error {
			if server == "b" {
				return errors.New("the connection to b broke")
			}
			return inner(ctx, server, method, path, in, out)
		}, "cannot be asked"},
	} {
		disp.Call = c.call
		tk := r.run(KindEnable, SubjectSwitch, SwitchSubjectID, in)
		if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "server_requirement_missing" || !strings.Contains(tk.Error.Message, c.want) || !strings.Contains(tk.Error.Message, "b:") {
			t.Fatalf("%s: %s %+v", name, tk.State, tk.Error)
		}
		if sw["a"].enabled != 0 || sw["b"].enabled != 0 || r.enabled() {
			t.Fatalf("%s: something was written (staged %d and %d, enabled %v)", name, sw["a"].enabled, sw["b"].enabled, r.enabled())
		}
	}
	disp.Call = inner

	// a helper that is not there is the same refusal, with the server named
	sw["b"].check.Problems = []string{"the helper /opt/kingres/bin/kingres-backup is not there"}
	tk := r.run(KindEnable, SubjectSwitch, SwitchSubjectID, in)
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "server_requirement_missing" || !strings.Contains(tk.Error.Message, "b: the helper") || sw["a"].enabled != 0 {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	sw["b"].check.Problems = nil
}

// A server whose WAL is on the shared device needs a choice (R-P22-3): without the level of the automatic exit the task refuses before it writes anything, with it the level
// is stored in the settings.
func TestTheSwitchOnNeedsAChoiceForTheSharedWalDevice(t *testing.T) {
	r, sw, _ := switchRig(t)
	sw["b"].check.SharedWALDevice = true
	in := EnableInput{RepositoryID: r.repoID, RestorePoints: RestorePointChoice{Mode: "aroundBackupsOnly"}}
	tk := r.run(KindEnable, SubjectSwitch, SwitchSubjectID, in)
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "wal_device_choice_required" || !strings.Contains(tk.Error.Message, "b") || r.enabled() || sw["a"].enabled != 0 {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	in.AutoAbandonPercent = 75
	tk = r.run(KindEnable, SubjectSwitch, SwitchSubjectID, in)
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	st, err := catalog.LoadSettings(context.Background(), r.sys)
	if err != nil || st.Archive.AutoAbandonPercent != 75 {
		t.Fatalf("%+v %v", st.Archive, err)
	}
	// the helper of the archive line gets the settings in force, with the level
	if sw["a"].lastReq.Settings.Archive.AutoAbandonPercent != 75 {
		t.Fatalf("the server was sent %+v", sw["a"].lastReq.Settings.Archive)
	}
}

// The whole switch-on: the repository is probed from both servers, the feature is on, the default repository is the chosen one, the restore points the administrator
// asked for exist as a schedule (once, however often the task is repeated), both servers were staged, and the card says which instances wait for the restart.
func TestTheSwitchOnStagesEveryServerAndOffersTheRestart(t *testing.T) {
	r, sw, _ := switchRig(t)
	in := EnableInput{RepositoryID: r.repoID, RestorePoints: RestorePointChoice{Mode: "interval", EveryMinutes: 30}}
	for i := 0; i < 2; i++ { // the second run is the repeat of a task that failed half way: it changes nothing more
		tk := r.run(KindEnable, SubjectSwitch, SwitchSubjectID, in)
		if tk.State != task.Done || !strings.Contains(tk.Detail, "restart") {
			t.Fatalf("%d: %s %+v %q", i, tk.State, tk.Error, tk.Detail)
		}
	}
	ctx := context.Background()
	if !r.enabled() || sw["a"].enabled != 2 || sw["b"].enabled != 2 {
		t.Fatalf("enabled %v, staged %d and %d", r.enabled(), sw["a"].enabled, sw["b"].enabled)
	}
	if row := r.repository(); row.State != "ready" || !row.ClusterDefault {
		t.Fatalf("the repository is %s, default %v", row.State, row.ClusterDefault)
	}
	scheds, err := catalog.ListSchedules(ctx, r.sys)
	if err != nil || len(scheds) != 1 || scheds[0].Kind != "restorePoint" || scheds[0].Cron != "*/30 * * * *" || !scheds[0].Enabled || scheds[0].NextRunAt == nil {
		t.Fatalf("%+v %v", scheds, err)
	}
	rd, err := catalog.LoadReadings(ctx, r.sys)
	if err != nil || len(rd) != 2 {
		t.Fatalf("%+v %v", rd, err)
	}
	items := rd["b"].Items
	if len(items) != 2 || !items[0].ArchivePending || items[0].Role != "primary" || items[1].Role != "standby" || len(items[1].Pending) != 2 {
		t.Fatalf("the card of b: %+v", items)
	}
	// "around the backups only" makes no schedule of its own
	r2, _, _ := switchRig(t)
	if tk := r2.run(KindEnable, SubjectSwitch, SwitchSubjectID, EnableInput{RepositoryID: r2.repoID, RestorePoints: RestorePointChoice{Mode: "aroundBackupsOnly"}}); tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if s, err := catalog.ListSchedules(ctx, r2.sys); err != nil || len(s) != 0 {
		t.Fatalf("%+v %v", s, err)
	}
}

// Switching off cancels what runs, switches the archive off on every server and only then records the end in the catalogue: a server that fails leaves the feature on, so the
// switch-off can be asked again; the chains of the lineages are broken and the card is cleared.
func TestTheSwitchOffBreaksTheChainsAndLeavesTheFeatureOnWhenAServerFails(t *testing.T) {
	r, sw, _ := switchRig(t)
	ctx := context.Background()
	if tk := r.run(KindEnable, SubjectSwitch, SwitchSubjectID, EnableInput{RepositoryID: r.repoID, RestorePoints: RestorePointChoice{Mode: "aroundBackupsOnly"}}); tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if _, err := catalog.EnsureLineage(ctx, r.sys, r.repoID, repo.Lineage{GroupID: 0, SystemIdentifier: "7000"}, "t"); err != nil {
		t.Fatal(err)
	}
	var cancelled []int64
	r.tasks.CancelRunning = func(_ context.Context, except int64) (int, error) {
		cancelled = append(cancelled, except)
		return 2, nil
	}

	sw["b"].failDis = errors.New("the instance is gone")
	tk := r.run(KindDisable, SubjectSwitch, SwitchSubjectID, struct{}{})
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "disable_failed" || !strings.Contains(tk.Error.Message, "b") || !r.enabled() {
		t.Fatalf("%s %+v enabled %v", tk.State, tk.Error, r.enabled())
	}
	ls, _ := catalog.ListLineages(ctx, r.sys)
	if len(ls) != 1 || ls[0].State == "chain_broken" {
		t.Fatalf("a failed switch-off broke the chain: %+v", ls)
	}

	sw["b"].failDis = nil
	tk = r.run(KindDisable, SubjectSwitch, SwitchSubjectID, struct{}{})
	if tk.State != task.Done || r.enabled() || len(cancelled) != 2 || cancelled[1] != tk.ID {
		t.Fatalf("%s %+v enabled %v cancelled %v (task %d)", tk.State, tk.Error, r.enabled(), cancelled, tk.ID)
	}
	if ls, _ = catalog.ListLineages(ctx, r.sys); len(ls) != 1 || ls[0].State != "chain_broken" {
		t.Fatalf("%+v", ls)
	}
	rd, err := catalog.LoadReadings(ctx, r.sys)
	if err != nil {
		t.Fatal(err)
	}
	for s, x := range rd {
		if len(x.Items) != 0 {
			t.Fatalf("the card of %s is not cleared: %+v", s, x.Items)
		}
	}
	if sw["a"].disabled != 2 || sw["b"].disabled != 1 {
		t.Fatalf("switched off %d and %d times", sw["a"].disabled, sw["b"].disabled)
	}
}

func TestACronForAnIntervalIsOnlyOneThatCanBeSaid(t *testing.T) {
	for n, want := range map[int]string{5: "*/5 * * * *", 30: "*/30 * * * *", 60: "0 */1 * * *", 360: "0 */6 * * *", 1440: "0 0 * * *"} {
		if got, err := CronOfInterval(n); err != nil || got != want {
			t.Errorf("%d: %q %v", n, got, err)
		}
	}
	for _, n := range []int{0, 1, 4, 7, 45, 90, 600, 1441, 2880} {
		if _, err := CronOfInterval(n); err == nil {
			t.Errorf("%d minutes was accepted", n)
		}
	}
}

type sinkCall struct{ op, kind, severity, subject string }

type fakeSink struct{ calls []sinkCall }

func (f *fakeSink) Raise(_ context.Context, kind, severity, subject, _ string) error {
	f.calls = append(f.calls, sinkCall{"raise", kind, severity, subject})
	return nil
}
func (f *fakeSink) Clear(_ context.Context, kind, subject string) error {
	f.calls = append(f.calls, sinkCall{"clear", kind, "", subject})
	return nil
}

// Three restore points that failed in a row raise restorePointFailing (design 11.2 step 3), the next one that succeeds clears it, and so does the switch-off; two failures
// raise nothing and a success in between starts the count again.
func TestRestorePointFailingIsRaisedAfterThreeFailuresInARow(t *testing.T) {
	r, _, _ := switchRig(t)
	ctx := context.Background()
	sink := &fakeSink{}
	r.tasks.Alerts = sink
	raised := func() int {
		n := 0
		for _, c := range sink.calls {
			if c.op == "raise" {
				n++
			}
		}
		return n
	}
	r.tasks.noteFailures(ctx, false)
	r.tasks.noteFailures(ctx, false)
	if raised() != 0 {
		t.Fatalf("raised after two failures: %+v", sink.calls)
	}
	r.tasks.noteFailures(ctx, true) // a success starts the count again
	r.tasks.noteFailures(ctx, false)
	r.tasks.noteFailures(ctx, false)
	if raised() != 0 {
		t.Fatalf("a success in between did not start the count again: %+v", sink.calls)
	}
	r.tasks.noteFailures(ctx, false)
	if raised() != 1 || sink.calls[len(sink.calls)-1] != (sinkCall{"raise", "restorePointFailing", "warning", "cluster"}) {
		t.Fatalf("%+v", sink.calls)
	}
	sink.calls = nil
	r.tasks.noteFailures(ctx, true)
	if len(sink.calls) != 1 || sink.calls[0] != (sinkCall{"clear", "restorePointFailing", "", "cluster"}) {
		t.Fatalf("%+v", sink.calls)
	}
	// the switch-off clears it too and forgets the count
	r.tasks.noteFailures(ctx, false)
	r.tasks.noteFailures(ctx, false)
	r.tasks.noteFailures(ctx, false)
	if tk := r.run(KindEnable, SubjectSwitch, SwitchSubjectID, EnableInput{RepositoryID: r.repoID, RestorePoints: RestorePointChoice{Mode: "aroundBackupsOnly"}}); tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	sink.calls = nil
	if tk := r.run(KindDisable, SubjectSwitch, SwitchSubjectID, struct{}{}); tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if len(sink.calls) != 1 || sink.calls[0].op != "clear" {
		t.Fatalf("%+v", sink.calls)
	}
	if n, err := catalog.GetStateInt(ctx, r.sys, "restorepoint.failures"); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

// The service refuses an encrypted repository whose recovery sheet was never checked; the task asks again before it writes anything, because time has passed: the repository may
// have been made encrypted, or the sheet checked, after the request was answered.
func TestTheSwitchOnTaskRefusesASheetThatWasNeverChecked(t *testing.T) {
	r, sw, _ := switchRig(t)
	ctx := context.Background()
	if _, err := r.sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET encryption = '{"mode":"shared-key"}' WHERE id = $1`, r.repoID); err != nil {
		t.Fatal(err)
	}
	in := EnableInput{RepositoryID: r.repoID, RestorePoints: RestorePointChoice{Mode: "aroundBackupsOnly"}}
	tk := r.run(KindEnable, SubjectSwitch, SwitchSubjectID, in)
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "key_sheet_unchecked" {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if sw["a"].enabled != 0 || sw["b"].enabled != 0 || r.enabled() {
		t.Fatalf("something was written (staged %d and %d, enabled %v)", sw["a"].enabled, sw["b"].enabled, r.enabled())
	}
}
