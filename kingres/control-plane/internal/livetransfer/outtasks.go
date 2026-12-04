// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The task kinds of the live transfer (design section 9; contract 0.44.0). The kinds of the incoming direction (transfer.in.*) are added with that
// direction. No task of this feature is in a failover exclusion (rule R5): each waits for a foreign server, and none holds anything of the cluster.
const (
	KindPreflight     = "transfer.preflight"
	KindOutPrepare    = "transfer.out.prepare"
	KindOutCutover    = "transfer.out.cutover"
	KindOutFinish     = "transfer.out.finish"
	KindAbandon       = "transfer.abandon"
	KindFailoverSlots = "transfer.failoverslots.apply"
)

// TaskKinds lists the kinds of this package; the subject of every kind but the last is the type "transfer" with the transfer id, and the subject of the
// failover-slot task is the cluster, id "failover-slots".
var TaskKinds = []string{KindPreflight, KindOutPrepare, KindOutCutover, KindOutFinish, KindAbandon, KindFailoverSlots}

// SubjectType and FailoverSlotsSubject are the subjects of the tasks.
const (
	SubjectType          = "transfer"
	FailoverSlotsSubject = "failover-slots"
)

// TaskInput is the input of every task of a transfer; it carries no secret.
type TaskInput struct {
	TransferID int64 `json:"transferId"`
	// RemoveTargetTables belongs to the abandon: drop the tables of the target that carry the marker of this transfer.
	RemoveTargetTables bool `json:"removeTargetTables,omitempty"`
}

// StepID names one step of a task for the driver.
type StepID string

// The steps, in the order of the design table of section 9.
const (
	StepPreflightRead  StepID = "preflight.read"
	StepPreflightProbe StepID = "preflight.probe"
	StepPreflightBuild StepID = "preflight.build"

	StepPrepareRecheck StepID = "prepare.recheck"
	StepPrepareRoles   StepID = "prepare.roles"
	StepPrepareRules   StepID = "prepare.rules"
	StepPrepareSource  StepID = "prepare.source"
	StepPreparePush    StepID = "prepare.push"

	StepCutConfirm   StepID = "cutover.confirm"
	StepCutPoint     StepID = "cutover.point"
	StepCutWaitSlots StepID = "cutover.waitslots"
	StepCutVerify    StepID = "cutover.verify"

	StepFinishDigests  StepID = "finish.digests"
	StepFinishTeardown StepID = "finish.teardown"
	StepFinishRules    StepID = "finish.rules"
	StepFinishRole     StepID = "finish.role"
	StepFinishState    StepID = "finish.state"

	StepAbandonState  StepID = "abandon.state"
	StepAbandonAccess StepID = "abandon.access"
	StepAbandonSlots  StepID = "abandon.slots"
	StepAbandonTarget StepID = "abandon.target"
	StepAbandonSource StepID = "abandon.source"
	StepAbandonEnd    StepID = "abandon.end"

	StepFailoverSlotsApply StepID = "failoverslots.apply"
)

// Driver does the work of one step. The real driver reads and writes the groups and the target (it needs the adapters of Source and Target and the
// records); a step that is run again must find its work done (every step is at-least-once, except where it is marked NonIdempotent below). A returned
// *problem.Problem keeps its code; any other error ends the step with a generic message (no text of a foreign server reaches a task, DXR-03).
type Driver interface {
	Do(ctx context.Context, step StepID, in TaskInput) error
}

// Unavailable is the driver of a build or a cluster that has no engine for the steps: every step answers that it is not built.
type Unavailable struct{}

// Do implements Driver.
func (Unavailable) Do(context.Context, StepID, TaskInput) error {
	return problem.New(problem.UnsupportedOp, "The steps of a live transfer are not available on this server.")
}

type stepSpec struct {
	id            StepID
	name          string
	irreversible  bool
	nonIdempotent bool
	interruptible bool
}

// The steps of each kind (design section 9). Creating the slot and creating a subscription on the target are NonIdempotent: the driver gives the
// Recover through the records (the object is recorded before it is made, rule R13), see RecoverFor.
var taskSteps = map[string][]stepSpec{
	KindPreflight: {
		{id: StepPreflightRead, name: "Read the record and the connection"},
		{id: StepPreflightProbe, name: "Probe the other server"},
		{id: StepPreflightBuild, name: "Build and store the report"},
	},
	KindOutPrepare: {
		{id: StepPrepareRecheck, name: "Check that the report is current"},
		{id: StepPrepareRoles, name: "Create the transfer role on every primary"},
		{id: StepPrepareRules, name: "Write and apply the access rules"},
		{id: StepPrepareSource, name: "Create the publications and the slots", nonIdempotent: true},
		{id: StepPreparePush, name: "Create the tables and the subscriptions on the target", nonIdempotent: true},
	},
	KindOutCutover: {
		{id: StepCutConfirm, name: "Check the confirmation and the open transactions", interruptible: true},
		{id: StepCutPoint, name: "Take the cut point of every group"},
		{id: StepCutWaitSlots, name: "Wait until every slot has confirmed its cut point", interruptible: true},
		{id: StepCutVerify, name: "Verify the target"},
	},
	KindOutFinish: {
		{id: StepFinishDigests, name: "Check that the digests agree"},
		{id: StepFinishTeardown, name: "Remove the subscriptions, the slots and the publications", irreversible: true},
		{id: StepFinishRules, name: "Remove the access rules"},
		{id: StepFinishRole, name: "End the sessions and drop the transfer role"},
		{id: StepFinishState, name: "Record that the transfer is finished"},
	},
	KindAbandon: {
		{id: StepAbandonState, name: "Record that the transfer is being abandoned"},
		{id: StepAbandonAccess, name: "Stop the target from reconnecting"},
		{id: StepAbandonSlots, name: "Drop the slots of the transfer", irreversible: true},
		{id: StepAbandonTarget, name: "Drop the subscriptions of the target"},
		{id: StepAbandonSource, name: "Drop the publications and the role"},
		{id: StepAbandonEnd, name: "Record the end of the transfer"},
	},
	KindFailoverSlots: {
		{id: StepFailoverSlotsApply, name: "Apply the settings of the slots that follow a failover"},
	},
}

// StepsOf returns the step ids of a kind in order (for tests and the console).
func StepsOf(kind string) []StepID {
	var out []StepID
	for _, s := range taskSteps[kind] {
		out = append(out, s.id)
	}
	return out
}

// RecoverFor is how a NonIdempotent step finds out, after a crash, whether its work is there. The real recover reads the objects that the step recorded
// (rule R13) and looks them up on the group or the target; nil means that the step cannot tell and the task fails with step_interrupted.
type RecoverFor func(ctx context.Context, step StepID, in TaskInput) (bool, error)

// cancellable is the cancel guard of each kind (design section 9): a preflight, a cutover and a prepare before its last step can be canceled; a finish
// only before it has removed anything; an abandon and the failover-slot task never.
func cancellable(kind string) func(t task.Task) bool {
	switch kind {
	case KindPreflight, KindOutCutover:
		return nil // every unfinished task is cancellable
	case KindOutPrepare:
		return func(t task.Task) bool { return t.DoneSteps() < 4 }
	case KindOutFinish:
		return func(t task.Task) bool { return t.DoneSteps() < 1 }
	}
	return func(task.Task) bool { return false }
}

// Definitions returns the task definitions of the live transfer over a driver. recover may be nil (no step can be recovered).
func Definitions(d Driver, recover RecoverFor) []task.Definition {
	if d == nil {
		d = Unavailable{}
	}
	var defs []task.Definition
	for _, kind := range TaskKinds {
		specs := taskSteps[kind]
		steps := make([]task.Step, len(specs))
		for i, sp := range specs {
			sp := sp
			st := task.Step{Name: sp.name, Irreversible: sp.irreversible, NonIdempotent: sp.nonIdempotent, Interruptible: sp.interruptible,
				Run: func(ctx context.Context, env *task.Env) error {
					in, err := inputOf(env.Task, kind)
					if err != nil {
						return err
					}
					return d.Do(ctx, sp.id, in)
				}}
			if sp.nonIdempotent && recover != nil {
				st.Recover = func(ctx context.Context, env *task.Env) (bool, error) {
					in, err := inputOf(env.Task, kind)
					if err != nil {
						return false, err
					}
					return recover(ctx, sp.id, in)
				}
			}
			steps[i] = st
		}
		defs = append(defs, task.Definition{Kind: kind, Steps: steps, Cancellable: cancellable(kind)})
	}
	return defs
}

func inputOf(t task.Task, kind string) (TaskInput, error) {
	var in TaskInput
	if len(t.Input) > 0 {
		if err := json.Unmarshal(t.Input, &in); err != nil {
			return in, fmt.Errorf("reading the task input: %w", err)
		}
	}
	if kind != KindFailoverSlots && in.TransferID <= 0 {
		return in, fmt.Errorf("the task %s has no transfer id", kind)
	}
	return in, nil
}
