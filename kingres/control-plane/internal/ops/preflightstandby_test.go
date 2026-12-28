// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// waitingReader is the reader of a cluster in which one server is not ready, or does not answer at all: a read of it ends only when its context
// does, as a task step's read of a server that waits for its group lease does.
type waitingReader struct {
	extReader
	server string
	answer error // what the read returns at once; nil: it waits for the end of its context

	mu     sync.Mutex
	asked  int
	bounds []time.Duration
}

func (w *waitingReader) ServerState(ctx context.Context, server, db string, paths []string) (extServerState, error) {
	if server != w.server {
		return w.extReader.ServerState(ctx, server, db, paths)
	}
	w.mu.Lock()
	w.asked++
	if d, ok := ctx.Deadline(); ok {
		w.bounds = append(w.bounds, time.Until(d))
	} else {
		w.bounds = append(w.bounds, 0)
	}
	w.mu.Unlock()
	if w.answer != nil {
		return extServerState{}, w.answer
	}
	<-ctx.Done()
	return extServerState{}, ctx.Err()
}

func waitingRig(t *testing.T, answer error) (*Ops, *waitingReader, map[string]*api.ServerPackageState) {
	t.Helper()
	a, b, n := goodState("a", "plpython"), goodState("b", "plpython"), goodState("n")
	states := map[string]*api.ServerPackageState{"a": &a, "b": &b, "n": &n}
	c := packageRig(t, states, "a", "b")
	c.install("fx_lang_u", "1.0")
	o := c.leader()
	w := &waitingReader{extReader: o.extReaderOrDefault(), server: "b", answer: answer}
	o.extReaderOverride = w
	o.databaseNamesOverride = func(context.Context) ([]string, error) { return []string{"one", "two", "three"}, nil }
	return o, w, states
}

func shortenStandbyBounds(t *testing.T) {
	t.Helper()
	whole, call := standbyPreflightBound, standbyCallBound
	standbyPreflightBound, standbyCallBound = 5*time.Second, 100*time.Millisecond
	t.Cleanup(func() { standbyPreflightBound, standbyCallBound = whole, call })
}

func TestPreflightOfAStandbyHostAsksAServerThatDoesNotAnswerOnce(t *testing.T) {
	shortenStandbyBounds(t)
	for name, answer := range map[string]error{"hangs": nil, "not ready": peerclient.ErrNotReady, "unreachable": peerclient.ErrUnreachable} {
		t.Run(name, func(t *testing.T) {
			o, w, states := waitingRig(t, answer)
			start := time.Now()
			// the server that is checked can be read, so it is still refused, although another server cannot be read
			wantCode(t, o.PreflightStandbyHost(context.Background(), "n"), problem.ServerRequirementMissing)
			if w.asked != 1 {
				t.Fatalf("the server that cannot be read was asked %d times for three databases", w.asked)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("the preflight took %s", d)
			}
			states["n"].Packages = states["a"].Packages
			if err := o.PreflightStandbyHost(context.Background(), "n"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPreflightOfAStandbyHostIsBounded(t *testing.T) {
	o, _, _ := waitingRig(t, peerclient.ErrNotReady)
	var whole, notReady time.Duration
	o.databaseNamesOverride = func(ctx context.Context) ([]string, error) {
		if d, ok := ctx.Deadline(); ok {
			whole = time.Until(d)
		}
		notReady, _ = fence.NotReadyBoundFrom(ctx)
		return []string{"one"}, nil
	}
	wantCode(t, o.PreflightStandbyHost(context.Background(), "n"), problem.ServerRequirementMissing)
	if whole <= 0 || whole > time.Minute {
		t.Fatalf("the whole preflight is bounded by %s", whole)
	}
	if notReady != 5*time.Second {
		t.Fatalf("a read waits %s for a server that is not ready", notReady)
	}
}

func TestPreflightOfAServerThatIsAddedStillWaits(t *testing.T) {
	shortenStandbyBounds(t)
	o, w, _ := waitingRig(t, peerclient.ErrNotReady)
	wantCode(t, o.PreflightServer(context.Background(), "n"), problem.ServerRequirementMissing)
	// every database asks the server again and no bound of the standby preflight is on the read: the wait of the peer client stands
	if w.asked != 3 {
		t.Fatalf("asked %d times", w.asked)
	}
	for _, b := range w.bounds {
		if b != 0 {
			t.Fatalf("a read of server.add has the deadline of the standby preflight: %s", b)
		}
	}
}
