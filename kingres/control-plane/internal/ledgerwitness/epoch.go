// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerlog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// The witnesses' part of a new epoch of the aggregate log (internal/ledgerround/aggepoch.go; review finding M4). The collector decides and
// signs; this reads what each witness holds and sends it the closing statement. Both are the implementation of ledgerround.EpochWitnesses.

var _ ledgerround.EpochWitnesses = (*Service)(nil)

func (s *Service) clientFor(r Row) (*witness.Client, witness.Cosigner, error) {
	cs, err := cosigner(r)
	if err != nil {
		return nil, cs, err
	}
	doer, err := s.doerFor(r)
	if err != nil {
		return nil, cs, err
	}
	cl := &witness.Client{Submission: r.SubmissionURL, HTTP: doer}
	if r.MonitorURL != nil {
		cl.Monitoring = *r.MonitorURL
	}
	return cl, cs, nil
}

// EpochHeads asks every enabled witness for the checkpoint it holds of the origin. What a witness answers is data until it verifies: the
// signature of the log under keys, and the cosignature of the witness over the same text under its own key.
func (s *Service) EpochHeads(ctx context.Context, origin string, keys []ed25519.PublicKey) ([]ledgerround.EpochHead, int, error) {
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil {
		return nil, 0, err
	}
	set, err := s.cfg.Store.Settings(ctx)
	if err != nil {
		return nil, 0, err
	}
	lg := &witness.Log{Origin: origin, Keys: keys}
	var out []ledgerround.EpochHead
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		h := ledgerround.EpochHead{Witness: r.Name}
		cl, cs, err := s.clientFor(r)
		if err != nil {
			h.Err = "the witness cannot be asked: " + err.Error()
			out = append(out, h)
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		note, err := cl.Latest(callCtx, origin)
		cancel()
		switch {
		case errors.Is(err, witness.ErrNeverCosigned):
			h.None = true
		case err != nil:
			h.Err = "the witness did not answer: " + s.answerText(r, err)
		default:
			var at int64
			h.Size, h.Root, at, h.Err = headOf(lg, cs, note)
			// a head that no witness cosigned recently says nothing about what the witness holds now: it does not count (finding N4); after a
			// restore nothing refreshes it, so the epoch is started within the maximum age of the last cosignature, or the maximum age is raised
			if age := time.Duration(set.MaxAgeSeconds) * time.Second; h.Err == "" && age > 0 && s.now().Sub(time.Unix(at, 0)) > age {
				h.Stale = true // it does not count when a head is chosen; it does for a start that froze the log at it (finding N14)
			}
		}
		out = append(out, h)
	}
	return out, set.Threshold, nil
}

// headOf verifies a note served by a witness and returns the size and root it holds.
func headOf(lg *witness.Log, cs witness.Cosigner, note []byte) (int64, []byte, int64, string) {
	if err := witness.VerifyLogNote(lg, note); err != nil {
		return 0, nil, 0, "the checkpoint the witness serves is not signed by a key of the log"
	}
	valid, _, err := witness.VerifyNote(note, []witness.Cosigner{cs})
	if err != nil || len(valid) != 1 {
		return 0, nil, 0, "the checkpoint the witness serves carries no cosignature of the witness that verifies"
	}
	text, err := witness.NoteText(note)
	if err != nil {
		return 0, nil, 0, "the checkpoint the witness serves does not parse"
	}
	cp, err := ledgerlog.ParseCheckpoint(text)
	if err != nil || cp.Origin != lg.Origin {
		return 0, nil, 0, "the checkpoint the witness serves is of another log"
	}
	return int64(cp.Size), append([]byte(nil), cp.Root[:]...), valid[0].Time, "" //nolint:gosec // below 2^62
}

// answerText says what a refusal means without repeating the text the answer carried (it is the witness's, or of whatever answers at the
// address); the text goes to the log of the daemon.
func (s *Service) answerText(r Row, err error) string {
	var ref *witness.Refused
	if errors.As(err, &ref) {
		s.log.Info("the answer of a witness", "witness", r.Name, "status", ref.Status, "text", ref.Text)
		return fmt.Sprintf("it answered %d", ref.Status)
	}
	return clip(err.Error(), 200)
}

// EpochClose sends the closing statement to one witness.
func (s *Service) EpochClose(ctx context.Context, name string, statement []byte) error {
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Name != name || !r.Enabled {
			continue
		}
		cl, _, err := s.clientFor(r)
		if err != nil {
			return fmt.Errorf("the witness %s cannot be asked: %w", name, err)
		}
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		defer cancel()
		err = cl.CloseLog(callCtx, statement)
		if err == nil {
			return nil
		}
		return s.closeError(name, err)
	}
	return fmt.Errorf("no enabled witness is named %s", name)
}

// closeError turns what a witness answered to a closing statement (or to its dry run) into the error the operator reads. A refusal is a
// plain error; an answer that was not got (transport, a failure of the witness) is ledgerround.ErrWitnessUnknown, so that a caller that must
// know whether the witness recorded the statement can tell "no" from "not known".
func (s *Service) closeError(name string, err error) error {
	var ref *witness.Refused
	if errors.As(err, &ref) {
		s.log.Info("a witness refused a closing statement", "witness", name, "status", ref.Status, "text", ref.Text)
		switch ref.Status {
		case http.StatusForbidden:
			return fmt.Errorf("%w: the witness %s does not accept the new origin as a successor of this log: declare it under successors of the log in its configuration, and check that epochs are on for the log", ledgerround.ErrWitnessNotDeclared, name)
		case http.StatusNotFound:
			return fmt.Errorf("%w: the witness %s does not follow this log (or it is too old to know the dry run of the closing statement)", ledgerround.ErrWitnessNoLog, name)
		case http.StatusUnprocessableEntity:
			return fmt.Errorf("the witness %s refused the statement: it holds another head of the log, or it already closed the log with another successor", name)
		}
		return fmt.Errorf("%w: the witness %s answered %d", ledgerround.ErrWitnessUnknown, name, ref.Status)
	}
	return fmt.Errorf("%w: the witness %s did not answer: %s", ledgerround.ErrWitnessUnknown, name, clip(err.Error(), 200))
}

// EpochCheck is the dry run of EpochClose (the witness records nothing): recorded is true when the witness has this statement already.
func (s *Service) EpochCheck(ctx context.Context, name string, statement []byte) (bool, error) {
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if r.Name != name || !r.Enabled {
			continue
		}
		cl, _, err := s.clientFor(r)
		if err != nil {
			return false, fmt.Errorf("%w: the witness %s cannot be asked: %v", ledgerround.ErrWitnessUnknown, name, err)
		}
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		recorded, err := cl.CheckCloseLog(callCtx, statement)
		cancel()
		if err != nil {
			return false, s.closeError(name, err)
		}
		return recorded, nil
	}
	return false, fmt.Errorf("no enabled witness is named %s", name)
}
