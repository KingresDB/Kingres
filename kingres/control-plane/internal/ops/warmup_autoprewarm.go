// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The automatic prewarm in the console (phase 20, step 11, design section 14): the state is read from the light probe that the job of the keeper
// stores (key warmup.probe), so no server is read by a GET, and the stop (M25) asks the servers to end the load of their instances.

// WarmupAutoPrewarmRemote ends the load of the automatic prewarm on one server (POST /warmup/autoprewarm/stop).
type WarmupAutoPrewarmRemote interface {
	StopAutoPrewarm(ctx context.Context, server string, req wire.AutoPrewarmStopRequest) (wire.AutoPrewarmStopResponse, error)
}

// AutoPrewarmInstance is one instance in AutoPrewarmState.
type AutoPrewarmInstance struct {
	InstanceID int     `json:"instanceId"`
	State      string  `json:"state"`
	Database   *string `json:"database"`
}

// AutoPrewarmServer is one server in AutoPrewarmState.
type AutoPrewarmServer struct {
	ServerID                   string                `json:"serverId"`
	Loaded                     bool                  `json:"loaded"`
	WorkerSlotsNeeded          *int                  `json:"workerSlotsNeeded"`
	WorkerSlotsAvailable       *int                  `json:"workerSlotsAvailable"`
	AutoPrewarm                *bool                 `json:"autoprewarm"`
	AutoPrewarmIntervalSeconds *int                  `json:"autoprewarmIntervalSeconds"`
	RestartPending             bool                  `json:"restartPending"`
	Instances                  []AutoPrewarmInstance `json:"instances"`
}

// AutoPrewarmState is the answer of getAutoPrewarm.
type AutoPrewarmState struct {
	LibraryInList bool                `json:"libraryInList"`
	ObservedAt    *time.Time          `json:"observedAt"`
	Servers       []AutoPrewarmServer `json:"servers"`
}

// AutoPrewarmState answers from the stored probe: nothing is read from a server. A cluster whose probe never ran gets no time and no servers.
func (o *Ops) AutoPrewarmState(ctx context.Context) (AutoPrewarmState, error) {
	out := AutoPrewarmState{Servers: []AutoPrewarmServer{}}
	p, err := o.Warmup().LoadProbe(ctx)
	if err != nil {
		return out, err
	}
	if p == nil {
		return out, nil
	}
	at := p.ObservedAt
	out.ObservedAt = &at
	for _, sv := range p.Servers {
		v := AutoPrewarmServer{ServerID: sv.ServerID, Instances: []AutoPrewarmInstance{}}
		for _, in := range sv.Instances {
			ai := AutoPrewarmInstance{InstanceID: in.InstanceID, State: "unknown"}
			if ap := in.AutoPrewarm; in.Reachable && ap != nil {
				ai.State = "idle"
				if ap.Worker {
					ai.State = "loading"
					if ap.Database != "" {
						d := ap.Database
						ai.Database = &d
					}
				}
				if ap.Loaded {
					v.Loaded = true
				}
				v.RestartPending = v.RestartPending || ap.RestartPending
				// The figures of a server are those of its first instance that reports them (the instances of a server share the preload list).
				if v.WorkerSlotsAvailable == nil && ap.MaxWorkerProcesses != nil {
					n := *ap.MaxWorkerProcesses
					v.WorkerSlotsAvailable = &n
					need := workerSlotsNeeded(o.registry(), ap.PreloadLibraries)
					v.WorkerSlotsNeeded = &need
				}
				if v.AutoPrewarm == nil && ap.Enabled != nil {
					b := *ap.Enabled
					v.AutoPrewarm = &b
				}
				if v.AutoPrewarmIntervalSeconds == nil && ap.IntervalSeconds != nil {
					n := *ap.IntervalSeconds
					v.AutoPrewarmIntervalSeconds = &n
				}
			}
			v.Instances = append(v.Instances, ai)
		}
		if v.Loaded {
			out.LibraryInList = true
		}
		out.Servers = append(out.Servers, v)
	}
	return out, nil
}

// AutoPrewarmStopTarget names an instance of a stop request.
type AutoPrewarmStopTarget struct {
	ServerID   string `json:"serverId"`
	InstanceID int    `json:"instanceId"`
}

// AutoPrewarmStopRequest is the body of stopAutoPrewarm.
type AutoPrewarmStopRequest struct {
	Instances *[]AutoPrewarmStopTarget `json:"instances"`
	Reason    string                   `json:"reason"`
	Confirm   bool                     `json:"confirm"`
}

// AutoPrewarmStopItem is a line of the answer.
type AutoPrewarmStopItem struct {
	ServerID        string  `json:"serverId"`
	InstanceID      int     `json:"instanceId"`
	Outcome         string  `json:"outcome"`
	WorkersEnded    int     `json:"workersEnded"`
	Reason          *string `json:"reason"`
	LeaderSignalled bool    `json:"-"`
}

// AutoPrewarmStopResult is the answer of stopAutoPrewarm.
type AutoPrewarmStopResult struct {
	Items []AutoPrewarmStopItem `json:"items"`
}

// Workers is how many workers the whole action ended, and Signalled how many leaders it signalled (the audit details).
func (r AutoPrewarmStopResult) Workers() (workers, signalled int) {
	for _, it := range r.Items {
		workers += it.WorkersEnded
		if it.LeaderSignalled {
			signalled++
		}
	}
	return
}

// StopAutoPrewarm validates the request and asks the servers to end the load. The caller checked that Warm-up and the part autoPrewarm are on
// (M31); the action is idempotent (an instance without a load answers noLoadRunning).
func (o *Ops) StopAutoPrewarm(ctx context.Context, req AutoPrewarmStopRequest) (AutoPrewarmStopResult, error) {
	var fields []problem.FieldError
	if len(req.Reason) == 0 || len(req.Reason) > 500 {
		fields = append(fields, problem.FieldError{Field: "/reason", Message: "is required, at most 500 characters", Code: "invalid"})
	}
	if !req.Confirm {
		fields = append(fields, problem.FieldError{Field: "/confirm", Message: "must be true", Code: "invalid"})
	}
	if len(fields) > 0 {
		return AutoPrewarmStopResult{}, problem.Validation("The request is invalid.", fields...)
	}
	if o.WarmAutoPrewarm == nil {
		return AutoPrewarmStopResult{}, problem.New(problem.ServiceUnavailable, "This server cannot reach the other servers now.")
	}
	servers := o.preloadServers(ctx)
	known := map[string]bool{}
	for _, s := range servers {
		known[s] = true
	}
	// The servers to ask and the instances on each (none named: every instance).
	byServer := map[string][]int{}
	if req.Instances == nil {
		for _, s := range servers {
			byServer[s] = nil
		}
	} else {
		for _, t := range *req.Instances {
			if !known[t.ServerID] {
				return AutoPrewarmStopResult{}, problem.Validation("The request is invalid.", problem.FieldError{Field: "/instances", Message: "names the server " + strconv.Quote(t.ServerID) + ", which is not in the cluster", Code: "unknown"})
			}
			byServer[t.ServerID] = append(byServer[t.ServerID], t.InstanceID)
		}
	}
	s, err := o.Warmup().Reader.Read(ctx)
	if err != nil {
		return AutoPrewarmStopResult{}, warmup.UnreadableProblem()
	}
	var mu sync.Mutex
	var out AutoPrewarmStopResult
	var wg sync.WaitGroup
	for server, ids := range byServer {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := o.WarmAutoPrewarm.StopAutoPrewarm(ctx, server, wire.AutoPrewarmStopRequest{InstanceIDs: ids, WaitSeconds: s.AutoPrewarm.StopWaitSeconds})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				reason := "the server could not be reached"
				if len(ids) == 0 {
					ids = []int{0}
				}
				for _, id := range ids {
					out.Items = append(out.Items, AutoPrewarmStopItem{ServerID: server, InstanceID: id, Outcome: "unreachable", Reason: &reason})
				}
				return
			}
			for _, l := range r.Instances {
				it := AutoPrewarmStopItem{ServerID: server, InstanceID: l.InstanceID, Outcome: l.Outcome, WorkersEnded: l.WorkersEnded, LeaderSignalled: l.LeaderSignaled}
				if l.Reason != "" {
					rs := l.Reason
					it.Reason = &rs
				}
				out.Items = append(out.Items, it)
			}
		}()
	}
	wg.Wait()
	sort.Slice(out.Items, func(i, j int) bool {
		if out.Items[i].ServerID != out.Items[j].ServerID {
			return out.Items[i].ServerID < out.Items[j].ServerID
		}
		return out.Items[i].InstanceID < out.Items[j].InstanceID
	})
	if out.Items == nil {
		out.Items = []AutoPrewarmStopItem{}
	}
	if allNotLoaded(out.Items) {
		return out, problem.New(problem.AutoPrewarmNotAvailable, "The library pg_prewarm is not in the preload list of any of the instances asked: there is no automatic prewarm to stop.")
	}
	return out, nil
}

func allNotLoaded(items []AutoPrewarmStopItem) bool {
	if len(items) == 0 {
		return true
	}
	for _, it := range items {
		if it.Outcome != "notLoaded" {
			return false
		}
	}
	return true
}
