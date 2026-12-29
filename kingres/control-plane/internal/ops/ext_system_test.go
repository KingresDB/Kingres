// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
)

type sysListFanout struct{ ids []string }

func (f sysListFanout) Others(context.Context) ([]OtherServer, error) {
	var out []OtherServer
	for _, id := range f.ids {
		out = append(out, OtherServer{ID: id})
	}
	return out, nil
}
func (sysListFanout) Apply(context.Context, string, string, any) error    { return nil }
func (sysListFanout) Register(context.Context, string, OtherServer) error { return nil }

func systemUpdateOps(t *testing.T, local string, others map[string]string) (*Ops, *fakeExt, *fakeCP) {
	t.Helper()
	fe := newFakeExt()
	fe.available = map[string]string{ExtShard: "0.13"} // the only extension that the packages of the fake servers have
	fe.installed[ExtShard] = local
	cp := newFakeCP()
	var ids []string
	for id, v := range others {
		cp.states[id] = &extServerState{Server: id, Reachable: true, Available: map[string]string{ExtShard: v}, Installed: map[string]extInstalled{}}
		ids = append(ids, id)
	}
	o := &Ops{ServerHost: "a", extBackendOverride: fe, extReaderOverride: cp, Fanout: sysListFanout{ids: ids}, Log: slog.New(slog.DiscardHandler)}
	return o, fe, cp
}

func TestUpdateSystemExtensionsMovesTheOldVersion(t *testing.T) {
	o, fe, _ := systemUpdateOps(t, "0.12", map[string]string{"b": "0.13", "c": "0.13"})
	res, err := o.UpdateSystemExtensions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if fe.installed[ExtShard] != "0.13" || len(res.Updated) != 1 || !strings.Contains(res.Updated[0], "0.12 -> 0.13") {
		t.Fatalf("installed %q, result %+v", fe.installed[ExtShard], res)
	}
	// a second pass finds nothing to do
	res, err = o.UpdateSystemExtensions(context.Background())
	if err != nil || len(res.Updated) != 0 || len(res.Waiting) != 0 || fe.installs != 1 {
		t.Fatalf("second pass: %+v %v installs %d", res, err, fe.installs)
	}
}

func TestUpdateSystemExtensionsWaitsForAServerWithTheOldPackage(t *testing.T) {
	o, fe, cp := systemUpdateOps(t, "0.12", map[string]string{"b": "0.12", "c": "0.13"})
	res, err := o.UpdateSystemExtensions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if fe.installed[ExtShard] != "0.12" || len(res.Updated) != 0 || len(res.Waiting) != 1 || !strings.Contains(res.Waiting[0], "server b") {
		t.Fatalf("installed %q, result %+v", fe.installed[ExtShard], res)
	}
	// a server that cannot be read is no reason to go ahead either
	cp.states["b"].Available[ExtShard] = "0.13"
	cp.down["c"] = true
	res, err = o.UpdateSystemExtensions(context.Background())
	if err != nil || fe.installed[ExtShard] != "0.12" || len(res.Waiting) != 1 || !strings.Contains(res.Waiting[0], "server c cannot be read") {
		t.Fatalf("unreadable server: %+v %v", res, err)
	}
	cp.down["c"] = false
	if res, err = o.UpdateSystemExtensions(context.Background()); err != nil || fe.installed[ExtShard] != "0.13" || len(res.Updated) != 1 {
		t.Fatalf("all servers have the package: %+v %v", res, err)
	}
}

func TestUpdateSystemExtensionsSkipsWhatIsNotThereAndReportsFailures(t *testing.T) {
	o, fe, _ := systemUpdateOps(t, "", nil) // kingres_shard not installed in the system database
	if res, err := o.UpdateSystemExtensions(context.Background()); err != nil || len(res.Updated) != 0 || fe.installs != 0 {
		t.Fatalf("absent extension: %+v %v", res, err)
	}
	fe.installed[ExtShard] = "0.12"
	fe.failOnce = "install"
	if _, err := o.UpdateSystemExtensions(context.Background()); err == nil || !strings.Contains(err.Error(), "kingres_system") {
		t.Fatalf("a failed install is an error that names the database: %v", err)
	}
	if res, err := o.UpdateSystemExtensions(context.Background()); err != nil || fe.installed[ExtShard] != "0.13" || len(res.Updated) != 1 {
		t.Fatalf("the next pass repeats it: %+v %v", res, err)
	}
}

// errListFanout cannot list the other servers.
type errListFanout struct{ sysListFanout }

func (errListFanout) Others(context.Context) ([]OtherServer, error) {
	return nil, errors.New("the catalog cannot be read")
}

// Review of 0.5.2 (M3): a list of the other servers that cannot be read is "waiting", never "no other servers".
func TestUpdateSystemExtensionsWaitsWhenTheServerListCannotBeRead(t *testing.T) {
	o, fe, _ := systemUpdateOps(t, "0.12", map[string]string{"b": "0.13"})
	o.Fanout = errListFanout{}
	res, err := o.UpdateSystemExtensions(context.Background())
	if err != nil || fe.installed[ExtShard] != "0.12" || fe.installs != 0 || len(res.Waiting) != 1 || !strings.Contains(res.Waiting[0], "cannot be listed") {
		t.Fatalf("installed %q, installs %d, result %+v, error %v", fe.installed[ExtShard], fe.installs, res, err)
	}
	// without a Fanout at all (one server) there are no other servers
	o.Fanout = nil
	if res, err = o.UpdateSystemExtensions(context.Background()); err != nil || fe.installed[ExtShard] != "0.13" || len(res.Updated) != 1 {
		t.Fatalf("a single server: %+v %v", res, err)
	}
}

// applyFanout records the operations that were sent to other servers.
type applyFanout struct {
	mu sync.Mutex
	sysListFanout
	applied []string
	fail    string
}

func (f *applyFanout) Apply(_ context.Context, server, kind string, _ any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, kind+" "+server)
	if server == f.fail {
		return errors.New("unreachable")
	}
	return nil
}

// Review of 0.5.2 (M2): when the system database of this server is not a writable primary (here: it cannot be used), the update is asked of the other servers, so that it does
// not depend on the manager leader sitting on the server of the map primary; the server that holds the primary does it (ApplySystemExtensions).
func TestUpdateSystemExtensionsAsksTheOtherServersWhenThisOneHoldsNoSystemPrimary(t *testing.T) {
	svc := &systemOnlyService{primaryOnlyService: primaryOnlyService{writable: true}}
	fe := newFakeExt()
	af := &applyFanout{sysListFanout: sysListFanout{ids: []string{"b", "c"}}, fail: "c"}
	_, _, cp := systemUpdateOps(t, "", map[string]string{"b": "0.13", "c": "0.13"})
	fe.available = map[string]string{ExtShard: "0.13"}
	o := &Ops{ServerHost: "a", Service: svc, extBackendOverride: fe, extReaderOverride: cp, Fanout: af, Log: slog.New(slog.DiscardHandler)}
	_, err := o.UpdateSystemExtensions(context.Background())
	slices.Sort(af.applied)
	if len(af.applied) != 2 || af.applied[0] != ApplySystemExtensions+" b" || af.applied[1] != ApplySystemExtensions+" c" {
		t.Fatalf("asked: %v", af.applied)
	}
	if err == nil || !strings.Contains(err.Error(), "server c") {
		t.Fatalf("the failure of a server is reported: %v", err)
	}
	// the receiving server runs the local pass (a server with the primary updates; the fake backend stands for it)
	o2, fe2, _ := systemUpdateOps(t, "0.12", nil)
	if err := o2.ApplyLocal(context.Background(), ApplySystemExtensions, []byte(`{"versions":{"kingres_shard":"0.13"}}`)); err != nil || fe2.installed[ExtShard] != "0.13" {
		t.Fatalf("the local pass: %v, installed %q", err, fe2.installed[ExtShard])
	}
	if err := o2.ApplyLocal(context.Background(), ApplySystemExtensions, []byte(`{"x":1}`)); err == nil {
		t.Fatal("unknown parameters were accepted")
	}
}

// Every group has its own system database, so the other servers are asked on every pass, also when this one holds the map group's primary and updated it.
func TestUpdateSystemExtensionsAsksTheOtherServersAfterUpdatingItsOwn(t *testing.T) {
	o, fe, _ := systemUpdateOps(t, "0.12", map[string]string{"b": "0.13", "c": "0.13"})
	af := &applyFanout{sysListFanout: sysListFanout{ids: []string{"b", "c"}}}
	o.Fanout = af
	res, err := o.UpdateSystemExtensions(context.Background())
	if err != nil || fe.installed[ExtShard] != "0.13" || len(res.Updated) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	slices.Sort(af.applied)
	if len(af.applied) != 2 || af.applied[0] != ApplySystemExtensions+" b" || af.applied[1] != ApplySystemExtensions+" c" {
		t.Fatalf("asked: %v", af.applied)
	}
}

// The server that is asked never decides by itself: it does not have the list of the servers. A request without versions (a manager leader of 0.6.0), and one with
// another version than its package has, updates nothing: a group whose system database is ahead of a server with the old package cannot fail over to it.
func TestARequestWithoutTheAgreedVersionUpdatesNoSystemExtension(t *testing.T) {
	for _, raw := range []string{`{}`, `{"versions":{"kingres_shard":"0.12"}}`, `{"versions":{"kingres_timepart":"0.13"}}`} {
		o, fe, _ := systemUpdateOps(t, "0.12", nil) // no other server is known here
		if err := o.ApplyLocal(context.Background(), ApplySystemExtensions, []byte(raw)); err != nil || fe.installed[ExtShard] != "0.12" || fe.installs != 0 {
			t.Errorf("%s: installed %q, %v", raw, fe.installed[ExtShard], err)
		}
	}
}

// While one server has the old package no server is asked for an update.
func TestUpdateSystemExtensionsAsksNobodyWhileThePackagesDiffer(t *testing.T) {
	o, fe, _ := systemUpdateOps(t, "0.12", map[string]string{"b": "0.12", "c": "0.13"})
	af := &applyFanout{sysListFanout: sysListFanout{ids: []string{"b", "c"}}}
	o.Fanout = af
	if res, err := o.UpdateSystemExtensions(context.Background()); err != nil || len(af.applied) != 0 || fe.installs != 0 || len(res.Waiting) != 1 {
		t.Fatalf("asked %v, %+v %v", af.applied, res, err)
	}
}
