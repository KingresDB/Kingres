// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package witness

import (
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// The functions of this file take a note as bytes, so that a program outside this module (kingres-witness, kingresd) can use the
// policy without naming the internal type of a parsed note.

// EvaluateNote parses the note and judges its cosignatures as Evaluate does. The log's own signature is not checked here: the caller
// has verified the checkpoint against the log key (or does not care, as a monitor that only counts cosignatures).
func (p Policy) EvaluateNote(note []byte, ref time.Time, checkAge bool) (Outcome, error) {
	n, err := signednote.Parse(note)
	if err != nil {
		return Outcome{}, err
	}
	return p.Evaluate(n, ref, checkAge), nil
}

// VerifyNote parses the note and checks its cosignature lines against the cosigners as Verify does.
func VerifyNote(note []byte, cosigners []Cosigner) (valid []Valid, wrong []string, err error) {
	n, err := signednote.Parse(note)
	if err != nil {
		return nil, nil, err
	}
	valid, wrong = Verify(n, cosigners)
	return valid, wrong, nil
}

// NoteText returns the text of a note (the checkpoint) after parsing it; it does not verify any signature.
func NoteText(note []byte) ([]byte, error) {
	n, err := signednote.Parse(note)
	if err != nil {
		return nil, err
	}
	return n.Text, nil
}

// VerifyLogNote parses a signed note and verifies it against the keys of the log, as AddCheckpoint does, and nothing else: a cheap check
// a service can make before it spends a limit or a lock on a request.
func VerifyLogNote(lg *Log, note []byte) error {
	n, err := signednote.Parse(note)
	if err != nil {
		return err
	}
	keys, err := lg.SignedKeys()
	if err != nil {
		return err
	}
	_, err = signednote.Verify(n, keys)
	return err
}
