// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// A server that vanished (its host drops every packet) holds a connection until the kernel gives up, about two
// minutes. The failover that waited for it in every step started its task a quarter of an hour late. The tracker's
// verdict "dead" (the one the automatic decision rests on) is the reason to go on without asking.

func vanishedWorld() *world {
	w := newWorld() // s1 is dead for the tracker and does not answer
	w.hangDead = true
	return w
}

func blockedCalls(w *world) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, l := range w.log {
		if strings.HasPrefix(l, "blocked ") {
			out = append(out, l)
		}
	}
	return out
}

// The request and the check step read nothing from the dead server: not its state, not the standby names its
// primary lists, not its lease settings.
func TestThePreflightDoesNotAskADeadServer(t *testing.T) {
	w := vanishedWorld()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := time.Now()
	if ref := w.runner().Preflight(ctx, hardInput()); ref != nil {
		t.Fatalf("a failover of a dead server was refused: %v", ref)
	}
	if b := blockedCalls(w); len(b) != 0 {
		t.Fatalf("the preflight called the dead server: %v", b)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the preflight took %s", d)
	}
}

// A server that is only suspect (or slow, or not heard by this server alone) is asked as before: the verdict of the
// tracker is the only reason not to.
func TestTheFreezeAndTheStateOfAServerThatIsNotDeadAreStillAsked(t *testing.T) {
	for _, state := range []string{"suspect", "unknown", "live"} {
		w := newWorld()
		w.live["s1"] = state
		w.oldAlive = true
		r := w.runner()
		w.fakeClock(r)
		if name, err := runAll(t, r, hardInput()); err != nil {
			t.Fatalf("%s: %s: %v\n%s", state, name, err, strings.Join(w.log, "\n"))
		}
		if w.count("freeze s1") == 0 || w.count("state s1") == 0 {
			t.Errorf("%s: the old server was not asked (freeze %d, state %d):\n%s", state, w.count("freeze s1"), w.count("state s1"), strings.Join(w.log, "\n"))
		}
	}
}

// The steps from the check to the choice of the candidate make no call that waits for the dead server, and the
// failover is done: the lease fence of the old primary decides, as for a server that answers "unreachable".
func TestNoStepWaitsForADeadServer(t *testing.T) {
	w := vanishedWorld()
	r := w.runner()
	w.fakeClock(r)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw, _ := json.Marshal(hardInput())
	steps, err := r.steps(raw)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for _, s := range steps {
		err := s.Run(ctx, &task.Env{Task: task.Task{ID: 1, Input: raw}})
		var sk *task.SkipError
		if errors.As(err, &sk) {
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v\n%s", s.Name, err, strings.Join(w.log, "\n"))
		}
	}
	// Up to the promotion nothing waits for the dead server. The calls after it (the last-resort check that the old primary does not run, the
	// lifting of the freeze) are asked of a server that may be back: the dial timeout of the client bounds them.
	promoted := w.index("promote s2")
	w.mu.Lock()
	log := append([]string(nil), w.log...)
	w.mu.Unlock()
	for i, l := range log {
		if strings.HasPrefix(l, "blocked ") && (promoted < 0 || i < promoted) {
			t.Fatalf("a step before the promotion called the dead server: %s\n%s", l, strings.Join(log, "\n"))
		}
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the steps took %s", d)
	}
	if w.index("freeze s1") >= 0 || w.index("demote s1") >= 0 {
		t.Errorf("a freeze or a stop was sent to the dead server:\n%s", strings.Join(w.log, "\n"))
	}
	if w.count("promote s2") != 1 {
		t.Errorf("the candidate was promoted %d times, want once:\n%s", w.count("promote s2"), strings.Join(w.log, "\n"))
	}
}
