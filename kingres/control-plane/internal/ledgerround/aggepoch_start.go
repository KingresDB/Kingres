// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerround

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerkeys"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgersign"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// The start of an epoch (review of 34474041d8: N2, N4, N5; of b613ccb7ab: N9).
//
//   - The old log is closed here, and the successor created, only after at least k witnesses accepted the closing statement (k of the
//     policy; with no threshold every enabled witness, all of them reporting the same head, and the request confirms that head). Before
//     anything is sent a dry run at the witnesses must show that k would accept, or the start is refused with nothing sent and nothing
//     changed; then the old log is frozen at the head (aggepoch_freeze.go). If fewer than k accept after all, the log stays frozen at that
//     head, a witness that did accept stays closed at its side, which is harmless because no witness can be taken past the head and the
//     statement is deterministic: a repeat of the start reuses the head and sends the same statement again, and a witness that recorded it
//     answers the same. The start can be abandoned (unfrozen) only while no witness recorded the statement.
//   - A repeat of the start while the successor has no checkpoint yet (and a start that finds the old log closed and the successor missing)
//     sends the statement again to the witnesses that hold the closing head, and reports who recorded it (resent) and who is still behind.
//   - The signed statement is kept in the detail of the closed log (ledgerpub.ClosingNote) and served and bundled with it.

// StartAggregateEpoch is StartAggregateEpochConfirmed without a confirmation of the head.
func (c *Collector) StartAggregateEpoch(ctx context.Context, db, kind, reason, actor string) (AggregateEpochResult, error) {
	return c.StartAggregateEpochConfirmed(ctx, db, kind, reason, actor, "")
}

// StartAggregateEpochConfirmed ends the aggregate log of a database and begins the next epoch (see the comment at the top of aggepoch.go and
// of this file). Every step is idempotent and resumable; a start that failed before enough witnesses accepted changed nothing here.
// confirmHead is "<size>:<root in hex>" of the head the operator expects to close; it is required when the policy has no threshold and is
// checked against the chosen head whenever it is given.
func (c *Collector) StartAggregateEpochConfirmed(ctx context.Context, db, kind, reason, actor, confirmHead string) (AggregateEpochResult, error) {
	var res AggregateEpochResult
	if !EpochKinds[kind] {
		return res, fmt.Errorf("ledgerround: the kind of an epoch start is restore, failover-loss or other")
	}
	l := c.lock(db)
	l.Lock()
	defer l.Unlock()
	logs, err := c.cfg.Store.Logs(ctx)
	if err != nil {
		return res, err
	}
	open, waiting := aggregateRows(logs, db)
	if open == nil && waiting == nil {
		return res, ErrNoAggregate
	}
	pc, err := c.prepare(ctx)
	if err != nil {
		return res, err
	}
	res.Database = db
	res.Witnessed = c.cfg.EpochWitnesses != nil
	keys := epochKeys(pc)
	var closing witness.Closing
	var old ledgerpub.LogRow
	var note []byte
	switch {
	case waiting != nil:
		// a start that closed the old log and did not create the successor: finish it
		old = *waiting
		cl, ok := parseCloses(waiting.Detail, closedMark)
		if !ok {
			return res, fmt.Errorf("ledgerround: the closed aggregate log %s does not say what it closed", waiting.Origin)
		}
		closing = cl
		closing.Epoch = old.Epoch + 1
		if closing.New, err = c.epochOrigin(pc.Prefix, pc.ClusterID, db, closing.Epoch); err != nil {
			return res, err
		}
		res.Waiting = true
		if note, err = signClosing(ctx, pc.Signers, closing); err != nil {
			return res, err
		}
		res.Resent, res.Behind, res.Refusals = c.resend(ctx, keys, closing, note)
	case open.Epoch > 1 && open.Size == 0:
		// the epoch that an earlier start began has no checkpoint yet: nothing changes here, and a start again would only skip an epoch. The
		// statement goes again to the witnesses that hold the head and have not recorded it.
		res.AggregateEpochPlan = AggregateEpochPlan{Database: db, Epoch: open.Epoch, Origin: open.Origin, Witnessed: res.Witnessed}
		if cl, ok := parseCloses(open.Detail, epochMark); ok && c.cfg.EpochWitnesses != nil {
			cl.Epoch, cl.New = open.Epoch, open.Origin
			n, err := signClosing(ctx, pc.Signers, cl)
			if err != nil {
				return res, err
			}
			res.Resent, res.Behind, res.Refusals = c.resend(ctx, keys, cl, n)
			res.ClosingSize, res.ClosingRoot, res.ClosingKnown = int64(cl.Size), cl.Root[:], true //nolint:gosec // below 2^62
		}
		return res, nil
	default:
		old = *open
		var cr epochClosing
		cr, err = c.closeAtWitnesses(ctx, pc, keys, db, old, confirmHead)
		res.Accepted, res.Behind, res.Refusals = cr.accepted, cr.behind, cr.refusals
		if err != nil {
			return res, err
		}
		closing, note = cr.closing, cr.note
		if err := c.hook("after-witnesses"); err != nil {
			return res, err
		}
		detail := closesDetail(closedMark, closing) + " " + base64.StdEncoding.EncodeToString(note)
		if err := c.cfg.Store.SetState(ctx, pc.Term, old.ID, ledgerpub.StateClosed, detail); err != nil {
			return res, err
		}
		if err := c.hook("after-close"); err != nil {
			return res, err
		}
	}
	// the successor: created once, and told what it closes
	have := false
	for _, x := range logs {
		if x.Kind == ledgerpub.KindAggregate && x.Database == db && x.Epoch == closing.Epoch {
			have = true
		}
	}
	if !have {
		row, err := c.cfg.Store.CreateLog(ctx, pc.Term, ledgerpub.LogRow{Kind: ledgerpub.KindAggregate, Database: db, Epoch: closing.Epoch, Origin: closing.New})
		if err != nil {
			return res, err
		}
		if err := c.cfg.Store.SetState(ctx, pc.Term, row.ID, ledgerpub.StateActive, closesDetail(epochMark, closing)); err != nil {
			return res, err
		}
	} else if all, lerr := c.cfg.Store.Logs(ctx); lerr == nil {
		// a crash between the creation and the note: the row exists without it
		for _, x := range all {
			if x.Kind == ledgerpub.KindAggregate && x.Database == db && x.Epoch == closing.Epoch && x.State == ledgerpub.StateActive && x.Detail == "" {
				if err := c.cfg.Store.SetState(ctx, pc.Term, x.ID, ledgerpub.StateActive, closesDetail(epochMark, closing)); err != nil {
					return res, err
				}
			}
		}
	}
	c.log.Info("a new epoch of the aggregate log", "database", db, "epoch", closing.Epoch, "old", old.Origin, "new", closing.New, "size", closing.Size, "kind", kind, "reason", reason, "by", actor)
	res.AggregateEpochPlan = AggregateEpochPlan{Database: db, Epoch: old.Epoch, Origin: old.Origin, NextEpoch: closing.Epoch, NextOrigin: closing.New, Witnessed: res.Witnessed,
		ClosingSize: int64(closing.Size), ClosingRoot: closing.Root[:], ClosingKnown: true} //nolint:gosec // below 2^62
	return res, nil
}

// epochKeys are the keys that a head of the log may be signed by: every key of the cluster that is not revoked (a key retired since signed
// the checkpoints that the witnesses hold), and the keys that sign now.
func epochKeys(pc ledgersign.PubContext) []ed25519.PublicKey {
	seen := map[string]bool{}
	var out []ed25519.PublicKey
	add := func(k ed25519.PublicKey) {
		if len(k) == ed25519.PublicKeySize && !seen[string(k)] {
			seen[string(k)] = true
			out = append(out, append(ed25519.PublicKey(nil), k...))
		}
	}
	for _, k := range pc.Set {
		if k.State != ledgerkeys.StateRevoked {
			add(k.Public)
		}
	}
	for _, s := range pc.Signers {
		add(s.Public())
	}
	return out
}

// signClosing signs the statement under the name of the old origin. The signature of Ed25519 is deterministic, so the same statement and
// the same keys give the same bytes: a resend is the statement that was sent.
func signClosing(ctx context.Context, signers []ledgerkeys.Signer, cl witness.Closing) ([]byte, error) {
	note, err := ledgerlog.SignNote(ctx, []byte(cl.Text()), cl.Old, signers...)
	if err != nil {
		return nil, fmt.Errorf("signing the closing statement: %w", err)
	}
	return note.Marshal()
}

type epochClosing struct {
	closing          witness.Closing
	note             []byte
	accepted, behind []string
	refusals         map[string]string
}

// closeAtWitnesses reads the heads, chooses one, signs the statement and has the witnesses that hold it record it. It changes nothing here.
// The error says how many accepted when there were too few.
func (c *Collector) closeAtWitnesses(ctx context.Context, pc ledgersign.PubContext, keys []ed25519.PublicKey, db string, old ledgerpub.LogRow, confirmHead string) (epochClosing, error) {
	var out epochClosing
	ew := c.cfg.EpochWitnesses
	if ew == nil {
		return out, ErrNoWitnesses
	}
	heads, k, err := ew.EpochHeads(ctx, old.Origin, keys)
	if err != nil {
		return out, err
	}
	if len(heads) == 0 {
		return out, ErrNoWitnesses
	}
	type hk struct {
		size int64
		root string
	}
	frozenAt, frozen := frozenHead(old.Detail)
	count := map[hk]int{}
	for _, h := range heads {
		if !h.usable(frozen) {
			continue
		}
		count[hk{h.Size, string(h.Root)}]++
	}
	var best hk
	bestN := 0
	if frozen {
		// a start froze the log at this head (N9): it is reused, whatever else the witnesses hold now
		size, root, ok := parseHead(frozenAt)
		if !ok {
			return out, fmt.Errorf("ledgerround: the frozen head %q of %s does not parse", frozenAt, old.Origin)
		}
		best = hk{size, string(root)}
		bestN = count[best]
		if bestN == 0 {
			return out, fmt.Errorf("%w (no witness holds the frozen head %s)", ErrHeadNotHeld, frozenAt)
		}
	} else {
		for x, n := range count {
			if n > bestN || (n == bestN && x.size > best.size) {
				best, bestN = x, n
			}
		}
	}
	if bestN == 0 {
		return out, ErrNoHead
	}
	headText := fmt.Sprintf("%d:%x", best.size, []byte(best.root))
	need := k
	if k < 1 {
		// no threshold, so no policy that makes one stale witness unable to carry the choice: all of them must agree, the operator must name
		// the head, and all of them must accept
		if len(count) != 1 || bestN != len(heads) {
			return out, fmt.Errorf("%w (%d of %d witnesses report a head, %d different heads)", ErrHeadNotAgreed, bestN, len(heads), len(count))
		}
		if confirmHead != headText {
			return out, fmt.Errorf("%w: the head is %s", ErrHeadNotConfirmed, headText)
		}
		need = len(heads)
	} else {
		if bestN < k {
			return out, fmt.Errorf("%w (the best is held by %d of %d witnesses, the policy needs %d)", ErrHeadNotHeld, bestN, len(heads), k)
		}
		if confirmHead != "" && confirmHead != headText {
			return out, fmt.Errorf("%w: the head the witnesses hold is %s", ErrHeadNotConfirmed, headText)
		}
	}
	cl := witness.Closing{Old: old.Origin, Size: uint64(best.size), Epoch: old.Epoch + 1} //nolint:gosec // a stored size
	copy(cl.Root[:], best.root)
	if cl.New, err = c.epochOrigin(pc.Prefix, pc.ClusterID, db, cl.Epoch); err != nil {
		return out, err
	}
	raw, err := signClosing(ctx, pc.Signers, cl)
	if err != nil {
		return out, err
	}
	out.closing, out.note, out.refusals = cl, raw, map[string]string{}
	// the dry run (N9): nothing is sent and nothing is frozen unless at least `need` of the witnesses that hold the head would record the
	// statement (one that has it already counts: a repeat)
	would := 0
	var willSend []string
	for _, h := range heads {
		if !h.usable(frozen) || h.Size != best.size || string(h.Root) != best.root {
			continue
		}
		if _, err := ew.EpochCheck(ctx, h.Witness, raw); err != nil {
			out.refusals[h.Witness] = err.Error()
			continue
		}
		would++
		willSend = append(willSend, h.Witness)
	}
	if would < need {
		return epochClosing{behind: behindOf(heads, best.size, best.root, frozen), refusals: out.refusals},
			fmt.Errorf("%w (%d of %d witnesses would record it, %d needed%s); nothing was sent and the log is not frozen", ErrCannotClose, would, len(heads), need, refusedNames(out.refusals))
	}
	// the freeze records whom the statement is about to be sent to (N15): the abandonment must know who may have recorded it
	sent := unionNames(frozenSent(old.Detail), willSend)
	if !frozen || len(sent) != len(frozenSent(old.Detail)) {
		if err := c.cfg.Store.SetState(ctx, pc.Term, old.ID, old.State, withFreeze(old.Detail, headText, sent)); err != nil {
			return out, err
		}
		if err := c.hook("after-freeze"); err != nil {
			return out, err
		}
	}
	for _, h := range heads {
		if !h.usable(frozen) || h.Size != best.size || string(h.Root) != best.root {
			out.behind = append(out.behind, h.Witness)
			if h.Err != "" {
				out.refusals[h.Witness] = h.Err
			} else if h.Stale && !frozen {
				out.refusals[h.Witness] = "the checkpoint it serves was cosigned more than the maximum age of a cosignature ago"
			}
			continue
		}
		if err := ew.EpochClose(ctx, h.Witness, raw); err != nil {
			out.behind = append(out.behind, h.Witness)
			out.refusals[h.Witness] = err.Error()
			continue
		}
		out.accepted = append(out.accepted, h.Witness)
	}
	if len(out.accepted) < need {
		// the texts of the refusals are ours (never the answer of the witness: the log of the daemon has it) and are in the result. The log
		// stays frozen at the head: a repeat of the start sends the same statement again, or the start is abandoned if no witness recorded it
		return epochClosing{accepted: out.accepted, behind: out.behind, refusals: out.refusals},
			fmt.Errorf("%w (%d accepted, %d needed%s); the log stays frozen at %s", ErrTooFewAccepted, len(out.accepted), need, refusedNames(out.refusals), headText)
	}
	return out, nil
}

func refusedNames(refusals map[string]string) string {
	names := make([]string, 0, len(refusals))
	for w := range refusals {
		names = append(names, w)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return "; refused or not reached: " + strings.Join(names, ", ")
}

// behindOf lists the witnesses that do not hold the head.
func behindOf(heads []EpochHead, size int64, root string, frozen bool) []string {
	var out []string
	for _, h := range heads {
		if !h.usable(frozen) || h.Size != size || string(h.Root) != root {
			out = append(out, h.Witness)
		}
	}
	return out
}

// resend sends the signed statement again to every enabled witness that holds the closing head (or whose head could not be read), and
// reports the witnesses that recorded it and those that are still behind. It changes nothing here.
func (c *Collector) resend(ctx context.Context, keys []ed25519.PublicKey, cl witness.Closing, note []byte) (resent, behind []string, refusals map[string]string) {
	ew := c.cfg.EpochWitnesses
	if ew == nil {
		return nil, nil, nil
	}
	refusals = map[string]string{}
	heads, _, err := ew.EpochHeads(ctx, cl.Old, keys)
	if err != nil {
		refusals["witnesses"] = err.Error()
		return nil, nil, refusals
	}
	for _, h := range heads {
		switch {
		case h.None:
			behind = append(behind, h.Witness)
			continue
		case h.Err == "" && (h.Size != int64(cl.Size) || string(h.Root) != string(cl.Root[:])): //nolint:gosec // below 2^62
			behind = append(behind, h.Witness)
			continue
		case h.Err != "":
			refusals[h.Witness] = h.Err // not readable: the statement goes anyway, the witness decides
		}
		if err := ew.EpochClose(ctx, h.Witness, note); err != nil {
			behind = append(behind, h.Witness)
			refusals[h.Witness] = err.Error()
			continue
		}
		delete(refusals, h.Witness)
		resent = append(resent, h.Witness)
	}
	return resent, behind, refusals
}
