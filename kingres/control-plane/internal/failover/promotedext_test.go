// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// extCat is a catalog that also updates the extension of a promoted node and says which standby cannot be made a primary.
type extCat struct {
	fcat
	blocked map[string]string
}

func (c extCat) EnsureExtensionCurrentAt(_ context.Context, db, host string, port int) (string, string, error) {
	c.fcat.w.log = append(c.fcat.w.log, fmt.Sprintf("extension %s %s", db, host))
	return "0.14", "0.15", nil
}

func (c extCat) PromotionBlocker(_ context.Context, host string, _ int) (string, error) {
	return c.blocked[host], nil
}

// The extension of the new primary is brought up before promote_node asks about it, by the promotion itself and not by a job.
func TestSwitchoverUpdatesTheExtensionOfTheNewPrimaryBeforePromoteNode(t *testing.T) {
	w := gracefulWorld()
	r := w.runner()
	r.Cat = extCat{fcat: fcat{w}}
	w.fakeClock(r)
	if name, err := runAll(t, r, gracefulInput()); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, strings.Join(w.log, "\n"))
	}
	mustOrder(t, w, "promote s2", "extension kingres_system s2")
	mustOrder(t, w, "extension kingres_system s2", "promote_node kingres_system 4")
}

// A standby that promote_node would refuse for its version is refused before the old primary is stopped.
func TestSwitchoverRefusesAStandbyItCannotRecordBeforeItStopsAnything(t *testing.T) {
	w := gracefulWorld()
	r := w.runner()
	r.Cat = extCat{fcat: fcat{w}, blocked: map[string]string{"s2": "server s2 runs another release", "s3": "server s3 runs another release"}}
	w.fakeClock(r)
	_, err := runAll(t, r, gracefulInput())
	failedWith(t, w, err, CodeNoCandidate)
	if !strings.Contains(err.Error(), "nothing was stopped") || !strings.Contains(err.Error(), "another release") {
		t.Errorf("the reason is not told: %v", err)
	}
	for _, p := range []string{"quiesce s1", "demote-fast s1", "promote s"} {
		if w.index(p) >= 0 {
			t.Errorf("%q happened:\n%s", p, strings.Join(w.log, "\n"))
		}
	}
}

// One that can be recorded takes over when the preferred one cannot.
func TestSwitchoverTakesAnotherStandbyWhenOneCannotBeRecorded(t *testing.T) {
	w := gracefulWorld()
	r := w.runner()
	r.Cat = extCat{fcat: fcat{w}, blocked: map[string]string{"s2": "server s2 runs another release"}}
	w.fakeClock(r)
	if name, err := runAll(t, r, gracefulInput()); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, strings.Join(w.log, "\n"))
	}
	if w.index("promote s3") < 0 || w.index("promote s2") >= 0 {
		t.Errorf("\n%s", strings.Join(w.log, "\n"))
	}
}

// lateCat is a new primary that does not accept a connection at the first call: the update fails then, and promote_node refuses the node while it is not updated.
type lateCat struct {
	fcat
	state *struct {
		tries, calls int
		updated      bool
	}
	never bool // the update never succeeds
}

func (c lateCat) EnsureExtensionCurrentAt(context.Context, string, string, int) (string, string, error) {
	c.state.tries++
	if c.state.tries == 1 || c.never {
		return "", "", errors.New("connection refused by the new primary")
	}
	c.state.updated = true
	return "0.14", "0.15", nil
}

func (c lateCat) PromotionBlocker(context.Context, string, int) (string, error) { return "", nil }

func (c lateCat) PromoteNode(ctx context.Context, db string, id int32) (PromoteResult, error) {
	c.state.calls++
	if c.state.calls == 1 {
		return PromoteResult{}, &SQLError{Code: "08006", Text: "a node does not accept connections"}
	}
	if !c.state.updated {
		return PromoteResult{}, &SQLError{Code: "55000", Text: "node runs kingres_shard 0.14, this node runs 0.15"}
	}
	return c.fcat.PromoteNode(ctx, db, id)
}

func lateRun(t *testing.T, never bool) (*world, error) {
	t.Helper()
	w := gracefulWorld()
	r := w.runner()
	r.Cat = lateCat{fcat: fcat{w}, never: never, state: &struct {
		tries, calls int
		updated      bool
	}{}}
	w.fakeClock(r)
	_, err := runAll(t, r, gracefulInput())
	return w, err
}

// A new primary that does not accept a connection at the first call is updated before the next one, so that the promotion ends.
func TestSwitchoverUpdatesTheExtensionAgainBeforeALaterCallOfPromoteNode(t *testing.T) {
	if w, err := lateRun(t, false); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(w.log, "\n"))
	}
}

// The pause says why the node was not at the version.
func TestPauseTellsWhyTheExtensionWasNotUpdated(t *testing.T) {
	_, err := lateRun(t, true)
	if err == nil || !strings.Contains(err.Error(), "55000") || !strings.Contains(err.Error(), "connection refused by the new primary") {
		t.Fatalf("the cause is not told: %v", err)
	}
}
