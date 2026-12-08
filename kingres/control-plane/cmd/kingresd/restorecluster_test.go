// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/clusterhooks"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
)

type twoServers struct{}

func (twoServers) Servers(context.Context) ([]string, error) { return []string{"a", "b", "c"}, nil }
func (twoServers) Primaries(context.Context) (map[int]string, error) {
	return map[int]string{0: "a", 1: "b"}, nil
}

// restoreRig is a cluster of three servers as the adapter of the restore sees it: this server is a, the quiesce answers as the test says, and the other servers record that
// they were asked to exit.
type restoreRig struct {
	rc      *restoreCluster
	mu      sync.Mutex
	asked   []string
	exits   int
	quiesce failover.QuiesceAnswer
	quErr   error
	exitErr map[string]error
}

func newRestoreRig(t *testing.T) *restoreRig {
	t.Helper()
	r := &restoreRig{exitErr: map[string]error{}}
	calls := newCallTable()
	calls.Register("POST /failover/quiesce", func(_ context.Context, _ string, body []byte) (any, error) {
		var q failover.QuiesceRequest
		_ = json.Unmarshal(body, &q)
		r.mu.Lock()
		r.asked = append(r.asked, "quiesce "+itoaG(q.Group)+" term "+itoaG(int32(q.ExpectedTerm)))
		r.mu.Unlock()
		return r.quiesce, r.quErr
	})
	calls.Register("POST /failover/unquiesce", func(_ context.Context, _ string, body []byte) (any, error) {
		var q failover.QuiesceRequest
		_ = json.Unmarshal(body, &q)
		r.mu.Lock()
		r.asked = append(r.asked, "unquiesce "+itoaG(q.Group))
		r.mu.Unlock()
		return struct{}{}, nil
	})
	disp := &jobs.Dispatcher{Self: "a", Worker: &jobs.Worker{Self: "a"}, Topology: twoServers{}}
	disp.Call = func(_ context.Context, server, _, path string, _, _ any) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.asked = append(r.asked, path+"@"+server)
		return r.exitErr[server]
	}
	r.rc = &restoreCluster{self: "a", topo: twoServers{}, peers: &foPeers{self: "a", calls: calls}, disp: disp, exitSelf: func() { r.mu.Lock(); r.exits++; r.mu.Unlock() }, exitWait: 20 * time.Millisecond}
	return r
}

type onlyA struct{ twoServers }

func (onlyA) Primaries(context.Context) (map[int]string, error) {
	return map[int]string{0: "a", 1: "a"}, nil
}

func itoaG(n int32) string { b, _ := json.Marshal(n); return string(b) }

// The hold goes through the quiesce call of the failover with no term (the restore does not know it), a group whose sessions are not all gone is asked again, and the release
// goes through the unquiesce call.
func TestTheHoldOfTheRestoreIsTheQuiesceOfTheFailoverWithNoTerm(t *testing.T) {
	r := newRestoreRig(t)
	ctx := context.Background()
	r.quiesce = failover.QuiesceAnswer{Quiesced: true}
	if n, err := r.rc.Quiesce(ctx, "a", 1); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	r.quiesce = failover.QuiesceAnswer{Quiesced: false, Remaining: 4}
	if n, err := r.rc.Quiesce(ctx, "a", 1); err != nil || n != 4 {
		t.Fatalf("%d %v", n, err)
	}
	r.quiesce = failover.QuiesceAnswer{} // not held and no count: not done
	if n, err := r.rc.Quiesce(ctx, "a", 1); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	r.quErr = errors.New("this server runs no primary of the group")
	if _, err := r.rc.Quiesce(ctx, "a", 1); err == nil {
		t.Fatal("a quiesce that failed was taken for a hold")
	}
	if err := r.rc.Unquiesce(ctx, "a", 1); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.asked, ","); !strings.HasPrefix(got, "quiesce 1 term -1,") || !strings.HasSuffix(got, "unquiesce 1") {
		t.Fatalf("%s", got)
	}
	// the hooks over this cluster hold both groups (both primaries run here: a call to another server needs the connection of a running cluster)
	r.rc.topo = onlyA{}
	r.quErr, r.asked = nil, nil
	r.quiesce = failover.QuiesceAnswer{Quiesced: true}
	h := &clusterhooks.Hooks{C: r.rc, Poll: time.Millisecond}
	if err := h.Hold(ctx); err != nil || len(r.asked) != 2 {
		t.Fatalf("%v %v", err, r.asked)
	}
}

// The other servers are asked to exit and this one is not; this one exits through its own signal and says so when the process is still there after the wait.
func TestTheManagersAreAskedToExitTheOthersFirstAndThisOneBySignal(t *testing.T) {
	r := newRestoreRig(t)
	ctx := context.Background()
	if err := r.rc.RestartOthers(ctx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.asked, ","); got != "/backup/restore/exit@b,/backup/restore/exit@c" || r.exits != 0 {
		t.Fatalf("%s (%d exits)", got, r.exits)
	}
	r.exitErr["c"] = errors.New("the connection broke")
	err := r.rc.RestartOthers(ctx)
	if err == nil || !strings.Contains(err.Error(), "c: ") || strings.Contains(err.Error(), "b: ") {
		t.Fatalf("a server that could not be asked is named: %v", err)
	}
	if err := r.rc.RestartSelf(ctx); err == nil || r.exits != 1 {
		t.Fatalf("a process that did not exit must say so: %v (%d exits)", err, r.exits)
	}
}
