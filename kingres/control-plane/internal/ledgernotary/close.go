// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scheduler"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// The epoch of an aggregate log at the notary (design phase8-multinode-ledger.md 26, choice I-9). After an accepted restore the publisher closes the old
// aggregate log with a closing statement it signed (ledgerround, startLedgerAggregateEpoch) and keeps that statement in the row of the closed log. The
// notary records the closing with a `close` transaction that carries the same statement: it accepts it only when the registered head of the old log is exactly
// the head the statement names, and it then creates the successor itself, from the successor the members declared in the configuration of the old log (a
// successor registered beforehand is refused). So the submitter has two things to do for a closed log: bring the registered head to the closing head (a
// submission as for any log, from the checkpoint at that size), then send the statement. Nothing of this decides anything: the registry judges both.

type closeTx struct {
	V    int    `json:"v"`
	Kind string `json:"kind"`
	Note string `json:"note,omitempty"`
}

// CloseTx builds the transaction that records the closing of a log with the signed closing statement note, in the spelling the notary accepts (a test pins
// the bytes).
func CloseTx(note []byte) []byte {
	b, _ := json.Marshal(closeTx{V: 1, Kind: "close", Note: base64.StdEncoding.EncodeToString(note)}) //nolint:errchkjson // fixed types
	return b
}

// closeLogs sends what the notary still lacks of the aggregate logs that an epoch start closed. It returns the ids of the logs that still show in the status
// (a closing that is under way or refused; a log the notary has closed, or never knew, shows nothing) and whether a closing was recorded in this pass.
func (s *Service) closeLogs(ctx context.Context, cl *Client, reg map[string]RegisteredLog) ([]int64, bool, error) {
	logs, err := s.cfg.Pub.Logs(ctx)
	if err != nil {
		return nil, false, err
	}
	var kept []int64
	var outErr error
	closed := false
	for _, l := range logs {
		if l.Kind != ledgerpub.KindAggregate || l.State != ledgerpub.StateClosed {
			continue
		}
		note, ok := ledgerpub.ClosingNote(l.Detail)
		if !ok {
			continue // closed by an older version: there is no statement to send
		}
		keep, done, err := s.closeOne(ctx, cl, l, note, reg)
		if keep {
			kept = append(kept, l.ID)
		}
		closed = closed || done
		if err != nil {
			if errors.Is(err, scheduler.ErrDeposed) || ctx.Err() != nil {
				return kept, closed, err
			}
			outErr = err
		}
	}
	return kept, closed, outErr
}

// closeOne brings one closed log to the notary. keep says that the log shows in the status; done says that the notary recorded the closing now.
func (s *Service) closeOne(ctx context.Context, cl *Client, l ledgerpub.LogRow, note []byte, reg map[string]RegisteredLog) (keep, done bool, err error) {
	text, err := witness.NoteText(note)
	if err != nil {
		s.log.Warn("the closing statement of a closed aggregate log is not a note", "origin", l.Origin, "error", err.Error())
		return false, false, nil
	}
	c, err := witness.ParseClosing(text)
	if err != nil || c.Old != l.Origin {
		s.log.Warn("the closing statement of a closed aggregate log does not close it", "origin", l.Origin)
		return false, false, nil
	}
	r, ok := reg[l.Origin]
	if !ok {
		s.dropState(l.ID) // never registered: nothing to close
		return false, false, nil
	}
	if r.Closed {
		// The notary closed it. Done only when what it recorded is what this cluster's closing statement says: the head and the successor. Anything else is
		// a closing that is not this cluster's epoch change, and it is shown and alerted instead of forgotten (review of p8-int, M2c).
		if r.Successor == c.New && r.ClosedSize == c.Size && r.ClosedRoot == base64.StdEncoding.EncodeToString(c.Root[:]) {
			s.dropState(l.ID)
			return false, false, nil
		}
		st := s.state(logWork{log: l})
		st.RegisteredSize = int64(r.Size) //nolint:gosec // bounded by the notary's tree size
		s.setPhase(st, PhaseDiverged, fmt.Sprintf("the notary closed this log with the successor %q at size %d, and this cluster's closing statement names the successor %q at size %d (the notary may not report what it recorded: both must be known and equal)",
			r.Successor, r.ClosedSize, c.New, c.Size))
		return true, false, nil
	}
	cp, err := s.cfg.Pub.Checkpoint(ctx, l.ID, int64(c.Size)) //nolint:gosec // a size of a stored statement
	if errors.Is(err, ledgerpub.ErrNotFound) {
		st := s.state(logWork{log: l})
		s.setPhase(st, PhaseBehind, fmt.Sprintf("this cluster holds no checkpoint of the closed log at the size %d of its closing statement, so the notary's head cannot be brought there", c.Size))
		return true, false, nil
	}
	if err != nil {
		return false, false, err
	}
	w := logWork{log: l, cp: cp}
	st := s.state(w)
	st.RegisteredSize = int64(r.Size) //nolint:gosec // bounded by the notary's tree size
	root := base64.StdEncoding.EncodeToString(c.Root[:])
	switch {
	case r.Equivocating:
		s.setPhase(st, PhaseEquivocating, "the notary recorded two checkpoints of one size signed with the key of this log and froze it")
		return true, false, nil
	case r.Size > c.Size:
		s.setPhase(st, PhaseAhead, fmt.Sprintf("the notary holds a larger tree (%d) than the head (%d) this log was closed at: its closing cannot be recorded", r.Size, c.Size))
		return true, false, nil
	case r.Size == c.Size && r.Root != root:
		s.setPhase(st, PhaseDiverged, fmt.Sprintf("the notary holds another root for size %d than the closing statement of this log: its closing cannot be recorded", c.Size))
		return true, false, nil
	}
	s.setPhase(st, PhaseBehind, st.LastError)
	if !s.due(l.ID) {
		return true, false, nil
	}
	if r.Size < c.Size {
		res, err := s.submitCheckpoint(ctx, cl, w, r.Size)
		if err != nil {
			s.failed(l.ID)
			s.setPhase(st, PhaseBehind, err.Error())
			return true, false, err
		}
		if !res.OK() {
			s.failed(l.ID)
			s.setPhase(st, PhaseBehind, fmt.Sprintf("the notary refused the closing head (code %d): %s", res.Code, res.Log))
			return true, false, nil
		}
		st.RegisteredSize = int64(c.Size) //nolint:gosec // as above
	}
	cctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	res, err := cl.Submit(cctx, CloseTx(note))
	if err != nil {
		s.failed(l.ID)
		s.setPhase(st, PhaseBehind, err.Error())
		return true, false, err
	}
	if !res.OK() {
		s.failed(l.ID)
		s.setPhase(st, PhaseBehind, fmt.Sprintf("the notary refused the closing statement (code %d): %s", res.Code, res.Log)+hintDeclared(res.Code, c.New))
		return true, false, nil
	}
	s.succeeded(l.ID)
	s.dropState(l.ID)
	s.log.Info("the notary recorded the closing of an aggregate log", "origin", l.Origin, "successor", c.New, "size", c.Size)
	return false, true, nil
}

// dropState forgets the status of a log (the pass that lists the logs builds it from the ids it keeps).
func (s *Service) dropState(id int64) {
	s.mu.Lock()
	delete(s.logs, id)
	s.mu.Unlock()
}

// hintDeclared is what the operator can do about a refusal of the closing statement because the successor is not declared (403 of the witness rules).
func hintDeclared(code int, successor string) string {
	if code != 403 {
		return ""
	}
	return ". The successor " + successor + " must have been declared when the members registered this log; a log registered without it cannot be closed at the notary (the registry does not change a registered configuration), and its successor must then be registered by the members as a new log."
}
