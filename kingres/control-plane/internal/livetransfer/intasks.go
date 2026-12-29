// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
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

	StepInCutLevel  StepID = "in.cut.level"
	StepInCutKeys   StepID = "in.cut.keys"
	StepInCutVerify StepID = "in.cut.verify"

	StepInFinQuiet     StepID = "in.fin.quiet"
	StepInFinSequences StepID = "in.fin.sequences"
	StepInFinLedger    StepID = "in.fin.ledger"
	StepInFinViews     StepID = "in.fin.views"
	StepInFinRename    StepID = "in.fin.rename"
	StepInFinSource    StepID = "in.fin.source"
)

// InTaskKinds are the kinds of the incoming direction.
var InTaskKinds = []string{KindInPrepare, KindInPostcopy, KindInCutover, KindInFinish}

func init() {
	TaskKinds = append(TaskKinds, InTaskKinds...)
	taskSteps[KindInPrepare] = []stepSpec{
		{id: StepInRecheck, name: "Check that the report is current"},
		{id: StepInPrivate, name: "Make the private database and install the extensions"},
		{id: StepInRules, name: "Close the private database to the requesting role"},
		{id: StepInStructure, name: "Make the structure as the requesting role", interruptible: true}, // it may wait up to authentication_timeout
		{id: StepInDistribute, name: "Distribute the empty tables"},
		{id: StepInSource, name: "Create the publication and the slot on the source", nonIdempotent: true},
		{id: StepInProgress, name: "Create the progress row"},
		{id: StepInCopying, name: "Start the copy"},
	}
	taskSteps[KindInPostcopy] = []stepSpec{
		{id: StepInIndexes, name: "Create the secondary indexes", interruptible: true},
		{id: StepInStreaming, name: "Start the stream"},
	}
	taskSteps[KindInCutover] = []stepSpec{
		{id: StepInCutLevel, name: "Wait until the stream is level with the source", interruptible: true},
		{id: StepInCutKeys, name: "Make and validate the foreign keys", interruptible: true},
		{id: StepInCutVerify, name: "Verify the counts or the checksums", interruptible: true},
	}
	taskSteps[KindInFinish] = []stepSpec{
		{id: StepInFinQuiet, name: "Check that the source is quiet"},
		{id: StepInFinSequences, name: "Set the sequences on every node"},
		{id: StepInFinLedger, name: "Enable the ledger tables"},
		{id: StepInFinViews, name: "Refresh the materialized views"},
		{id: StepInFinRename, name: "Give the database its final name", irreversible: true},
		{id: StepInFinSource, name: "Remove the objects of the source and the rule", irreversible: true},
	}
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
	// CutLevel moves the transfer to cutover, waits for the level (the confirmation was given), and stops the applier.
	CutLevel(ctx context.Context, id int64, in TaskInput) error
	// CutKeys makes the foreign keys NOT VALID and validates them one at a time; a key that fails and is named by an acknowledgement not_valid_constraints:<name> stays NOT VALID.
	CutKeys(ctx context.Context, id int64, in TaskInput) error
	// CutVerify compares the source and the cluster (counts or checksums; there is no way to skip it) and moves the transfer to finishing.
	CutVerify(ctx context.Context, id int64, in TaskInput) error
	// FinQuiet is the re-check before anything is made final: no transaction of the published tables has committed on the source above the level that the cutover proved,
	// and none is open. It refuses with cutover_not_level (writers_active); changes that were already committed send the transfer back to the cutover (review M5).
	FinQuiet(ctx context.Context, id int64) error
	// FinSequences sets the sequences on every node.
	FinSequences(ctx context.Context, id int64) error
	// FinLedger makes the tables that the request marked ledger tables (their history starts here) and verifies the new chains.
	FinLedger(ctx context.Context, id int64) error
	// FinViews refreshes the materialized views and removes the progress schema.
	FinViews(ctx context.Context, id int64) error
	// FinRename gives the private database its final name on every server.
	FinRename(ctx context.Context, id int64) error
	// FinSource removes the slot, the publication of the transfer and the rule, and ends the transfer as finished.
	FinSource(ctx context.Context, id int64) error
	// Teardown is the abandon of an incoming transfer: the slot, the publication that the transfer made, the private database and the rule.
	Teardown(ctx context.Context, id int64) error
	// SourceExists is the Recover of the slot step.
	SourceExists(ctx context.Context, id int64) (bool, error)
	// PrepareFailed is told when the prepare ended with an error: it ends the transfer as failed so that the janitor removes what was made.
	PrepareFailed(ctx context.Context, id int64, step StepID, cause error)
}

// InDriver is the Driver of the incoming steps.
type InDriver struct{ Steps InSteps }

var _ Driver = InDriver{}

// Do implements Driver.
func (d InDriver) Do(ctx context.Context, step StepID, in TaskInput) error {
	if d.Steps == nil {
		return Unavailable{}.Do(ctx, step, in)
	}
	if h := StepHook; h != nil { // nil in a product build (see outdriver.go)
		h(ctx, step)
		if err := ctx.Err(); err != nil {
			return err
		}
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
	case StepInCutLevel:
		return d.Steps.CutLevel(ctx, id, in)
	case StepInCutKeys:
		return d.Steps.CutKeys(ctx, id, in)
	case StepInCutVerify:
		return d.Steps.CutVerify(ctx, id, in)
	case StepInFinQuiet:
		return d.Steps.FinQuiet(ctx, id)
	case StepInFinSequences:
		return d.Steps.FinSequences(ctx, id)
	case StepInFinLedger:
		return d.Steps.FinLedger(ctx, id)
	case StepInFinViews:
		return d.Steps.FinViews(ctx, id)
	case StepInFinRename:
		return d.Steps.FinRename(ctx, id)
	case StepInFinSource:
		return d.Steps.FinSource(ctx, id)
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
	case StepInRecheck, StepInPrivate, StepInRules, StepInStructure, StepInDistribute, StepInSource, StepInProgress, StepInCopying, StepInIndexes, StepInStreaming, StepInCutLevel, StepInCutKeys, StepInCutVerify, StepInFinQuiet, StepInFinSequences, StepInFinLedger, StepInFinViews, StepInFinRename, StepInFinSource:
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
