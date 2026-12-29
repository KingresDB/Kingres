// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The private database of an incoming transfer has its own shard catalog, which no failover follows. While it names a primary that the cluster has moved, the transfer
// keeps its state, shows a code and is tried again, and it is neither cut over nor given its final name.

const (
	detailPrimaryMoved    = "target_primary_moved"
	detailFailoverRunning = "target_failover_running"
)

// targetError is why a transfer cannot go on with the primaries of the cluster as they are.
type targetError struct {
	moved []ops.MovedPrimary // empty: a failover or a switchover is not over
}

func (e *targetError) Error() string { return e.detail() }

// detail is the state detail of the transfer.
func (e *targetError) detail() string {
	if len(e.moved) == 0 {
		return detailFailoverRunning + ": a failover or a switchover of the cluster is not over; the cut-over and the finish wait for it (ask for the cut-over again when it has ended)"
	}
	var parts []string
	for _, m := range e.moved {
		switch {
		case m.Group < 0:
			parts = append(parts, fmt.Sprintf("the server %s had a primary when the transfer started and is not known as a server of the cluster now", m.Old))
		case m.New == "":
			parts = append(parts, fmt.Sprintf("shard group %d had its primary on %s when the transfer started and has no primary now", m.Group, m.Old))
		default:
			parts = append(parts, fmt.Sprintf("shard group %d had its primary on %s when the transfer started; it is now on %s", m.Group, m.Old, m.New))
		}
	}
	return detailPrimaryMoved + ": " + strings.Join(parts, "; ") + ". Nothing was lost on the source and nothing was applied in a wrong place. " +
		"Switch the group back to the old server and the transfer goes on by itself, or abandon the transfer and start it again."
}

// targetVerdict is nil when the transfer can go on. failover says that an unfinished failover stops it too, as it does the cut-over and the finish.
func targetVerdict(moved []ops.MovedPrimary, running, failover bool) *targetError {
	if len(moved) > 0 {
		return &targetError{moved: moved}
	}
	if failover && running {
		return &targetError{}
	}
	return nil
}

func isTargetDetail(d string) bool {
	return strings.HasPrefix(d, detailPrimaryMoved+":") || strings.HasPrefix(d, detailFailoverRunning+":")
}

// checkTarget compares the private catalog with the cluster, keeps the detail of the transfer in step with the result and returns a *targetError when the transfer
// cannot go on. A transfer whose rename has started is not checked: it can only be finished.
func (s liveInSteps) checkTarget(ctx context.Context, id int64, priv string, failover bool) error {
	cur, err := s.rec.Get(ctx, id)
	if err != nil {
		return err
	}
	detail := ""
	if cur.Detail != nil {
		detail = *cur.Detail
	}
	if detail == detailRenaming || detail == "renamed" {
		return nil
	}
	moved, running, err := s.o.IncomingPrimaries(ctx, priv)
	if err != nil {
		return err
	}
	if e := targetVerdict(moved, running, failover); e != nil {
		if d := e.detail(); d != detail {
			if err := s.rec.SetDetail(ctx, id, d); err != nil {
				return err
			}
		}
		return e
	}
	if isTargetDetail(detail) {
		return s.rec.SetDetail(ctx, id, "")
	}
	return nil
}

// requireTarget is checkTarget for a step of the cut-over or of the finish: the refusal is the problem of the task.
func (s liveInSteps) requireTarget(ctx context.Context, id int64, priv string) error {
	err := s.checkTarget(ctx, id, priv, true)
	var e *targetError
	if errors.As(err, &e) {
		return problem.New(problem.TransferNotReady, e.detail()+".")
	}
	return err
}

// watchTargets checks the transfers whose stream may be quiet: a stream with nothing to write does not notice that a primary has moved.
func (rt *liveInRuntime) watchTargets(ctx context.Context) {
	if rt.o == nil {
		return
	}
	ids, err := rt.rec.InStates(ctx, livetransfer.StateStreaming, livetransfer.StateCutover)
	if err != nil {
		return
	}
	for _, id := range ids {
		if rt.levelReached(ctx, id) {
			continue // the cut-over task holds the transfer and checks by itself
		}
		_, priv, err := rt.steps.load(ctx, id)
		if err != nil {
			continue
		}
		err = rt.steps.checkTarget(ctx, id, priv, false)
		var e *targetError
		if err != nil && !errors.As(err, &e) {
			rt.log.Warn("the servers of an incoming transfer could not be compared", "transfer", id, "error", codeOf(err))
		}
	}
}
