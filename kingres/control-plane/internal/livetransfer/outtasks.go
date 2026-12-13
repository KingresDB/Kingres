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

// The task kinds of the live transfer (design section 9; contract 0.52.0). The kinds of the incoming direction (transfer.in.*) are added with that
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
	// DropUntrackedSlots names the slots of the form of a tablesync slot that no record claims and that the abandon was asked to drop (never guessed at).
	DropUntrackedSlots []string `json:"dropUntrackedSlots,omitempty"`
	// TargetGone is the abandon's acknowledgement that the target will never answer again (review F7).
	TargetGone bool `json:"targetGone,omitempty"`
	// Verification is the mode of the cutover of an incoming transfer: counts or checksums (there is no way to skip it).
	Verification string `json:"verification,omitempty"`
	// AcknowledgeLedgerRestart is given by the cutover request when ledger tables are enabled (phase 14c).
	AcknowledgeLedgerRestart bool `json:"acknowledgeLedgerRestart,omitempty"`
	// Acknowledge names what the cutover of an incoming transfer was told to accept: not_valid_constraints:<name> leaves that foreign key NOT VALID when its rows violate it.
	Acknowledge []string `json:"acknowledge,omitempty"`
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
	StepCutSequences StepID = "cutover.sequences"

	StepFinishSequences StepID = "finish.sequences"
	StepFinishDigests   StepID = "finish.digests"
	StepFinishRules     StepID = "finish.rules"
	StepFinishTeardown  StepID = "finish.teardown"

	StepAbandonAccess   StepID = "abandon.access"
	StepAbandonTeardown StepID = "abandon.teardown"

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
		{id: StepCutSequences, name: "Set the sequences of the target ahead of the cluster's"},
	},
	KindOutFinish: {
		{id: StepFinishSequences, name: "Set the sequences of the target ahead of the cluster's"},
		{id: StepFinishDigests, name: "Check that the counts agree"},
		{id: StepFinishRules, name: "Remove the access rules"},
		{id: StepFinishTeardown, name: "Remove the subscriptions, the slots, the publications and the role", irreversible: true},
	},
	KindAbandon: {
		{id: StepAbandonAccess, name: "Stop the target from reconnecting"},
		{id: StepAbandonTeardown, name: "Drop the slots, the subscriptions, the publications and the role", irreversible: true},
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
// only before it has removed the access rules; an abandon and the failover-slot task never.
func cancellable(kind string) func(t task.Task) bool {
	switch kind {
	case KindPreflight, KindOutCutover:
		return nil // every unfinished task is cancellable
	case KindInPrepare:
		return func(t task.Task) bool { return t.DoneSteps() < 7 } // before the copy is started
	case KindInPostcopy:
		return nil
	case KindInCutover:
		return func(t task.Task) bool { return t.DoneSteps() < 2 } // until the foreign keys are made
	case KindInFinish:
		return func(task.Task) bool { return false }
	case KindOutPrepare:
		return func(t task.Task) bool { return t.DoneSteps() < 4 }
	case KindOutFinish:
		return func(t task.Task) bool { return t.DoneSteps() < 3 } // before finish.rules is done (the sequences, the digests, the rules)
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
