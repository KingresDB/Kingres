// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// cluster056 is a cluster whose lease directories are as 0.5.6 left them, started by this version.
type cluster056 struct {
	clk  *clock.Fake
	mgrs map[string]*Manager
	gs   map[string]*Grantor
}

type upgradeVoter struct{ c *cluster056 }

func (v upgradeVoter) Grant(ctx context.Context, server string, req Request) (Reply, error) {
	return (&fakeVoter{grantors: map[string]*Grantor{}}).deliver(v.c.gs[server], server, req)
}

// start056 writes the files of 0.5.6 (grants.json of version 1 without epochs, or none; enforced.json or none; topology.json) and opens
// the servers as kingresd does on a member of a cluster. Server "a" runs the primary of group 1.
func start056(t *testing.T, members []string, withGrants map[string]bool, enforced bool) *cluster056 {
	t.Helper()
	c := &cluster056{clk: clock.NewFake(time.Unix(0, 0)), mgrs: map[string]*Manager{}, gs: map[string]*Grantor{}}
	for _, name := range members {
		data := tempDir(t)
		dir := filepath.Join(data, "lease")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		list := `"` + members[0] + `"`
		for _, m := range members[1:] {
			list += `,"` + m + `"`
		}
		groups := "[]"
		if name == "a" {
			groups = "[1]"
		}
		files := map[string]string{topologyFile: fmt.Sprintf(`{"groups":%s,"members":[%s]}`, groups, list)}
		if withGrants[name] {
			files[GrantsFile] = `{"version":1,"grants":[{"group":1,"holder":"a","durationMs":10000}]}`
		}
		if enforced && name == "a" {
			files[enforcedFile] = `{"groups":[1]}`
		}
		for f, content := range files {
			if err := pki.WriteFile(filepath.Join(dir, f), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		g, err := OpenGrantor(c.clk, margin, dir, filepath.Join(data, "lease-epochs"), true)
		if err != nil {
			t.Fatal(err)
		}
		m, err := New(Config{Self: name, Clock: c.clk, Duration: dur, Renew: 2 * time.Second, Margin: margin, Grantor: g, Voter: upgradeVoter{c},
			Source: fakeSource{Topology{Groups: map[bool][]int32{true: {1}}[name == "a"], Members: members}}, Instance: &fakeInstance{running: true},
			Dir: dir, Epoch: func(int32) int64 { return 0 }})
		if err != nil {
			t.Fatal(err)
		}
		c.mgrs[name], c.gs[name] = m, g
		t.Cleanup(func() { m.wg.Wait(); m.fl.waitAll() })
	}
	return c
}

func TestAClusterUpgradedFrom056KeepsItsLease(t *testing.T) {
	for _, members := range [][]string{{"a"}, {"a", "b"}, {"a", "b", "c"}} {
		for _, grants := range []string{"all", "only the primary", "none"} {
			for _, enforced := range []bool{true, false} {
				with := map[string]bool{}
				for _, m := range members {
					with[m] = grants == "all" || grants == "only the primary" && m == "a"
				}
				c := start056(t, members, with, enforced)
				c.mgrs["a"].Renew(context.Background())
				if !c.mgrs["a"].Holds(1) {
					t.Errorf("%d servers, grant files: %s, enforced %t: the primary has no lease", len(members), grants, enforced)
				}
			}
		}
	}
}

// A grants file that is missing although this version wrote one is a lost one: the grantor abstains.
func TestALostGrantsFileIsNotAnUpgrade(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	data := tempDir(t)
	dir, marker := filepath.Join(data, "lease"), filepath.Join(data, "lease-epochs")
	open := func(member bool) *Grantor {
		g, err := OpenGrantor(clk, margin, dir, marker, member)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	open(true)
	if err := os.Remove(filepath.Join(dir, GrantsFile)); err != nil {
		t.Fatal(err)
	}
	r, err := open(true).Decide("x", Request{Group: 1}, dur)
	if err != nil || r.Granted || !r.Blank {
		t.Fatalf("%+v, %v", r, err)
	}
	// a server that is not a member yet has no marker and abstains too
	dir, marker = filepath.Join(tempDir(t), "lease"), filepath.Join(tempDir(t), "m")
	if r, err := open(false).Decide("x", Request{Group: 1}, dur); err != nil || r.Granted {
		t.Fatalf("not a member: %+v, %v", r, err)
	}
}

// A cluster of one is not decided by the count of its cached list alone.
func TestALoneServerWithAnEpochAndNoRecordsDoesNotGrantItself(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	dir := tempDir(t)
	g, err := NewGrantor(clk, margin, dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Config{Self: "a", Clock: clk, Duration: dur, Renew: 2 * time.Second, Margin: margin, Grantor: g, Voter: &fakeVoter{},
		Source: fakeSource{Topology{Groups: []int32{1}, Members: []string{"a"}}}, Instance: &fakeInstance{running: true}, Dir: dir,
		Epoch: func(int32) int64 { return 3 }})
	if err != nil {
		t.Fatal(err)
	}
	m.Renew(context.Background())
	m.wg.Wait()
	if m.Holds(1) {
		t.Fatal("it was in a larger cluster once")
	}
	// and a list that a change of the members told the grantor of outweighs a cache of one server
	if err := g.Learn(nil, []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if got := m.memberList(); len(got) != 3 {
		t.Fatalf("%v", got)
	}
}

// After an image rollback to 0.5.6, a role file that was rewritten has no epoch while a grantor still has its record: the primary is held
// and named, and the operator's claim brings it back.
func TestARoleFileThatLostItsEpochIsHeldUntilTheClaim(t *testing.T) {
	ctx := context.Background()
	c := start056(t, []string{"a", "b", "c"}, map[string]bool{"a": true, "b": true, "c": true}, true)
	for _, g := range c.gs {
		if err := g.Learn([]GroupRecord{{Group: 1, Epoch: 2, Owner: "a"}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	m := c.mgrs["a"]
	var epoch int64
	m.c.Epoch = func(int32) int64 { return epoch }
	m.c.SetEpoch = func(_ int32, e int64) error { epoch = e; return nil }
	m.Renew(ctx)
	m.wg.Wait()
	m.fl.waitAll()
	if m.Holds(1) || m.heldWhy[1] == "" {
		t.Fatalf("holds %t, reason %q", m.Holds(1), m.heldWhy[1])
	}
	top, err := m.Highest(ctx, 1, true)
	if err != nil || top != 2 {
		t.Fatalf("%d, %v", top, err)
	}
	if err := ClaimEpoch(m.c.Dir, 1, Claim{At: top, Forced: true, Made: time.Now()}); err != nil {
		t.Fatal(err)
	}
	m.Renew(ctx)
	if !m.Holds(1) || epoch != 3 {
		t.Fatalf("holds %t, epoch %d", m.Holds(1), epoch)
	}
}

// A promotion that recorded its epoch on a minority is undone by the old primary's claim, on the proof that nothing was promoted, with one
// more server down.
func TestAnEpochTakenOnAMinorityIsUndoneByTheOldPrimary(t *testing.T) {
	ctx := context.Background()
	c := start056(t, []string{"a", "b", "c"}, map[string]bool{"a": true, "b": true, "c": true}, true)
	if _, err := c.gs["b"].Decide("b", Request{Group: 1, Epoch: 1, Claim: true}, 0+dur); err != nil {
		t.Fatal(err)
	}
	c.clk.Advance(3 * dur)
	if _, err := c.gs["b"].Decide("b", Request{Group: 1, Epoch: 1, Claim: true}, dur); err != nil {
		t.Fatal(err)
	}
	c.clk.Advance(3 * dur)
	delete(c.gs, "c") // down
	m := c.mgrs["a"]
	var epoch int64
	m.c.Epoch = func(int32) int64 { return epoch }
	m.c.SetEpoch = func(_ int32, e int64) error { epoch = e; return nil }
	m.Renew(ctx)
	m.wg.Wait()
	m.fl.waitAll()
	if m.Holds(1) {
		t.Fatal("two of three, one of them with a higher epoch")
	}
	if err := m.Retake(ctx, 1, EpochRecord{}, []string{"x"}, nil); err == nil {
		t.Fatal("no refusal")
	}
	if _, ok := readClaim(m.c.Dir, 1); ok {
		t.Fatal("a claim without the proof about the owner")
	}
	proven, err := m.Top(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Retake(ctx, 1, proven, []string{"b"}, []string{"x", "c"}); err != nil {
		t.Fatal(err)
	}
	m.Renew(ctx)
	if !m.Holds(1) || epoch != 2 {
		t.Fatalf("holds %t, epoch %d", m.Holds(1), epoch)
	}
}

// deliver hands a request to the grantor of a server, as the internal API does; a server without one is down.
func (v *fakeVoter) deliver(g *Grantor, server string, req Request) (Reply, error) {
	if g == nil {
		return Reply{}, fmt.Errorf("%s is down", server)
	}
	switch {
	case req.Release:
		return g.Release(req.Group, "a")
	case req.TransferTo != "":
		return g.Transfer(req.Group, "a", req.TransferTo, dur)
	}
	return g.Decide("a", req, dur)
}
