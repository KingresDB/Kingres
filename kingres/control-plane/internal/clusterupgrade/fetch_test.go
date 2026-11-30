// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

type fakeFetcher struct {
	mu       sync.Mutex
	log      []string
	fetchErr error
	verify   map[string][]error
}

func (f *fakeFetcher) Fetch(_ context.Context, in FetchInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "fetch "+in.Version)
	return f.fetchErr
}

func (f *fakeFetcher) VerifyOn(_ context.Context, _ FetchInput, s Server) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "verify "+s.ID)
	if q := f.verify[s.ID]; len(q) > 0 {
		f.verify[s.ID] = q[1:]
		return q[0]
	}
	return nil
}

func fetchRig(t *testing.T, f Fetcher) (*task.Engine, task.Task) {
	clk := newFClock()
	st := task.NewMemStoreClock(clk.Now)
	eng, err := task.NewEngine(st, []task.Definition{FetchDefinition(f)}, task.Options{Holder: "A", Lease: 30 * time.Second, Now: clk.Now, StoreTries: 1, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	in := FetchInput{Version: "0.3.0", Major: 18, Servers: servers3()}
	tk, err := eng.Submit(context.Background(), KindFetch, task.Subject{Type: SubjectType, ID: SubjectFetchID}, in, "admin")
	if err != nil {
		t.Fatal(err)
	}
	return eng, tk
}

func TestFetchFetchesThenEveryServerVerifies(t *testing.T) {
	f := &fakeFetcher{}
	eng, tk := fetchRig(t, f)
	var names []string
	for _, s := range tk.Steps {
		names = append(names, s.Name)
	}
	if strings.Join(names, "|") != "Fetch the files of the release|Verify on server 10.0.0.1|Verify on server 10.0.0.2|Verify on server 10.0.0.3" {
		t.Fatalf("%v", names)
	}
	if _, err := eng.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := eng.Get(context.Background(), tk.ID)
	if got.State != task.Done || strings.Join(f.log, ",") != "fetch 0.3.0,verify 10.0.0.1,verify 10.0.0.2,verify 10.0.0.3" {
		t.Fatalf("%s %+v %v", got.State, got.Error, f.log)
	}
}

func TestAFetchThatFailsEndsWithItsCodeAndABusyHelperPauses(t *testing.T) {
	f := &fakeFetcher{fetchErr: errors.New("the signed sums do not verify")}
	eng, tk := fetchRig(t, f)
	_, _ = eng.RunOnce(context.Background())
	got, _ := eng.Get(context.Background(), tk.ID)
	if got.State != task.Failed || got.Error.Code != CodeFetchFailed || len(f.log) != 1 {
		t.Fatalf("%s %+v %v", got.State, got.Error, f.log)
	}
	f = &fakeFetcher{verify: map[string][]error{"10.0.0.2": {&HelperError{Server: "10.0.0.2", Code: CodeBusy, Msg: "copying"}}}}
	eng, tk = fetchRig(t, f)
	_, _ = eng.RunOnce(context.Background())
	got, _ = eng.Get(context.Background(), tk.ID)
	if got.State != task.Paused || !strings.Contains(got.Detail, "busy copying") {
		t.Fatalf("%s %q", got.State, got.Detail)
	}
	if err := eng.Resume(context.Background(), tk.ID); err != nil {
		t.Fatal(err)
	}
	_, _ = eng.RunOnce(context.Background())
	if got, _ := eng.Get(context.Background(), tk.ID); got.State != task.Done {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
	f = &fakeFetcher{verify: map[string][]error{"10.0.0.1": {&HelperError{Server: "10.0.0.1", Code: CodeHash, Msg: "x"}}}}
	eng, tk = fetchRig(t, f)
	_, _ = eng.RunOnce(context.Background())
	if got, _ := eng.Get(context.Background(), tk.ID); got.State != task.Failed || got.Error.Code != CodeFetchFailed {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}

func TestFetchInputIsValidated(t *testing.T) {
	ok := FetchInput{Version: "0.3.0", Major: 18, Servers: servers3()}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*FetchInput){
		"version": func(i *FetchInput) { i.Version = "x" }, "major": func(i *FetchInput) { i.Major = 17 }, "no servers": func(i *FetchInput) { i.Servers = nil },
		"twice": func(i *FetchInput) { i.Servers[1].ID = i.Servers[0].ID }, "no platform": func(i *FetchInput) { i.Servers = []Server{{ID: "a"}} },
	} {
		in := ok
		in.Servers = append([]Server(nil), ok.Servers...)
		mod(&in)
		if in.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// A build without a backend: the preflight is blocked with the reason, so that a start is refused before anything is done; no step can run.
func TestAnUnavailableBackendBlocksThePreflight(t *testing.T) {
	clk := newFClock()
	st := task.NewMemStoreClock(clk.Now)
	eng, err := task.NewEngine(st, []task.Definition{Definition(Deps{Cluster: Unavailable{}})}, task.Options{Holder: "A", Lease: 30 * time.Second, Now: clk.Now, StoreTries: 1, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	tk, err := eng.Submit(context.Background(), Kind, task.Subject{Type: SubjectType, ID: SubjectID}, Input{Version: "0.3.0", Servers: servers3(), SysdbVersion: 61}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = eng.RunOnce(context.Background())
	got, _ := eng.Get(context.Background(), tk.ID)
	if got.State != task.Failed || got.Error.Code != CodeBlocked || !strings.Contains(got.Error.Message, "not built") {
		t.Fatalf("%s %+v", got.State, got.Error)
	}
}
