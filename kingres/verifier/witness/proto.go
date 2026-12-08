// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package witness

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/checkpoint"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/merkle"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/tlog"
)

// MaxProofLines is the most consistency proof lines of a request (tlog-witness: at most 63).
const MaxProofLines = 63

// MaxRequestSize bounds the body of add-checkpoint: a note, 63 proof lines of 44 bytes, the old line and the blank line.
const MaxRequestSize = signednote.MaxNoteSize + MaxProofLines*45 + 64

// MaxAnswerSize bounds the body a client reads from a witness.
const MaxAnswerSize = signednote.MaxNoteSize

// Paths below a submission prefix and a monitoring prefix.
const (
	PathAddCheckpoint = "/add-checkpoint"
	// PathCloseLog is the project's call that records the closing statement of an epoch (epoch.go).
	PathCloseLog = "/kingres-close-log"
	// PathCloseLogCheck is the dry run of PathCloseLog: the same decision, nothing recorded (finding N9).
	PathCloseLogCheck = "/kingres-close-log-check"
	// ContentTypeSize is the media type of the answer of a 409 (tlog-witness).
	ContentTypeSize = "text/x.tlog.size"
)

// The answers of the dry run when the statement is acceptable (the body of a 200).
const (
	CheckWouldRecord     = "would-record"
	CheckAlreadyRecorded = "already-recorded"
)

// MonitorPath is the path below the monitoring prefix of the latest checkpoint of a log.
func MonitorPath(origin string) string { return "/" + OriginHash(origin) + "/checkpoint" }

// AddRequest is a parsed add-checkpoint request.
type AddRequest struct {
	OldSize uint64
	Proof   []merkle.Hash
	Note    *signednote.Note
	// Raw is the checkpoint note as sent (kept as evidence of a refused request).
	Raw []byte
}

// EncodeAddRequest writes the body of an add-checkpoint request.
func EncodeAddRequest(oldSize uint64, proof []merkle.Hash, note []byte) ([]byte, error) {
	if len(proof) > MaxProofLines {
		return nil, fmt.Errorf("the proof has %d hashes, expected at most %d", len(proof), MaxProofLines)
	}
	var b bytes.Buffer
	b.WriteString("old " + strconv.FormatUint(oldSize, 10) + "\n")
	for _, h := range proof {
		b.WriteString(base64.StdEncoding.EncodeToString(h[:]) + "\n")
	}
	b.WriteByte('\n')
	b.Write(note)
	if b.Len() > MaxRequestSize {
		return nil, fmt.Errorf("the request has %d bytes, expected at most %d", b.Len(), MaxRequestSize)
	}
	return b.Bytes(), nil
}

// ParseAddRequest parses the body of an add-checkpoint request: the old size line, the proof lines, the empty line and a signed
// checkpoint note. Every defect is an error that the witness answers with 400.
func ParseAddRequest(body []byte) (*AddRequest, error) {
	if len(body) > MaxRequestSize {
		return nil, fmt.Errorf("the request has %d bytes, expected at most %d", len(body), MaxRequestSize)
	}
	rest := body
	line := func() (string, bool) {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			return "", false
		}
		l := string(rest[:i])
		rest = rest[i+1:]
		return l, true
	}
	first, ok := line()
	sz, found := strings.CutPrefix(first, "old ")
	if !ok || !found {
		return nil, errors.New("the first line is not \"old <size>\"")
	}
	old, err := canonicalUint(sz, tlog.MaxTreeSize)
	if err != nil {
		return nil, fmt.Errorf("old size: %w", err)
	}
	req := &AddRequest{OldSize: old}
	for {
		l, ok := line()
		if !ok {
			return nil, errors.New("the request has no empty line before the checkpoint")
		}
		if l == "" {
			break
		}
		if len(req.Proof) == MaxProofLines {
			return nil, fmt.Errorf("the proof has more than %d lines", MaxProofLines)
		}
		raw, err := signednote.DecodeBase64(l)
		if err != nil || len(raw) != 32 {
			return nil, errors.New("a proof line is not 32 bytes of canonical base64")
		}
		var h merkle.Hash
		copy(h[:], raw)
		req.Proof = append(req.Proof, h)
	}
	n, err := signednote.Parse(rest)
	if err != nil {
		return nil, fmt.Errorf("the checkpoint: %w", err)
	}
	req.Note, req.Raw = n, append([]byte(nil), rest...)
	return req, nil
}

// Origin is the first line of the checkpoint text of the request, the origin the witness looks the log up by. It is untrusted until a
// signature of a key for that origin verified.
func (r *AddRequest) Origin() string {
	first, _, _ := strings.Cut(string(r.Note.Text), "\n")
	return first
}

// EncodeSize is the body of a 409 answer.
func EncodeSize(size uint64) []byte { return []byte(strconv.FormatUint(size, 10) + "\n") }

// ParseSize reads the body of a 409 answer.
func ParseSize(body []byte) (uint64, error) {
	s, ok := strings.CutSuffix(string(body), "\n")
	if !ok {
		return 0, errors.New("the size does not end with a newline")
	}
	return canonicalUint(s, tlog.MaxTreeSize)
}

// ParseCheckpointNote verifies the log signature of a note against keys and returns the checkpoint, for a client that checks the
// answer of the monitoring call.
func ParseCheckpointNote(note []byte, keys []signednote.Key, origin string) (*checkpoint.Checkpoint, *signednote.Note, error) {
	cp, _, _, n, err := checkpoint.VerifyHeld(note, keys, origin)
	return cp, n, err
}
