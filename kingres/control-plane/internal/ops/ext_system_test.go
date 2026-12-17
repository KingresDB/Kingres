// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"log/slog"
	"strings"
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
	fe.available[ExtShard] = "0.13"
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
