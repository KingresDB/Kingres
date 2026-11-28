// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerround

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// The freeze of the old aggregate log while an epoch start is under way (review of b613ccb7ab, N9).
//
// A start that has sent its closing statement to some witnesses and not to enough of them would, with the old log still running, leave those
// witnesses closed at head H while the others follow the log to H' above H: no later start could get k witnesses on one head. So:
//
//   - Before anything is sent, the witnesses that hold the chosen head H are asked in a dry run (witness.Client.CheckCloseLog) whether they
//     would record the statement. If fewer than the threshold would (the usual cause: the successor is not declared at enough witnesses),
//     the start is refused and nothing is sent and nothing is frozen.
//   - Then the old log is frozen at H: the row keeps its state and gets the marker `epoch-closing <size>:<root in hex>` in its detail. A frozen
//     log gets no new leaf and no new checkpoint here (Collector.aggregate), and the witness job submits nothing of it (ledgerwitness), so no
//     witness can be taken past H. The freeze ends when the start completes (the log is closed) or is abandoned.
//   - A start that finds the log frozen reuses the frozen H (the witnesses that recorded the statement hold H and cannot move).
//   - AbandonAggregateEpochStart removes the freeze, and only when no enabled witness has recorded the statement (each is asked in the
//     dry run; one that cannot be asked counts as "not known" and blocks the abandonment). Once a witness recorded it, the only way forward
//     is to complete the start with the same head.

const freezeToken = "epoch-closing"

// Errors of the freeze.
var (
	// ErrWitnessUnknown: a witness could not be asked (no answer, a failure of the witness): what it holds is not known.
	ErrWitnessUnknown = errors.New("ledgerround: a witness could not be asked")
	// ErrCannotClose: the dry run found fewer witnesses that would record the closing statement than the policy needs. Nothing was sent and
	// nothing was frozen.
	ErrCannotClose = fmt.Errorf("%w: too few witnesses would record the closing statement", ErrEpochRefused)
	// ErrNotFrozen: the start of an epoch is not under way for this database.
	ErrNotFrozen = errors.New("ledgerround: no epoch start is under way for this database (its aggregate log is not frozen)")
	// ErrAbandonRefused: a witness recorded the closing statement or could not be asked, so the start cannot be abandoned; complete it with
	// the same head.
	ErrAbandonRefused = fmt.Errorf("%w: the start cannot be abandoned", ErrEpochRefused)
)

// Frozen tells whether an epoch start froze the aggregate log (an open log with the marker in its detail).
func Frozen(l ledgerpub.LogRow) bool {
	if l.Kind != ledgerpub.KindAggregate || l.State == ledgerpub.StateClosed {
		return false
	}
	_, ok := frozenHead(l.Detail)
	return ok
}

// frozenHead reads the head of the marker.
func frozenHead(detail string) (head string, ok bool) {
	f := strings.Fields(detail)
	for i, t := range f {
		if t == freezeToken && i+1 < len(f) {
			return f[i+1], true
		}
	}
	return "", false
}

// parseHead reads "<size>:<root in hex>".
func parseHead(head string) (size int64, root []byte, ok bool) {
	a, b, found := strings.Cut(head, ":")
	if !found {
		return 0, nil, false
	}
	n, err := strconv.ParseInt(a, 10, 64)
	r, err2 := hex.DecodeString(b)
	if err != nil || err2 != nil || n < 0 || len(r) != 32 {
		return 0, nil, false
	}
	return n, r, true
}

// withoutFreeze is the detail without the marker (what the row said before the freeze).
func withoutFreeze(detail string) string {
	f := strings.Fields(detail)
	for i, t := range f {
		if t == freezeToken {
			return strings.Join(f[:i], " ")
		}
	}
	return detail
}

func withFreeze(detail, head string) string {
	d := withoutFreeze(detail)
	if d != "" {
		d += " "
	}
	return d + freezeToken + " " + head
}

// AbandonAggregateEpochStart ends the freeze of the aggregate log of a database without an epoch change. It is allowed only while no
// enabled witness has recorded the closing statement; every witness is asked, and one that cannot be asked blocks it.
func (c *Collector) AbandonAggregateEpochStart(ctx context.Context, db, actor string) error {
	l := c.lock(db)
	l.Lock()
	defer l.Unlock()
	logs, err := c.cfg.Store.Logs(ctx)
	if err != nil {
		return err
	}
	open := openAggregate(logs, db)
	if open == nil {
		return ErrNoAggregate
	}
	head, ok := frozenHead(open.Detail)
	if !ok {
		return ErrNotFrozen
	}
	pc, err := c.prepare(ctx)
	if err != nil {
		return err
	}
	if ew := c.cfg.EpochWitnesses; ew != nil {
		size, root, ok := parseHead(head)
		if !ok {
			return fmt.Errorf("ledgerround: the frozen head %q of %s does not parse", head, open.Origin)
		}
		cl := witness.Closing{Old: open.Origin, Size: uint64(size), Epoch: open.Epoch + 1} //nolint:gosec // a stored size
		copy(cl.Root[:], root)
		if cl.New, err = c.epochOrigin(pc.Prefix, pc.ClusterID, db, cl.Epoch); err != nil {
			return err
		}
		note, err := signClosing(ctx, pc.Signers, cl)
		if err != nil {
			return err
		}
		heads, _, err := ew.EpochHeads(ctx, open.Origin, epochKeys(pc))
		if err != nil {
			return err
		}
		for _, h := range heads {
			recorded, cerr := ew.EpochCheck(ctx, h.Witness, note)
			switch {
			case cerr == nil && recorded:
				return fmt.Errorf("%w: the witness %s recorded the closing statement; complete the start with the same head %s", ErrAbandonRefused, h.Witness, head)
			case errors.Is(cerr, ErrWitnessUnknown):
				return fmt.Errorf("%w: it is not known whether the witness %s recorded the closing statement (%v); try again when it answers", ErrAbandonRefused, h.Witness, cerr)
			}
			// any other answer is a refusal of the statement: that witness did not record it
		}
	}
	if err := c.cfg.Store.SetState(ctx, pc.Term, open.ID, open.State, withoutFreeze(open.Detail)); err != nil {
		return err
	}
	c.log.Info("an epoch start of the aggregate log was abandoned", "database", db, "origin", open.Origin, "head", head, "by", actor)
	return nil
}

// ResendAggregateEpochClosing sends the closing statement of the epoch that the open aggregate log began to the witnesses that hold its
// head and have not recorded it (finding N11), at any time: also after the first checkpoint of the new log, when a repeat of the start would
// begin another epoch. A witness that recorded it follows the new log, and the witness job then sends it the checkpoints (the consistency
// proof of a first checkpoint is trivial, and every checkpoint of the log carries the lines of the closing). It changes nothing here.
func (c *Collector) ResendAggregateEpochClosing(ctx context.Context, db string) (AggregateEpochResult, error) {
	var res AggregateEpochResult
	l := c.lock(db)
	l.Lock()
	defer l.Unlock()
	logs, err := c.cfg.Store.Logs(ctx)
	if err != nil {
		return res, err
	}
	open := openAggregate(logs, db)
	if open == nil {
		return res, ErrNoAggregate
	}
	cl, ok := parseCloses(open.Detail, epochMark)
	if !ok || c.cfg.EpochWitnesses == nil {
		return res, ErrNoWitnesses
	}
	pc, err := c.prepare(ctx)
	if err != nil {
		return res, err
	}
	cl.Epoch, cl.New = open.Epoch, open.Origin
	note, err := signClosing(ctx, pc.Signers, cl)
	if err != nil {
		return res, err
	}
	res.Database, res.Witnessed = db, true
	res.Resent, res.Behind, res.Refusals = c.resend(ctx, epochKeys(pc), cl, note)
	res.AggregateEpochPlan = AggregateEpochPlan{Database: db, Epoch: open.Epoch, Origin: open.Origin, Witnessed: true,
		ClosingSize: int64(cl.Size), ClosingRoot: cl.Root[:], ClosingKnown: true} //nolint:gosec // below 2^62
	return res, nil
}
