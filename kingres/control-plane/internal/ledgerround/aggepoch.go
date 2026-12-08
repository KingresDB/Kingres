// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerround

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// A new epoch of the aggregate log (design phase8-multinode-ledger.md 5.1 and 19, "Epochs"; review finding M4).
//
// After an accepted restore of the system database the aggregate log of a database no longer extends what the witnesses cosigned: every
// witness refuses it, which is the detection. The way on is a new aggregate log under a new origin that the witnesses accept only through a
// closing statement of the old one:
//
//  1. The new origin is under the same origin prefix (so the lock of the prefix is not in the way): the identifier of epoch e is
//     ledgerlog.AggregateIDEpoch. The operator declares it at each witness as a successor of the old origin (witness configuration), and
//     reads it first with PlanAggregateEpoch.
//  2. Every enabled witness is asked for the checkpoint it holds of the old origin; the head that most witnesses hold (the larger one on a
//     tie) must be held by at least k of them (k of the policy, at least 1).
//  3. A closing statement naming that head, the new origin and the new epoch is signed under the name of the old origin. A dry run at the
//     witnesses that hold the head must show that at least k would record it (nothing is sent, nothing changes if not); then the old log
//     is frozen at that head (aggepoch_freeze.go: no new checkpoint, so no witness can be taken past the head), and the statement is
//     sent to each witness that holds the head. The old log is closed HERE only after at least k witnesses accepted. A repeat of the start
//     gives the same statement (a signature of Ed25519 is deterministic), reuses the frozen head and the same answers.
//  4. The old log is closed, the log of epoch e + 1 is created under the new origin, and its row remembers what it closes (in its detail:
//     "epoch-start closes <old origin> <size> <root>"). Every checkpoint of that log carries the extension lines `epoch e + 1` and
//     `closes <old origin> <size> <root>`; a witness cosigns its first checkpoint only with them.
//
// The tail of the old log above the head the witnesses hold is declared lost by the statement, which is how the loss becomes visible.
// No event of the publication is written: the verifier reads events of kind epoch-closed for chain logs only, and the epoch lines of the
// checkpoint and the statement at the witnesses are what the aggregate log's epoch change rests on.

// Errors of StartAggregateEpoch (each is a refusal that changed nothing, unless it says otherwise).
var (
	// ErrNoAggregate: the database has no open aggregate log.
	ErrNoAggregate = errors.New("ledgerround: the database has no open aggregate log")
	// ErrNoWitnesses: no witness is configured, so a restore needs no epoch (the log continues, as before witnesses existed).
	ErrNoWitnesses = errors.New("ledgerround: no enabled witness is configured")
	// ErrNoHead: no witness holds a checkpoint of the old log (nothing to close).
	ErrNoHead = errors.New("ledgerround: no witness holds a checkpoint of the aggregate log")
	// ErrHeadNotHeld: the best head is held by fewer witnesses than the threshold of the policy.
	ErrHeadNotHeld = errors.New("ledgerround: no checkpoint of the aggregate log is held by as many witnesses as the policy needs")
	// ErrEpochRefused: every witness that was asked refused the closing statement (the usual cause: the new origin is not declared as a
	// successor in its configuration). Nothing was changed here.
	ErrEpochRefused = errors.New("ledgerround: no witness accepted the closing statement")
	// ErrTooFewAccepted: fewer witnesses accepted the closing statement than the policy needs (k, or every enabled witness when the policy has
	// no threshold). Nothing was changed here; the witnesses that did accept stay closed at their side, and a repeat of the start sends the
	// same statement to the others.
	ErrTooFewAccepted = fmt.Errorf("%w: too few witnesses accepted the closing statement", ErrEpochRefused)
	// ErrHeadNotAgreed: the policy has no threshold, so every enabled witness must report the same head of the old log.
	ErrHeadNotAgreed = fmt.Errorf("%w: the policy has no threshold and the enabled witnesses do not all report the same head of the log", ErrEpochRefused)
	// ErrHeadNotConfirmed: the policy has no threshold and the request did not confirm the head (confirmHead "<size>:<root in hex>"), or
	// confirmed another one.
	ErrHeadNotConfirmed = fmt.Errorf("%w: the head to close is not confirmed", ErrEpochRefused)
)

// EpochHead is what a witness answered when it was asked for the checkpoint it holds of an origin.
type EpochHead struct {
	Witness string
	// None: the witness has never cosigned the log. Err: the answer was not usable (not reached, not verified).
	None bool
	Err  string
	// Stale: the checkpoint it serves was cosigned longer ago than the maximum age. Size and Root are set. A stale head does not count when a head is
	// chosen (finding N4), and counts for the completion of a start that froze the log at exactly that head (finding N14): the freeze fixes the
	// head, so the age rule, which stops an old head from being chosen, has nothing left to decide; a witness that holds more refuses the
	// statement itself.
	Stale bool
	Size  int64
	Root  []byte
}

// EpochWitnesses is what the collector needs of the witnesses (implemented by internal/ledgerwitness).
type EpochWitnesses interface {
	// EpochHeads asks every enabled witness for the checkpoint it holds of origin, verified under keys (the log) and under the key of the
	// witness; threshold is the k of the policy (0 when none is set).
	EpochHeads(ctx context.Context, origin string, keys []ed25519.PublicKey) (heads []EpochHead, threshold int, err error)
	// EpochClose sends the signed closing statement to the witness of this name.
	EpochClose(ctx context.Context, witnessName string, statement []byte) error
	// EpochCheck is the dry run of EpochClose: the witness records nothing; recorded is true when it has the statement already, false when it
	// would record it. A refusal is a plain error; an answer that was not got is an error wrapping ErrWitnessUnknown.
	EpochCheck(ctx context.Context, witnessName string, statement []byte) (recorded bool, err error)
}

// AggregateEpochPlan is what StartAggregateEpoch would do: the origins the operator declares at the witnesses.
type AggregateEpochPlan struct {
	Database     string
	Epoch        int
	Origin       string
	NextEpoch    int
	NextOrigin   string
	Witnessed    bool
	Waiting      bool // a start was begun and its successor is not created yet
	ClosingSize  int64
	ClosingRoot  []byte
	ClosingKnown bool
	// Frozen: a start has frozen the open log at FrozenHead ("<size>:<root in hex>"); see aggepoch_freeze.go. Not in the REST view yet.
	Frozen     bool
	FrozenHead string
}

// AggregateEpochResult is what a start did.
type AggregateEpochResult struct {
	AggregateEpochPlan
	// Accepted are the witnesses that recorded the closing statement; Behind those that hold another head, did not answer or refused: they
	// stay on the old log until they are replaced or hold the head.
	Accepted, Behind []string
	// Resent are the witnesses that recorded the same closing statement in a repeat of the start (a witness that had recorded it already
	// answers the same, so a witness may be both here and in Accepted of the first call).
	Resent []string
	// Refusals are the texts (never more than a short sentence) of the refusals, by witness.
	Refusals map[string]string
}

// epochMark is the start of the detail of the row of a log that begins an epoch, and closedMark of one that an epoch start closed.
const (
	epochMark  = "epoch-start closes "
	closedMark = ledgerpub.ClosedAggregatePrefix
)

func closesDetail(prefix string, c witness.Closing) string {
	return prefix + c.Old + " " + strconv.FormatInt(int64(c.Size), 10) + " " + base64.StdEncoding.EncodeToString(c.Root[:]) //nolint:gosec // a size below 2^62
}

// parseCloses reads what closesDetail wrote after the prefix.
func parseCloses(detail, prefix string) (witness.Closing, bool) {
	rest, ok := strings.CutPrefix(detail, prefix)
	if !ok {
		return witness.Closing{}, false
	}
	f := strings.Fields(rest)
	if len(f) < 3 {
		return witness.Closing{}, false
	}
	size, err := strconv.ParseUint(f[1], 10, 62)
	if err != nil {
		return witness.Closing{}, false
	}
	root, err := base64.StdEncoding.DecodeString(f[2])
	if err != nil || len(root) != 32 {
		return witness.Closing{}, false
	}
	c := witness.Closing{Old: f[0], Size: size}
	copy(c.Root[:], root)
	return c, true
}

// aggregateExtensions are the extension lines of every checkpoint of an aggregate log that began an epoch (none for epoch 1).
func aggregateExtensions(l ledgerpub.LogRow) []string {
	if l.Kind != ledgerpub.KindAggregate || l.Epoch < 2 {
		return nil
	}
	c, ok := parseCloses(l.Detail, epochMark)
	if !ok {
		return nil
	}
	c.Epoch = l.Epoch
	return c.Extensions()
}

// aggregateRows finds the open aggregate log of a database, and the closed one that an epoch start closed and whose successor does not
// exist yet (a start that was interrupted).
func aggregateRows(logs []ledgerpub.LogRow, db string) (open, waiting *ledgerpub.LogRow) {
	open = openAggregate(logs, db)
	var latest *ledgerpub.LogRow
	for i := range logs {
		l := &logs[i]
		if l.Kind != ledgerpub.KindAggregate || l.Database != db {
			continue
		}
		if latest == nil || l.Epoch > latest.Epoch {
			latest = l
		}
	}
	if latest != nil && latest.State == ledgerpub.StateClosed && strings.HasPrefix(latest.Detail, closedMark) {
		waiting = latest
	}
	return open, waiting
}

func (c *Collector) epochOrigin(prefix string, clusterID []byte, db string, epoch int) (string, error) {
	var id [32]byte
	copy(id[:], clusterID)
	return ledgerlog.AggregateOrigin(prefix, ledgerlog.AggregateIDEpoch(id, db, epoch))
}

// PlanAggregateEpoch says which origins a start would use, so that the operator can declare the new one at every witness first.
func (c *Collector) PlanAggregateEpoch(ctx context.Context, db string) (AggregateEpochPlan, error) {
	plan := AggregateEpochPlan{Database: db}
	logs, err := c.cfg.Store.Logs(ctx)
	if err != nil {
		return plan, err
	}
	open, waiting := aggregateRows(logs, db)
	pc, err := c.cfg.Keys.Publication(ctx)
	if err != nil {
		return plan, err
	}
	if pc.ClusterID == nil {
		return plan, ErrNoAggregate
	}
	plan.Witnessed = c.cfg.EpochWitnesses != nil
	switch {
	case waiting != nil:
		plan.Waiting, plan.Epoch, plan.Origin = true, waiting.Epoch, waiting.Origin
		if cl, ok := parseCloses(waiting.Detail, closedMark); ok {
			plan.ClosingSize, plan.ClosingRoot, plan.ClosingKnown = int64(cl.Size), cl.Root[:], true //nolint:gosec // below 2^62
		}
	case open != nil:
		plan.Epoch, plan.Origin = open.Epoch, open.Origin
		plan.FrozenHead, plan.Frozen = frozenHead(open.Detail)
	default:
		return plan, ErrNoAggregate
	}
	plan.NextEpoch = plan.Epoch + 1
	plan.NextOrigin, err = c.epochOrigin(pc.Prefix, pc.ClusterID, db, plan.NextEpoch)
	return plan, err
}

func (c *Collector) hook(point string) error {
	if c.cfg.Hook == nil {
		return nil
	}
	return c.cfg.Hook(point)
}

// ---- the REST view (contract 0.51.0: getLedgerAggregateEpoch, startLedgerAggregateEpoch) ----

func epochView(p AggregateEpochPlan) api.LedgerAggregateEpoch {
	v := api.LedgerAggregateEpoch{Database: p.Database, Epoch: p.Epoch, Origin: p.Origin, NextEpoch: p.NextEpoch, NextOrigin: p.NextOrigin, Witnessed: p.Witnessed, Waiting: p.Waiting}
	if p.ClosingKnown {
		size, root := p.ClosingSize, hexOf(p.ClosingRoot)
		v.ClosingSize, v.ClosingRoot = &size, &root
	}
	v.Frozen = p.Frozen
	if p.Frozen {
		h := p.FrozenHead
		v.FrozenHead = &h
	}
	return v
}

func epochProblem(err error) error {
	switch {
	case errors.Is(err, ErrNoAggregate):
		return problem.New(problem.LedgerNotPublished, "The ledger of this database has no published aggregate yet.")
	case errors.Is(err, ErrNoWitnesses), errors.Is(err, ErrNotFrozen), errors.Is(err, ErrNoHead), errors.Is(err, ErrHeadNotHeld), errors.Is(err, ErrEpochRefused):
		return problem.New(problem.LedgerEpochRefused, strings.TrimPrefix(err.Error(), "ledgerround: ")+". Nothing was changed.")
	}
	var p *problem.Problem
	if errors.As(err, &p) {
		return p
	}
	return problem.New(problem.ServiceUnavailable, "The aggregate log cannot be changed now.").WithRetryAfter(5)
}

// AggregateEpoch is getLedgerAggregateEpoch.
func (c *Collector) AggregateEpoch(ctx context.Context, db string) (api.LedgerAggregateEpoch, error) {
	p, err := c.PlanAggregateEpoch(ctx, db)
	if err != nil {
		return api.LedgerAggregateEpoch{}, epochProblem(err)
	}
	return epochView(p), nil
}

// StartAggregateEpochRequest is startLedgerAggregateEpoch.
func (c *Collector) StartAggregateEpochRequest(ctx context.Context, db, actor string, in api.LedgerAggregateEpochRequest) (api.LedgerAggregateEpochResult, error) {
	var fe []problem.FieldError
	if in.Confirm != db {
		fe = append(fe, problem.FieldError{Field: "/confirm", Message: "must equal the name of the database", Code: "confirm_mismatch"})
	}
	if in.Kind != "restore" && in.Kind != "other" {
		fe = append(fe, problem.FieldError{Field: "/kind", Message: "restore or other", Code: "invalid_value"})
	}
	if in.ConfirmHead != "" && !confirmHeadRE.MatchString(in.ConfirmHead) {
		fe = append(fe, problem.FieldError{Field: "/confirmHead", Message: "size:root in hex", Code: "invalid_value"})
	}
	if n := len([]rune(in.Reason)); n < 1 || n > 200 {
		fe = append(fe, problem.FieldError{Field: "/reason", Message: "1 to 200 characters", Code: "invalid_length"})
	}
	if len(fe) > 0 {
		return api.LedgerAggregateEpochResult{}, problem.Validation("The request is not valid.", fe...)
	}
	res, err := c.StartAggregateEpochConfirmed(ctx, db, in.Kind, in.Reason, actor, in.ConfirmHead)
	if err != nil {
		return api.LedgerAggregateEpochResult{}, epochProblem(err)
	}
	out := api.LedgerAggregateEpochResult{LedgerAggregateEpoch: epochView(res.AggregateEpochPlan), Accepted: res.Accepted, Behind: res.Behind, Resent: res.Resent}
	if out.Accepted == nil {
		out.Accepted = []string{}
	}
	if out.Resent == nil {
		out.Resent = []string{}
	}
	if out.Behind == nil {
		out.Behind = []string{}
	}
	return out, nil
}

var confirmHeadRE = regexp.MustCompile(`^[0-9]+:[0-9a-f]{64}$`)

// usable tells whether the head can be counted: it was read, and it is not stale unless the start froze the log at its head.
func (h EpochHead) usable(frozen bool) bool { return !h.None && h.Err == "" && (!h.Stale || frozen) }

// AbandonAggregateEpochRequest is abandonLedgerAggregateEpochStart.
func (c *Collector) AbandonAggregateEpochRequest(ctx context.Context, db, actor string, in api.LedgerAggregateEpochAbandonRequest) (api.LedgerAggregateEpoch, error) {
	var fe []problem.FieldError
	if in.Confirm != db {
		fe = append(fe, problem.FieldError{Field: "/confirm", Message: "must equal the name of the database", Code: "confirm_mismatch"})
	}
	if n := len([]rune(in.Reason)); n < 1 || n > 200 {
		fe = append(fe, problem.FieldError{Field: "/reason", Message: "1 to 200 characters", Code: "invalid_length"})
	}
	if len(fe) > 0 {
		return api.LedgerAggregateEpoch{}, problem.Validation("The request is not valid.", fe...)
	}
	if err := c.AbandonAggregateEpochStart(ctx, db, actor+": "+in.Reason); err != nil {
		return api.LedgerAggregateEpoch{}, epochProblem(err)
	}
	return c.AggregateEpoch(ctx, db)
}

// ResendAggregateEpochRequest is resendLedgerAggregateEpochClosing.
func (c *Collector) ResendAggregateEpochRequest(ctx context.Context, db string) (api.LedgerAggregateEpochResult, error) {
	res, err := c.ResendAggregateEpochClosing(ctx, db)
	if err != nil {
		return api.LedgerAggregateEpochResult{}, epochProblem(err)
	}
	out := api.LedgerAggregateEpochResult{LedgerAggregateEpoch: epochView(res.AggregateEpochPlan), Accepted: []string{}, Behind: res.Behind, Resent: res.Resent}
	if out.Resent == nil {
		out.Resent = []string{}
	}
	if out.Behind == nil {
		out.Behind = []string{}
	}
	return out, nil
}
