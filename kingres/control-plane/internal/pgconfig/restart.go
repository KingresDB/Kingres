// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// restartLeaseCover is how long the lease of a restart task is lengthened for the restart of a primary (a stop of 60 s, a start of 90 s and the wait of the agent for the instance of 2 minutes: 270 s).
const restartLeaseCover = 5 * time.Minute

type restartInput struct {
	Actor string         `json:"actor"`
	Order []restartEntry `json:"order"`
}

type restartEntry struct {
	Server   string `json:"server"`
	Instance int    `json:"instance"`
	Role     string `json:"role"`
	// StoreHost says that the instance holds the system database (the primary of the map group), whose lease row the restart task depends on.
	StoreHost bool `json:"storeHost,omitempty"`
}

// StartRestart starts the task config.restart: it restarts the instances that wait for a restart,
// in an order that never leaves a standby below its primary, and stops at the first failure.
func (l *Leader) StartRestart(ctx context.Context, actor string, req api.RestartPendingRequest) (task.Task, error) {
	if !req.AcknowledgeDowntime {
		return task.Task{}, problem.Validation("The downtime must be acknowledged.", problem.FieldError{Field: "/acknowledgeDowntime", Message: "must be true: restarting a primary is downtime for its shard group", Code: "required"})
	}
	sn, err := l.snapshot(ctx)
	if err != nil {
		return task.Task{}, serviceDown(err)
	}
	only := map[string]bool{}
	for _, s := range req.ServerIDs {
		only[s] = true
	}
	pending := map[string]bool{}
	for _, s := range sn.servers {
		st := sn.states[s.ID]
		if st == nil || len(only) > 0 && !only[s.ID] {
			continue
		}
		for _, in := range st.Instances {
			if len(in.Pending) > 0 {
				pending[s.ID] = true
			}
		}
	}
	if len(pending) == 0 {
		return task.Task{}, problem.New(problem.NothingPending, "No instance waits for a restart.")
	}
	order, conflict := restartOrder(sn, pending, pendingValues(sn))
	if conflict != "" {
		return task.Task{}, problem.New(problem.ConfigRestartOrder, conflict)
	}
	var in restartInput
	in.Actor = actor
	for _, st := range order {
		if !instancePending(sn, st.Server, st.Instance) {
			continue
		}
		in.Order = append(in.Order, restartEntry{Server: st.Server, Instance: st.Instance, Role: st.Role, StoreHost: holdsStore(sn, st.Server, st.Role, st.Group)})
	}
	in.Order = appendMissingPending(sn, pending, in.Order)
	return l.startConfigTask(ctx, KindRestart, SubjectType, SubjectRestart, in, actor)
}

// holdsStore says whether an instance is the primary of the map group, which holds the system database and the lease row of the restart task.
func holdsStore(sn *snapshot, server, role string, group int32) bool {
	return role == "primary" && group == 0 && (sn.primaries[0] == server || len(sn.primaries) == 0)
}

// appendMissingPending adds every instance of the given servers that reports a pending setting and is not in the order yet: the restart and the reports of "a restart is
// needed" read the same state, so the task never says "Nothing to restart" while an instance still waits (issue 73). An added instance is made as restartOrder makes
// one (its group and StoreHost, so a primary of the map group extends the lease), and keeps the rule of the order (review of 0.5.0, L5): the added ones go last in the order of
// less, and an added standby goes before the first primary of its group that the order already has.
func appendMissingPending(sn *snapshot, servers map[string]bool, order []restartEntry) []restartEntry {
	have := map[[2]any]bool{}
	for _, e := range order {
		have[[2]any{e.Server, e.Instance}] = true
	}
	type added struct {
		step  RestartStep
		entry restartEntry
	}
	var extra []added
	for _, id := range sortedKeys(servers) {
		st := sn.states[id]
		if st == nil {
			continue
		}
		for _, in := range st.Instances {
			if len(in.Pending) > 0 && !have[[2]any{id, in.ID}] {
				role := roleAt(sn, id, in.ID, "standby")
				g := groupOfInstance(sn, id, in.ID)
				extra = append(extra, added{RestartStep{Server: id, Instance: in.ID, Role: role, Group: g},
					restartEntry{Server: id, Instance: in.ID, Role: role, StoreHost: holdsStore(sn, id, role, g)}})
			}
		}
	}
	sort.SliceStable(extra, func(i, j int) bool { return less(extra[i].step, extra[j].step) })
	groupOf := func(e restartEntry) int32 { return groupOfInstance(sn, e.Server, e.Instance) }
	for _, x := range extra {
		at := len(order)
		if x.step.Role != "primary" {
			for i, e := range order {
				if e.Role == "primary" && groupOf(e) == x.step.Group {
					at = i
					break
				}
			}
		}
		order = append(order, restartEntry{})
		copy(order[at+1:], order[at:])
		order[at] = x.entry
	}
	return order
}

func instancePending(sn *snapshot, server string, inst int) bool {
	st := sn.states[server]
	if st == nil {
		return false
	}
	for _, in := range st.Instances {
		if in.ID == inst {
			return len(in.Pending) > 0
		}
	}
	return false
}

// pendingValues returns what a restart will bring for the five standby settings: the pending value
// of a server's primary instance where there is one, else its running value.
func pendingValues(sn *snapshot) map[string]map[string]*big.Rat {
	out := map[string]map[string]*big.Rat{}
	for _, name := range fiveSettings {
		out[name] = map[string]*big.Rat{}
		for _, s := range sn.servers {
			st := sn.states[s.ID]
			if st == nil {
				continue
			}
			for _, in := range st.Instances {
				if in.ID != 1 {
					continue
				}
				v, ok := in.Values[name+"/pending"]
				if !ok {
					v, ok = in.Values[name]
				}
				if ok {
					if r, ok := new(big.Rat).SetString(v); ok {
						out[name][s.ID] = r
					}
				}
			}
		}
	}
	return out
}

func (l *Leader) restartSteps(input json.RawMessage) ([]task.Step, error) {
	var in restartInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("pgconfig: the task input is not valid: %w", err)
	}
	var steps []task.Step
	for idx, e := range in.Order {
		steps = append(steps, task.Step{Name: fmt.Sprintf("Restart instance %d (%s) on server %s", e.Instance, e.Role, e.Server),
			Run: func(ctx context.Context, env *task.Env) error {
				// Not idempotent in effect but safe to repeat: an instance that restarted already has nothing pending.
				if !l.pendingNow(ctx, e.Server, e.Instance) {
					return nil
				}
				if e.StoreHost {
					// The lease of this task is a row of the system database, which the primary of the map group holds: a stop with a long shutdown checkpoint
					// would lose it. It is lengthened while the database still answers, for the longest that a stop and a start may take.
					restore, lerr := env.ExtendLease(ctx, restartLeaseCover)
					if lerr != nil {
						return fmt.Errorf("instance %d on server %s: the lease of the task could not be lengthened, nothing was restarted: %w", e.Instance, e.Server, lerr)
					}
					defer restore()
				}
				_ = env.SetDetail(ctx, fmt.Sprintf("Restarting instance %d on server %s (%d of %d).", e.Instance, e.Server, idx+1, len(in.Order)))
				var res RestartResponse
				if err := l.callServer(ctx, e.Server, CallRestart, RestartRequest{Instance: e.Instance, IfPending: true}, &res); err != nil {
					return fmt.Errorf("instance %d on server %s: %w", e.Instance, e.Server, err)
				}
				if res.Skipped != "" {
					// Not a failed restart: the instance is under a move of its WAL and keeps what is pending (a staged memory change stays staged).
					_ = env.SetDetail(ctx, fmt.Sprintf("Instance %d on server %s was not restarted: its WAL is being moved (%s). Restart it when the move has ended.", e.Instance, e.Server, res.Skipped))
				}
				return nil
			}})
	}
	if len(steps) == 0 {
		steps = append(steps, task.Step{Name: "Nothing to restart", Run: func(context.Context, *task.Env) error { return nil }})
	}
	return steps, nil
}

func (l *Leader) pendingNow(ctx context.Context, server string, inst int) bool {
	var st StateResponse
	c, cancel := context.WithTimeout(ctx, l.GatherTimeout)
	defer cancel()
	if err := l.callServer(c, server, CallState, StateRequest{}, &st); err != nil {
		return true // cannot tell: restart
	}
	for _, in := range st.Instances {
		if in.ID == inst {
			return len(in.Pending) > 0 || !in.Running
		}
	}
	return false
}

var _ = sort.Strings

// groupOfInstance is the shard group of an instance: the group of the standby record it has, else instanceGroup.
func groupOfInstance(sn *snapshot, server string, inst int) int32 {
	for _, p := range sn.pairs {
		if p.Server == server && p.InstanceID == inst {
			return p.Group
		}
	}
	return instanceGroup(sn, server, inst)
}
