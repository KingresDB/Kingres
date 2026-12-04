// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package warmup

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// ExecResult is what the work of a run came to.
type ExecResult struct {
	// CancelReason is set when the work ended because a switch is off: the run ends canceled with that detail.
	CancelReason string
}

// RunToken is the token the stop flag of the servers is keyed by.
func RunToken(runID int64) string { return fmt.Sprintf("run:%d", runID) }

// bg is a context for a write that must happen although the run was canceled.
func bg(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

// ExecuteRun is the step "Warm" of a run (design section 9): every server of the run at the same time, each in a goroutine, and inside a server its
// instances one after the other, standbys first, then the primaries, the map group last. An item that is finished is not worked again, so the step is
// the same on a resume. A switch that is off, a cancel and a change of the leader end it: the first as CancelReason, the others as the context. An error
// is a write to the system database that failed.
func (c *Core) ExecuteRun(ctx context.Context, sv *Supervisor, runID int64) (ExecResult, error) {
	items, err := c.LoadItems(ctx, runID)
	if err != nil {
		return ExecResult{}, err
	}
	over, err := c.ServerSettings(ctx)
	if err != nil {
		return ExecResult{}, err
	}
	readLimit := map[string]int{}
	for _, o := range over {
		if o.ReadLimitMegabytesPerSecond != nil {
			readLimit[o.ServerID] = *o.ReadLimitMegabytesPerSecond
		}
	}
	byServer := map[string][]StoredItem{}
	for _, it := range items {
		switch it.State {
		case "pending", "running", "interrupted":
			byServer[it.ServerID] = append(byServer[it.ServerID], it)
		}
	}
	token := RunToken(runID)
	// A cancel ends the slices in flight at their next chunk: the stop is sent to every server of the run.
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		select {
		case <-ctx.Done():
			var wg sync.WaitGroup
			for server := range byServer {
				wg.Add(1)
				go func() { defer wg.Done(); sv.StopToken(ctx, server, token) }()
			}
			wg.Wait()
		case <-stopped:
		}
	}()
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		result ExecResult
		first  error
	)
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if first == nil {
			first = err
		}
	}
	for server, list := range byServer {
		sort.SliceStable(list, func(i, j int) bool {
			a, b := RoleOrder(list[i].Item.Role, list[i].Item.Group), RoleOrder(list[j].Item.Role, list[j].Item.Group)
			if a != b {
				return a < b
			}
			return list[i].InstanceID < list[j].InstanceID
		})
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, it := range list {
				if ctx.Err() != nil {
					return
				}
				if err := c.SetItem(ctx, runID, server, it.InstanceID, "running", "", "", nil); err != nil {
					fail(err)
					return
				}
				st := it.Item
				out := sv.Work(ctx, Job{Server: server, InstanceID: it.InstanceID, Port: st.Port, Role: st.Role, Group: st.Group, Token: token, RunID: runID, Part: PartManual,
					Force: false, ReadLimitMegabytes: readLimit[server], Pending: st.Pending}, Callbacks{
					OnSlice: func(ctx context.Context, r SliceReport) error {
						wctx, cancel := bg(ctx)
						defer cancel()
						next := st
						next.Pending = r.Pending
						return c.RecordSlice(wctx, runID, server, it.InstanceID, r, next)
					},
					OnWait: func(ctx context.Context, reason string) {
						wctx, cancel := bg(ctx)
						defer cancel()
						_ = c.SetItemWaiting(wctx, runID, server, it.InstanceID, reason)
					},
				})
				st.Pending = out.Pending
				wctx, cancel := bg(ctx)
				var err error
				switch out.State {
				case WorkDone:
					st.Pending = nil
					err = c.SetItem(wctx, runID, server, it.InstanceID, "succeeded", "", "", &st)
				case WorkFailed:
					code := out.Code
					if out.Err != nil {
						// The record of the run could not be written: the run cannot go on blind.
						cancel()
						fail(out.Err)
						return
					}
					err = c.SetItem(wctx, runID, server, it.InstanceID, "failed", code, "", &st)
				case WorkSkipped:
					err = c.SetItem(wctx, runID, server, it.InstanceID, "skipped", "", out.Reason, &st)
				case WorkCanceled:
					err = c.SetItem(wctx, runID, server, it.InstanceID, "canceled", "", "", &st)
					if out.Reason == ReasonSwitchedOff {
						mu.Lock()
						result.CancelReason = out.Reason
						mu.Unlock()
					}
				default: // interrupted: the list is where the work goes on
					err = c.SetItem(wctx, runID, server, it.InstanceID, "interrupted", "", "", &st)
				}
				cancel()
				if err != nil {
					fail(err)
					return
				}
				if out.State == WorkCanceled || out.State == WorkInterrupted {
					return
				}
			}
		}()
	}
	wg.Wait()
	return result, first
}
