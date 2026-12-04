// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// The memory advice, its apply and its revert (phase 20, design section 13). The apply STAGES: nothing it writes changes a running instance, no
// configuration file is written, no reload or signal is sent; the values wait in a staged record of each instance and are taken up by a restart that
// an administrator starts. The task has three kinds of step: a check on every server (the same refusals as the stage, nothing written, so that a
// server that cannot honour the quota is found before any server is written), a stage on every server, and, for a revert, the removal of the records.

// KindMemoryApply is the task kind of the apply and the revert (the input says which, as the exclusion trigger reads it).
const KindMemoryApply = "memory.apply"

type memoryApplyServer struct {
	ServerID  string                     `json:"serverId"`
	Instances []wire.MemoryStageInstance `json:"instances"`
}

type memoryApplyInput struct {
	Mode     string              `json:"mode"` // stage or revert
	AdviceID string              `json:"adviceId,omitempty"`
	Revision string              `json:"revision,omitempty"`
	Actor    string              `json:"actor"`
	Servers  []memoryApplyServer `json:"servers"`
}

const (
	stepMemCheck  = "Check the plan on server %s"
	stepMemStage  = "Stage the memory settings on server %s"
	stepMemRevert = "Revert the staged memory on server %s"
)

// ApplyAdviceRequest is the body of applyMemoryAdvice.
type ApplyAdviceRequest struct {
	AdviceID            string   `json:"adviceId"`
	Servers             []string `json:"servers"`
	AcknowledgeLowering bool     `json:"acknowledgeLowering"`
}

func (o *Ops) memoryStage(ctx context.Context, server string, req wire.MemoryStageRequest) (wire.MemoryStageResponse, error) {
	if o.WarmMemory == nil {
		return wire.MemoryStageResponse{}, errors.New("this server cannot stage memory")
	}
	return o.WarmMemory.MemoryStage(ctx, server, req)
}

// ComputeMemoryAdvice is computeMemoryAdvice: a read, part advice.
func (o *Ops) ComputeMemoryAdvice(ctx context.Context, req warmup.AdviceRequest) (warmup.Advice, error) {
	core := o.Warmup()
	if _, err := core.Reader.Require(ctx, warmup.PartAdvice); err != nil {
		return warmup.Advice{}, err
	}
	return core.ComputeAdvice(ctx, o.WarmupInspector(), req, time.Now())
}

// PrepareMemoryApply checks the advice against the servers now and the refusals of the design, and returns the task input.
func (o *Ops) PrepareMemoryApply(ctx context.Context, actor string, req ApplyAdviceRequest) (any, error) {
	core := o.Warmup()
	if _, err := core.Reader.Require(ctx, warmup.PartAdvice); err != nil {
		return nil, err
	}
	if req.AdviceID == "" {
		return nil, problem.Validation("The request is invalid.", problem.FieldError{Field: "/adviceId", Message: "is required", Code: "required"})
	}
	chk, err := core.CheckAdvice(ctx, o.WarmupInspector(), req.AdviceID, time.Now())
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, id := range req.Servers {
		want[id] = true
	}
	in := memoryApplyInput{Mode: "stage", AdviceID: req.AdviceID, Revision: chk.Advice.Revision, Actor: actor}
	byID := map[string]warmup.AdviceServer{}
	for _, s := range chk.Servers {
		byID[s.ServerID] = s
	}
	seen := map[string]bool{}
	var overrides, ceiling, over, cannot, lowered []string
	for _, a := range chk.Advice.Servers {
		seen[a.ServerID] = true
		if len(want) > 0 && !want[a.ServerID] {
			continue
		}
		if len(want) == 0 && !a.NeedsRestart && a.CanFit {
			continue // nothing to change there
		}
		for _, c := range a.CannotFit {
			switch c.Reason {
			case warmup.CannotOverride:
				overrides = append(overrides, a.ServerID+": "+c.Detail)
			case warmup.CannotCeiling:
				ceiling = append(ceiling, a.ServerID+": "+c.Detail)
			case warmup.CannotOver:
				over = append(over, a.ServerID+": "+c.Detail)
			default:
				cannot = append(cannot, a.ServerID+": "+c.Detail)
			}
		}
		if !a.NeedsRestart {
			continue
		}
		for _, l := range a.Lowered {
			lowered = append(lowered, fmt.Sprintf("%s: instance %d, %d to %d MiB", a.ServerID, l.InstanceID, l.CurrentSharedBuffersByte>>20, l.ProposedSharedBufferByte>>20))
		}
		srv := memoryApplyServer{ServerID: a.ServerID}
		for _, pi := range a.Proposed.Instances {
			mi := wire.MemoryStageInstance{InstanceID: pi.InstanceID, QuotaMegabytes: int(a.Proposed.QuotaMegabytes), Profile: a.Proposed.Profile}
			if pi.ShareMegabytes != nil {
				mi.ShareMegabytes = *pi.ShareMegabytes
			}
			for _, ai := range byID[a.ServerID].Instances {
				if ai.ID == pi.InstanceID {
					mi.ExpectedFingerprint = ai.Fingerprint
				}
			}
			srv.Instances = append(srv.Instances, mi)
		}
		in.Servers = append(in.Servers, srv)
	}
	for id := range want {
		if !seen[id] {
			return nil, problem.New(problem.NotFound, "The advice has no server "+id+".")
		}
	}
	switch {
	case len(overrides) > 0:
		p := problem.New(problem.MemoryOverridePresent, "The Configuration page overrides a memory setting, which wins over the derived value: remove the override first.")
		p.Reasons = overrides
		return nil, p
	case len(ceiling) > 0:
		p := problem.New(problem.MemoryCeilingExceeded, "The change would raise the shared buffers of a server above its memory ceiling.")
		p.Reasons = ceiling
		return nil, p
	case len(over) > 0:
		p := problem.New(problem.MemoryOvercommitted, "The change would take more memory than a server has.")
		p.Reasons = over
		return nil, p
	case len(cannot) > 0:
		p := problem.New(problem.AdviceCannotFit, "The advice cannot fit a server: it is not applied.")
		p.Reasons = cannot
		return nil, p
	case len(lowered) > 0 && !req.AcknowledgeLowering:
		p := problem.New(problem.MemoryLoweringNotAcknowledged, "The advice lowers the shared buffers of an instance: set acknowledgeLowering to apply it.")
		p.Reasons = lowered
		return nil, p
	case len(in.Servers) == 0:
		return nil, problem.New(problem.Unprocessable, "The advice changes nothing on the servers named.")
	}
	sort.Slice(in.Servers, func(i, j int) bool { return in.Servers[i].ServerID < in.Servers[j].ServerID })
	return in, nil
}

// ApplyMemoryAdvice is applyMemoryAdvice: it stages the advice by the task memory.apply.
func (o *Ops) ApplyMemoryAdvice(ctx context.Context, actor string, req ApplyAdviceRequest) (task.Task, error) {
	in, err := o.PrepareMemoryApply(ctx, actor, req)
	if err != nil {
		return task.Task{}, err
	}
	return o.StartTask(ctx, KindMemoryApply, "memory", "apply", in, actor)
}

// RevertStagedMemory is revertStagedMemory: the records are removed and the instances keep the values they run. It reads only the managed settings
// of the servers (no session), so it works while the feature is off.
func (o *Ops) RevertStagedMemory(ctx context.Context, actor string, servers []string) (task.Task, error) {
	if o.WarmInspector == nil {
		return task.Task{}, errors.New("this server cannot read the memory of the servers")
	}
	want := map[string]bool{}
	for _, s := range servers {
		want[s] = true
	}
	in := memoryApplyInput{Mode: "revert", Actor: actor}
	for _, s := range o.preloadServers(ctx) {
		if len(want) > 0 && !want[s] {
			continue
		}
		r, err := o.WarmInspector.Inspect(ctx, s, wire.WarmInspectRequest{ReadMemory: true, MemoryOnly: true})
		if err != nil {
			return task.Task{}, problem.New(problem.WarmupBusy, "A server could not be read; try again.").WithRetryAfter(5)
		}
		if r.Memory == nil {
			continue
		}
		srv := memoryApplyServer{ServerID: s}
		for _, m := range r.Memory.Instances {
			if len(m.Staged) > 0 || m.StagedAt != "" {
				srv.Instances = append(srv.Instances, wire.MemoryStageInstance{InstanceID: m.InstanceID})
			}
		}
		if len(srv.Instances) > 0 {
			in.Servers = append(in.Servers, srv)
		}
	}
	if len(in.Servers) == 0 {
		return task.Task{}, problem.New(problem.NothingStaged, "No memory change is staged.")
	}
	sort.Slice(in.Servers, func(i, j int) bool { return in.Servers[i].ServerID < in.Servers[j].ServerID })
	return o.StartTask(ctx, KindMemoryApply, "memory", "apply", in, actor)
}

func (o *Ops) memoryApplyDefinitions() []task.Definition {
	return []task.Definition{{
		Kind: KindMemoryApply,
		Dynamic: func(raw json.RawMessage) ([]task.Step, error) {
			p, err := rawInput[memoryApplyInput](raw)
			if err != nil {
				return nil, err
			}
			var steps []task.Step
			if p.Mode == "revert" {
				for _, s := range p.Servers {
					steps = append(steps, task.Step{Name: fmt.Sprintf(stepMemRevert, s.ServerID), Run: func(ctx context.Context, env *task.Env) error {
						return o.stepMemory(ctx, env, s.ServerID, "revert")
					}})
				}
				return steps, nil
			}
			for _, s := range p.Servers {
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepMemCheck, s.ServerID), Run: func(ctx context.Context, env *task.Env) error {
					return o.stepMemory(ctx, env, s.ServerID, "check")
				}})
			}
			for _, s := range p.Servers {
				steps = append(steps, task.Step{Name: fmt.Sprintf(stepMemStage, s.ServerID), Run: func(ctx context.Context, env *task.Env) error {
					return o.stepMemory(ctx, env, s.ServerID, "stage")
				}})
			}
			return steps, nil
		},
		// A task that fails after it staged on some servers removes the records it wrote (and only those: a record of another task stays).
		OnFail: func(ctx context.Context, t task.Task) { o.memoryApplyUndo(ctx, t) },
	}}
}

func (o *Ops) stepMemory(ctx context.Context, env *task.Env, server, mode string) error {
	p, err := inputOf[memoryApplyInput](env.Task)
	if err != nil {
		return err
	}
	var srv *memoryApplyServer
	for i := range p.Servers {
		if p.Servers[i].ServerID == server {
			srv = &p.Servers[i]
		}
	}
	if srv == nil {
		return fmt.Errorf("server %s is not in the task", server)
	}
	req := wire.MemoryStageRequest{Mode: mode, AdviceRevision: p.Revision, TaskID: env.Task.ID, Instances: srv.Instances}
	if mode == "revert" {
		req.TaskID = 0 // an administrator's revert removes every record, not only those of one task
	}
	res, err := o.memoryStage(ctx, server, req)
	if err != nil {
		return memoryStageError(server, err)
	}
	var parts []string
	for _, r := range res.Instances {
		switch {
		case mode == "revert" && r.NothingStaged:
			parts = append(parts, fmt.Sprintf("instance %d had none (it was restarted meanwhile)", r.InstanceID))
		case mode == "revert":
			parts = append(parts, fmt.Sprintf("instance %d reverted", r.InstanceID))
		case mode == "stage":
			parts = append(parts, fmt.Sprintf("instance %d: %d settings wait for a restart", r.InstanceID, len(r.Staged)))
		}
	}
	if len(parts) > 0 {
		_ = env.SetDetail(ctx, fmt.Sprintf("Server %s: %s.", server, strings.Join(parts, "; ")))
	}
	return nil
}

// memoryStageError gives a refusal of a server its words (the code of the internal answer is kept in the text).
func memoryStageError(server string, err error) error {
	var ae *peerclient.APIError
	if errors.As(err, &ae) {
		switch {
		case ae.Status == http.StatusConflict && ae.Code == "advice_stale":
			return fmt.Errorf("server %s: advice_stale: %s; compute the advice again", server, ae.Message)
		case ae.Code == "exceeds_memory":
			return fmt.Errorf("server %s: exceeds_memory: %s", server, ae.Message)
		}
		return fmt.Errorf("server %s: %s: %s", server, ae.Code, ae.Message)
	}
	return fmt.Errorf("server %s: %w", server, err)
}

func (o *Ops) memoryApplyUndo(ctx context.Context, t task.Task) {
	p, err := inputOf[memoryApplyInput](t)
	if err != nil || p.Mode == "revert" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, s := range p.Servers {
		var ins []wire.MemoryStageInstance
		for _, i := range s.Instances {
			ins = append(ins, wire.MemoryStageInstance{InstanceID: i.InstanceID})
		}
		if _, err := o.memoryStage(ctx, s.ServerID, wire.MemoryStageRequest{Mode: "revert", TaskID: t.ID, Instances: ins}); err != nil && o.Log != nil {
			o.Log.Warn("memory.apply: the records of a task that did not finish could not be removed", "task", t.ID, "server", s.ServerID, "error", err)
		}
	}
}

// CalculateMemory is calculateMemory. Without fresh it reads no server and opens no session, so it works while the feature is off; with fresh it
// first refreshes the report (the parts enabled and manual).
func (o *Ops) CalculateMemory(ctx context.Context, req warmup.CalcRequest) (warmup.Calculation, error) {
	core := o.Warmup()
	if req.Fresh {
		if _, err := core.Reader.Require(ctx, warmup.PartManual); err != nil {
			return warmup.Calculation{}, err
		}
		if _, err := core.RefreshReport(ctx, o.WarmupInspector(), false, time.Now()); err != nil {
			return warmup.Calculation{}, err
		}
	}
	return core.CalculateMemory(ctx, req, time.Now())
}

// WarmupMemoryBounds reads the bounds of the memory calculator for one server from the system database: the settings of the budget (the ceiling,
// the reserve and the two factors) and the ceiling override of the server, if it has one. It is the bounds function of the local settings of this
// server (the profile change of PATCH /this-server/settings): the read goes through the service connection of this server, never falls back to a
// default, and a read that fails is 503 so that nothing is staged. profileChange needs the switch "profiles" (409 warmup_disabled while it is off;
// a quota alone on a server that already has a profile is not behind the switch, it only has to pass the calculator).
func (o *Ops) WarmupMemoryBounds(ctx context.Context, serverID string, profileChange bool) (instance.CalcParams, error) {
	core := o.Warmup()
	s, err := core.Reader.Read(ctx)
	if err != nil {
		return instance.CalcParams{}, warmup.UnreadableProblem()
	}
	if profileChange && !s.PartEnabled(warmup.PartProfiles) {
		return instance.CalcParams{}, warmup.Disabled(s, warmup.PartProfiles)
	}
	over, err := core.ServerSettings(ctx)
	if err != nil {
		return instance.CalcParams{}, warmup.UnreadableProblem()
	}
	p := warmup.CalcParamsOf(s)
	for _, x := range over {
		if x.ServerID == serverID && x.MemoryCeilingPercent != nil {
			p.CeilingPercent = *x.MemoryCeilingPercent
		}
	}
	return p, nil
}
