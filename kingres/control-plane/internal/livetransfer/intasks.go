// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The task kinds and steps of the incoming direction (design section 10). No task of this feature is in a failover exclusion (rule R5). The cutover and the
// finish are not built in this stage: their steps answer 422 unsupported_operation (the seams are InSteps.Cutover and InSteps.Finish).
const (
	KindInPrepare  = "transfer.in.prepare"
	KindInPostcopy = "transfer.in.postcopy"
	KindInCutover  = "transfer.in.cutover"
	KindInFinish   = "transfer.in.finish"
)

// The steps of the incoming tasks.
const (
	StepInRecheck    StepID = "in.recheck"
	StepInPrivate    StepID = "in.private"
	StepInRules      StepID = "in.rules"
	StepInStructure  StepID = "in.structure"
	StepInDistribute StepID = "in.distribute"
	StepInSource     StepID = "in.source"
	StepInProgress   StepID = "in.progress"
	StepInCopying    StepID = "in.copying"

	StepInIndexes   StepID = "in.indexes"
	StepInStreaming StepID = "in.streaming"

	StepInCutover StepID = "in.cutover"
	StepInFinish  StepID = "in.finish"
)

// InTaskKinds are the kinds of the incoming direction.
var InTaskKinds = []string{KindInPrepare, KindInPostcopy, KindInCutover, KindInFinish}

func init() {
	TaskKinds = append(TaskKinds, InTaskKinds...)
	taskSteps[KindInPrepare] = []stepSpec{
		{id: StepInRecheck, name: "Check that the report is current"},
		{id: StepInPrivate, name: "Make the private database and install the extensions"},
		{id: StepInRules, name: "Close the private database to the requesting role"},
		{id: StepInStructure, name: "Make the structure as the requesting role"},
		{id: StepInDistribute, name: "Distribute the empty tables"},
		{id: StepInSource, name: "Create the publication and the slot on the source", nonIdempotent: true},
		{id: StepInProgress, name: "Create the progress row"},
		{id: StepInCopying, name: "Start the copy"},
	}
	taskSteps[KindInPostcopy] = []stepSpec{
		{id: StepInIndexes, name: "Create the secondary indexes", interruptible: true},
		{id: StepInStreaming, name: "Start the stream"},
	}
	taskSteps[KindInCutover] = []stepSpec{{id: StepInCutover, name: "Wait for the level, make the foreign keys, verify", interruptible: true}}
	taskSteps[KindInFinish] = []stepSpec{{id: StepInFinish, name: "Set the sequences, rename the database, remove the objects of the source", irreversible: true}}
}

// InSteps is the work of the incoming steps; the real implementation is in kingresd (it reaches the source, the router and the instance manager). Every
// step is at-least-once: it finds what an earlier run made.
type InSteps interface {
	Recheck(ctx context.Context, id int64) error
	// Private makes the private database, installs the extensions and the sharding extension, and records it before it is made (R13).
	Private(ctx context.Context, id int64) error
	// Rules applies (or removes) the hba reject rule of the requesting role on the private database.
	Rules(ctx context.Context, id int64, apply bool) error
	Structure(ctx context.Context, id int64) error
	Distribute(ctx context.Context, id int64) error
	// Source creates the publication and the main slot and records C0.
	Source(ctx context.Context, id int64) error
	Progress(ctx context.Context, id int64) error
	// Copying moves the transfer to copying.
	Copying(ctx context.Context, id int64) error
	Indexes(ctx context.Context, id int64) error
	// Streaming moves the transfer to streaming.
	Streaming(ctx context.Context, id int64) error
	// Teardown is the abandon of an incoming transfer: the slot, the publication that the transfer made, the private database and the rule.
	Teardown(ctx context.Context, id int64) error
	// SourceExists is the Recover of the slot step.
	SourceExists(ctx context.Context, id int64) (bool, error)
	// PrepareFailed is told when the prepare ended with an error: it ends the transfer as failed so that the janitor removes what was made.
	PrepareFailed(ctx context.Context, id int64, step StepID, cause error)
}

// ErrInNotBuilt is the answer of the steps that this stage does not have.
var ErrInNotBuilt = problem.New(problem.UnsupportedOp, "The cutover and the finish of an incoming transfer are not built yet.")

// InDriver is the Driver of the incoming steps.
type InDriver struct{ Steps InSteps }

var _ Driver = InDriver{}

// Do implements Driver.
func (d InDriver) Do(ctx context.Context, step StepID, in TaskInput) error {
	if d.Steps == nil {
		return Unavailable{}.Do(ctx, step, in)
	}
	id := in.TransferID
	var err error
	switch step {
	case StepInRecheck:
		return d.Steps.Recheck(ctx, id)
	case StepInPrivate:
		err = d.Steps.Private(ctx, id)
	case StepInRules:
		err = d.Steps.Rules(ctx, id, true)
	case StepInStructure:
		err = d.Steps.Structure(ctx, id)
	case StepInDistribute:
		err = d.Steps.Distribute(ctx, id)
	case StepInSource:
		err = d.Steps.Source(ctx, id)
	case StepInProgress:
		err = d.Steps.Progress(ctx, id)
	case StepInCopying:
		err = d.Steps.Copying(ctx, id)
	case StepInIndexes:
		return d.Steps.Indexes(ctx, id)
	case StepInStreaming:
		return d.Steps.Streaming(ctx, id)
	case StepInCutover, StepInFinish:
		return ErrInNotBuilt
	case StepAbandonAccess:
		return d.Steps.Rules(ctx, id, false)
	case StepAbandonTeardown:
		return d.Steps.Teardown(ctx, id)
	default:
		return errors.New("livetransfer: not a step of an incoming transfer")
	}
	if err != nil {
		// a prepare that cannot go on ends by itself (nothing would move the transfer on): the janitor removes what was made
		d.Steps.PrepareFailed(ctx, id, step, err)
	}
	return err
}

// Recover is the RecoverFor of the incoming steps: the slot step asks the source whether the slot exists.
func (d InDriver) Recover(ctx context.Context, step StepID, in TaskInput) (bool, error) {
	if step == StepInSource && d.Steps != nil {
		return d.Steps.SourceExists(ctx, in.TransferID)
	}
	return false, nil
}

// Router sends the steps of an incoming transfer to the incoming driver and the others to the outgoing one. The steps that both directions have (the
// abandon) are told apart by the direction of the record.
type Router struct {
	Out, In Driver
	// Direction reads the direction of a transfer ("in" or "out").
	Direction func(ctx context.Context, id int64) (string, error)
	// InRecover is the recover of the incoming steps; OutRecover the outgoing one.
	InRecover, OutRecover RecoverFor
}

var _ Driver = Router{}

// Do implements Driver.
func (r Router) Do(ctx context.Context, step StepID, in TaskInput) error {
	incoming, err := r.incoming(ctx, step, in.TransferID)
	if err != nil {
		return err
	}
	if incoming {
		return r.In.Do(ctx, step, in)
	}
	return r.Out.Do(ctx, step, in)
}

func (r Router) incoming(ctx context.Context, step StepID, id int64) (bool, error) {
	switch step {
	case StepInRecheck, StepInPrivate, StepInRules, StepInStructure, StepInDistribute, StepInSource, StepInProgress, StepInCopying, StepInIndexes, StepInStreaming, StepInCutover, StepInFinish:
		return true, nil
	case StepAbandonAccess, StepAbandonTeardown:
		if r.Direction == nil {
			return false, nil
		}
		dir, err := r.Direction(ctx, id)
		return dir == "in", err
	}
	return false, nil
}

// Recover implements RecoverFor over both directions.
func (r Router) Recover(ctx context.Context, step StepID, in TaskInput) (bool, error) {
	incoming, err := r.incoming(ctx, step, in.TransferID)
	if err != nil {
		return false, err
	}
	if incoming && r.InRecover != nil {
		return r.InRecover(ctx, step, in)
	}
	if !incoming && r.OutRecover != nil {
		return r.OutRecover(ctx, step, in)
	}
	return false, nil
}
