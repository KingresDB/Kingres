// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/hostcheck"
)

type hostFake struct {
	mu    sync.Mutex
	calls int
	err   error
	delay time.Duration
}

func (f *hostFake) HostReport(_ context.Context, server string) (hostcheck.HugePagesInfo, error) {
	f.mu.Lock()
	f.calls++
	err, d := f.err, f.delay
	f.mu.Unlock()
	time.Sleep(d)
	if err != nil {
		return hostcheck.HugePagesInfo{}, err
	}
	n := int64(512)
	return hostcheck.HugePagesInfo{HugePagesSetting: "try", Status: "on", Instances: []hostcheck.InstancePages{{InstanceID: 1, NeededPages: &n, PlannedSource: "none"}},
		Recommendations: []hostcheck.RecommendationView{}}, nil
}

// getHostReport answers from the stored report and reads no server; before the first reading it is empty and has no time.
func TestTheHostReportIsStoredAndReadWithoutReadingAServer(t *testing.T) {
	r := newWalRig(t, nil, nil)
	f := &hostFake{}
	r.o.Host = f
	ctx := context.Background()
	got, err := r.o.GetHostReport(ctx)
	if err != nil || got.GeneratedAt != nil || len(got.Servers) != 0 {
		t.Fatalf("before the first reading: %+v %v", got, err)
	}
	rep, err := r.o.RefreshHostReport(ctx)
	if err != nil || rep.GeneratedAt == nil || len(rep.Servers) != 1 || !rep.Servers[0].Reachable || rep.Servers[0].HugePages == nil || rep.Servers[0].ServerID != "s1" {
		t.Fatalf("refresh: %+v %v", rep, err)
	}
	if f.calls != 1 {
		t.Fatalf("the server was read %d times", f.calls)
	}
	got, err = r.o.GetHostReport(ctx)
	if err != nil || got.GeneratedAt == nil || !got.GeneratedAt.Equal(*rep.GeneratedAt) || got.Servers[0].HugePages == nil || *got.Servers[0].HugePages.Instances[0].NeededPages != 512 {
		t.Fatalf("get: %+v %v", got, err)
	}
	if f.calls != 1 {
		t.Fatalf("a get read a server: %d calls", f.calls)
	}
}

// A server that cannot be read is in the report as not reachable, with no figures.
func TestAHostThatCannotBeReadIsReportedNotReachable(t *testing.T) {
	r := newWalRig(t, nil, nil)
	r.o.Host = &hostFake{err: errors.New("no answer")}
	rep, err := r.o.RefreshHostReport(context.Background())
	if err != nil || len(rep.Servers) != 1 || rep.Servers[0].Reachable || rep.Servers[0].HugePages != nil {
		t.Fatalf("%+v %v", rep, err)
	}
	// A cluster that cannot reach the hosts at all (no remote) says the same.
	r.o.Host = nil
	rep, err = r.o.RefreshHostReport(context.Background())
	if err != nil || rep.Servers[0].Reachable {
		t.Fatalf("%+v %v", rep, err)
	}
}

// Single flight: refreshes that arrive while one runs wait for it and return what it stored; the host is read once.
func TestConcurrentRefreshesOfTheHostReportReadTheHostOnce(t *testing.T) {
	r := newWalRig(t, nil, nil)
	f := &hostFake{delay: 300 * time.Millisecond}
	r.o.Host = f
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.o.RefreshHostReport(context.Background()); err != nil {
				t.Error(err)
			}
		}()
		time.Sleep(20 * time.Millisecond)
	}
	wg.Wait()
	if f.calls != 1 {
		t.Fatalf("the host was read %d times by three refreshes in a row", f.calls)
	}
}
