// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradepeer

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// The leader calls its own agent for its own server and the internal API for the others, through the same checks.
func TestTheRouterCallsTheOwnAgentForTheOwnServer(t *testing.T) {
	a, h := newAgent(t)
	remote := &loop{a: a} // stands for the other servers (it reaches the same agent, which is fine for counting the calls)
	r := Router{Self: "s1", Local: a, Remote: Client{Peer: remote}}
	ctx := context.Background()
	for _, n := range []string{SumsName, NoteName, upgradestore.ManifestName("0.3.0")} {
		b := []byte("c-" + n)
		if _, err := r.Receive(ctx, "s1", frame(n, b), bytes.NewReader(b)); err != nil {
			t.Fatal(err)
		}
	}
	b := []byte("main")
	if res, err := r.Receive(ctx, "s1", frame(pkg, b), bytes.NewReader(b)); err != nil || res.Skipped {
		t.Fatal(res, err)
	}
	set := SetRequest{ReleaseRef: ReleaseRef{"0.3.0", 18}, Names: []string{pkg}, RequestKey: "k-1"}
	if _, err := r.Install(ctx, "s1", set); err != nil || h.key != "k-1" {
		t.Fatalf("install: %v (key %q)", err, h.key)
	}
	set.RequestKey = ""
	if _, err := r.Verify(ctx, "s1", set); err != nil {
		t.Fatal(err)
	}
	h.status = &helperclient.Response{OK: true, State: "done", Installed: "kingres 0.2.0-1 pg18"}
	st, err := r.Status(ctx, "s1", &ReleaseRef{"0.3.0", 18}, "k-1")
	if err != nil || st.State != "done" || len(st.Files) != 4 {
		t.Errorf("status %+v %v", st, err)
	}
	if _, err := r.AddKey(ctx, "s1", "kingres-verify-release:abc", nil); err != nil {
		t.Error(err)
	}
	if _, err := r.RetireKey(ctx, "s1", strings.Repeat("c", 64), []byte("s")); err != nil {
		t.Error(err)
	}
	if len(remote.seen) != 0 {
		t.Errorf("the own server was called over the internal API: %v", remote.seen)
	}
	// another server goes over the internal API
	if _, err := r.Verify(ctx, "s2", set); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Status(ctx, "s2", nil, ""); err != nil {
		t.Fatal(err)
	}
	if len(remote.seen) != 2 {
		t.Errorf("the calls to another server: %v", remote.seen)
	}
	// a refusal of the own agent is the one the HTTP layer would send
	set.Names = []string{"missing.deb"}
	if _, err := r.Verify(ctx, "s1", set); err == nil {
		t.Error("a file that was not sent was verified")
	} else if _, c := code(err); c != "file_missing" {
		t.Errorf("%v", err)
	}
}

func TestInventoryAndPartsOfFiles(t *testing.T) {
	cases := []struct {
		text, version string
		parts         []string
		ok            bool
	}{
		{"kingres 0.2.0-1 pg18", "0.2.0", nil, true},
		{"kingres 0.2.0-1 pg18; kingres-jit 0.2.0-1 pg18; kingres-plpython 0.2.0-1 pg18", "0.2.0", []string{"jit", "plpython"}, true},
		{"kingres-pg18 0.2.0-1 pg18 .el9; kingres-pg18-devel 0.2.0-1 pg18 .el9; kingres-pg18-plperl 0.2.0-1 pg18 .el9", "0.2.0", []string{"dev", "plperl"}, true},
		{"", "", nil, false},
		{"kingres-jit 0.2.0-1 pg18", "", nil, false},
		{"kingres x pg18", "", nil, false},
	}
	for _, c := range cases {
		v, parts, ok := Inventory(c.text)
		if v != c.version || ok != c.ok || strings.Join(parts, ",") != strings.Join(c.parts, ",") {
			t.Errorf("%q: %q %v %v, want %q %v %v", c.text, v, parts, ok, c.version, c.parts, c.ok)
		}
	}
	for name, want := range map[string]string{
		"kingres_0.3.0+pg18-1_amd64.deb": "", "kingres-jit_0.3.0+pg18-1_amd64.deb": "jit", "kingres-plpython_0.3.0+pg18-1_amd64.deb": "plpython",
		"kingres-dev_0.3.0+pg18-1_amd64.deb": "dev", "kingres-pg18-0.3.0-1.el9.x86_64.rpm": "", "kingres-pg18-plperl-0.3.0-1.el9.x86_64.rpm": "plperl",
		"kingres-pg18-devel-0.3.0-1.el9.x86_64.rpm": "dev", "kingres-pg18-jit-0.3.0-1.fc45.x86_64.rpm": "jit",
	} {
		if got := PartOfFile(name); got != want {
			t.Errorf("%s: part %q, want %q", name, got, want)
		}
	}
}

// The clean call removes every release of the store of the server except the ones named, and takes nothing that is not a release of the store.
func TestCleanKeepsOnlyTheNamedReleases(t *testing.T) {
	a, _ := newAgent(t)
	ctx := context.Background()
	put(t, a, pkg, "main")
	other := internalapi.UpgradeFrame{Version: "0.2.5", Major: 18, Name: "x.deb", Size: 1, SHA256: sumHex([]byte("x"))}
	if _, err := a.Receive(ctx, other, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	r := Router{Self: "s1", Local: a}
	res, err := r.Clean(ctx, "s1", []ReleaseRef{{"0.3.0", 18}})
	if err != nil || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if names, _ := a.Store.List("0.3.0", 18); len(names) != 1 {
		t.Errorf("the named release was touched: %v", names)
	}
	if names, _ := a.Store.List("0.2.5", 18); len(names) != 0 {
		t.Errorf("the other release stays: %v", names)
	}
	if _, err := r.Clean(ctx, "s1", []ReleaseRef{{"latest", 18}}); err == nil {
		t.Error("a release that is not a version of the store")
	}
	if _, err := a.Handle(ctx, CallClean, []byte(`{"keep":[],"path":"/"}`)); err == nil {
		t.Error("an unknown member")
	}
}

func TestStatusCarriesTheKeysOfTheConfigurationFile(t *testing.T) {
	a, h := newAgent(t)
	h.status = &helperclient.Response{OK: true}
	a.ConfigKeys = func() []string { return []string{"listen", "data_dir"} }
	got, err := a.Handle(context.Background(), CallStatus, nil)
	if err != nil || len(got.(StatusResult).ConfigKeys) != 2 {
		t.Errorf("%+v %v", got, err)
	}
}
