// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"context"
	"errors"
	"testing"
)

type fakeView struct {
	// grants is, per server that answers, the holder of group 1 it records ("" for none).
	grants map[string]string
	// claims is, per server that answers the question, whether it runs the primary.
	claims map[string]bool
}

func (f fakeView) Grants(_ context.Context, s string) ([]Entry, error) {
	h, ok := f.grants[s]
	if !ok {
		return nil, errors.New("unreachable")
	}
	if h == "" {
		return nil, nil
	}
	return []Entry{{Group: 1, Holder: h}}, nil
}

func (f fakeView) Claims(_ context.Context, s string, _ int32) (bool, error) {
	c, ok := f.claims[s]
	if !ok {
		return false, errors.New("unreachable")
	}
	return c, nil
}

func TestConfirmPrimary(t *testing.T) {
	abc := []string{"a", "b", "c"}
	for _, c := range []struct {
		name    string
		members []string
		own     string
		v       fakeView
		lost    string
		ok      bool
	}{
		{"one server", []string{"a"}, "a", fakeView{}, "", true},
		{"whole cluster restarted", abc, "a", fakeView{grants: map[string]string{"b": "a", "c": "a"}}, "", true},
		{"two of three are up and name us", abc, "a", fakeView{grants: map[string]string{"c": "a"}}, "", true},
		{"no majority", abc, "a", fakeView{}, "", false},
		{"never granted", abc, "", fakeView{grants: map[string]string{"b": "", "c": ""}}, "", true},
		{"failed over, the new primary is up", abc, "a", fakeView{grants: map[string]string{"b": "b", "c": "b"}, claims: map[string]bool{"b": true}}, "", false},
		{"failed over, the new primary is down", abc, "a", fakeView{grants: map[string]string{"c": "b"}}, "", false},
		{"the holder of an abandoned failover claims nothing", abc, "a", fakeView{grants: map[string]string{"b": "b", "c": "b"}, claims: map[string]bool{"b": false}}, "", true},
		{"declared lost", abc, "a", fakeView{grants: map[string]string{"c": "b"}}, "b", true},
		{"handed back, one stale record", abc, "a", fakeView{grants: map[string]string{"b": "a", "c": "b"}}, "", true},
		{"a record of a server that was removed", abc, "a", fakeView{grants: map[string]string{"c": "z"}}, "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var own []Entry
			if c.own != "" {
				own = []Entry{{Group: 1, Holder: c.own}}
			}
			err := ConfirmPrimary(context.Background(), c.v, "a", 1, c.members, own, c.lost)
			if c.ok != (err == nil) {
				t.Fatalf("got %v, want confirmed=%v", err, c.ok)
			}
			if err != nil && !errors.Is(err, ErrNotConfirmed) {
				t.Fatal(err)
			}
		})
	}
}

// grantView reads the grantors of the rig; "b" claims the primary when it answers.
type grantView struct{ v *fakeVoter }

func (g grantView) Grants(_ context.Context, s string) ([]Entry, error) {
	g.v.mu.Lock()
	defer g.v.mu.Unlock()
	if g.v.down[s] {
		return nil, errors.New("unreachable")
	}
	return g.v.grantors[s].Snapshot(), nil
}

func (g grantView) Claims(_ context.Context, s string, _ int32) (bool, error) {
	g.v.mu.Lock()
	defer g.v.mu.Unlock()
	if g.v.down[s] {
		return false, errors.New("unreachable")
	}
	return s == "b", nil
}

// The old primary "a" comes back after "b" took over, and "b" is down now: the lease of "b" has run out at "c", so the grants alone would give "a" a majority.
func TestAHeldOldPrimaryIsNotStartedWhileTheNewPrimaryIsDown(t *testing.T) {
	ctx := context.Background()
	for _, confirm := range []bool{false, true} {
		r := newRig(t, []string{"a", "b", "c"}, true)
		r.m.Renew(ctx)
		r.settle(t)
		r.clk.Advance(dur + margin)
		for _, s := range []string{"b", "c"} {
			if rep, err := r.voter.grantors[s].Grant(1, "b", dur, false); err != nil || !rep.Granted {
				t.Fatal(rep, err)
			}
		}
		m, waiting := r.restart(t, false)
		if !waiting {
			t.Fatal("the primary must wait")
		}
		if confirm {
			m.c.Confirm = func(ctx context.Context, g int32, members []string, own []Entry, lost string) error {
				return ConfirmPrimary(ctx, grantView{r.voter}, "a", g, members, own, lost)
			}
		}
		r.voter.down["b"] = true
		r.clk.Advance(dur + margin)
		for i := 0; i < 3; i++ {
			m.Renew(ctx)
			m.wg.Wait()
			r.clk.Advance(dur / 4)
		}
		_, _, starts := r.inst.state()
		if !confirm {
			// This is the hole: the majority of grants alone starts the old primary.
			if starts == 0 {
				t.Fatal("without the confirmation the old primary was expected to be started")
			}
			continue
		}
		if starts != 0 {
			t.Fatal("the old primary was started although the group moved to b")
		}
		rep, err := r.voter.grantors["c"].Grant(1, "b", dur, true)
		if err != nil || !rep.Granted {
			t.Fatal("c must not have been asked by the held server: ", rep, err)
		}
	}
}
