// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// movingRecs moves the state of the mirror as the store does.
type movingRecs struct{ *runRecs }

func (r movingRecs) Transition(_ context.Context, id int64, req cdcmirror.Request, _ string) (cdcstore.Mirror, error) {
	m := r.m[id]
	next, err := cdcmirror.Apply(cdcmirror.State(m.State), req)
	if err != nil {
		return m, err
	}
	m.State = string(next)
	r.m[id] = m
	return m, nil
}

// A table of these kinds cannot be copied again: the task is refused before it moves the mirror. A move to snapshotting would start the applier of a paused mirror.
func TestACopyAgainThatIsRefusedLeavesTheStateOfTheMirror(t *testing.T) {
	for _, state := range []string{"paused", "broken", "streaming", "degraded"} {
		d, rr, _ := nativeDriver(state)
		rr.src.Kind = "mysql"
		d.Observer = &fakeObserver{}
		d.Run = movingRecs{rr}
		err := run(t, d, KindSnapshotTable, TaskInput{MirrorID: 4})
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.RunnerUnavailable || !strings.Contains(p.Detail, "new mirror") {
			t.Errorf("%s: %v", state, err)
		}
		if got := rr.m[4].State; got != state {
			t.Errorf("a refused copy of a %s mirror left it %s", state, got)
		}
	}
}
