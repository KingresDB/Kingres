// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package witness

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/checkpoint"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/merkle"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// Log is the configuration of one log a witness follows: its origin and the keys that sign its checkpoints (under the name of the
// origin, as phase 7 names them). Epochs says whether the witness accepts a closing statement for this log.
type Log struct {
	Origin string
	Keys   []ed25519.PublicKey
	Epochs bool
	// Successors are the origins the operator of the witness declared as allowed successors of this log (an epoch change may name one of them
	// and no other). None of them may be a configured log: a closing statement of one log must not decide the first checkpoint of another.
	Successors []string
}

// SignedKeys are the signed-note keys of the log.
func (l *Log) SignedKeys() ([]signednote.Key, error) {
	var out []signednote.Key
	for _, k := range l.Keys {
		sk, err := signednote.NewKey(l.Origin, k)
		if err != nil {
			return nil, err
		}
		out = append(out, sk)
	}
	return out, nil
}

// Closed records that a log was closed by an epoch change.
type Closed struct {
	Successor string `json:"successor"`
	Size      uint64 `json:"size"`
	Root      string `json:"root"` // base64
	At        int64  `json:"at"`
}

// Predecessor is what the successor of a closed log must name in its first checkpoint.
type Predecessor struct {
	Origin string `json:"origin"`
	Size   uint64 `json:"size"`
	Root   string `json:"root"`
	// Satisfied is set once a checkpoint of the successor that names the statement was cosigned.
	Satisfied bool `json:"satisfied"`
}

// State is what a witness keeps for one log: the latest checkpoint it cosigned, durable before it answers.
type State struct {
	Origin     string `json:"origin"`
	Size       uint64 `json:"size"`
	Root       string `json:"root"` // base64
	CosignedAt int64  `json:"cosignedAt"`
	// Note is the latest cosigned checkpoint with the lines of the log and of this witness, served by the monitoring call.
	Note        string       `json:"note,omitempty"`
	Epoch       int          `json:"epoch"`
	Closed      *Closed      `json:"closed,omitempty"`
	Predecessor *Predecessor `json:"predecessor,omitempty"`
	// Keys are the log keys inherited through a closing statement (base64), for a log that is not in the configuration.
	Keys []string `json:"keys,omitempty"`
	// Successors are what this log may still name as successor (inherited from the log it succeeds, without the origin that was used).
	Successors []string `json:"successors,omitempty"`
}

// RootHash is the stored root.
func (s *State) RootHash() merkle.Hash {
	var h merkle.Hash
	if s == nil || s.Size == 0 && s.Root == "" {
		return merkle.EmptyRoot()
	}
	b, _ := base64.StdEncoding.DecodeString(s.Root)
	copy(h[:], b)
	return h
}

func b64(h merkle.Hash) string { return base64.StdEncoding.EncodeToString(h[:]) }

// Decision is the answer to a request and what must be made durable before it is sent.
type Decision struct {
	Status      int
	Body        []byte
	ContentType string
	// Reason is a sentence for the log of the witness and for the person who reads it; it is never the secret of anything.
	Reason string
	// Cosign: the witness must sign Text at the time of Next.CosignedAt, add the line to Next.Note, persist Next (and Also), and only
	// then answer 200 with the line.
	Cosign bool
	Text   []byte
	Next   *State
	// Reuse: the request repeats the head the witness cosigned a moment ago (the same text); the answer is the stored cosignature and nothing
	// is written.
	Reuse bool
	// Also is a second state to persist in the same step (the successor created by a closing statement).
	Also *State
	// Evidence: the request was refused although its signature was valid; keep it (tlog-witness: "MAY log"), it can prove that the
	// log misbehaved. Kind is "fork", "rollback" or "closed-log" and the raw note is the request's.
	Evidence string
}

func refuse(status int, format string, a ...any) Decision {
	return Decision{Status: status, Reason: fmt.Sprintf(format, a...)}
}

// AddCheckpoint decides an add-checkpoint request for the log lg (nil: the origin is unknown) whose stored state is st (nil: never
// cosigned). It changes nothing: the caller holds the lock of the log, persists Next when Cosign is set and answers. Order of the
// checks as in tlog-witness: unknown origin, signature, old size against checkpoint size, old size against the stored one, size
// zero, the proof, equal sizes.
func AddCheckpoint(lg *Log, st *State, req *AddRequest, now time.Time) Decision {
	if lg == nil {
		return refuse(http.StatusNotFound, "the origin %q is not followed by this witness", req.Origin())
	}
	keys, err := lg.SignedKeys()
	if err != nil {
		return refuse(http.StatusInternalServerError, "the keys of the log are not usable: %v", err)
	}
	if _, err := signednote.Verify(req.Note, keys); err != nil {
		return refuse(http.StatusForbidden, "no valid signature of a key for the origin: %v", err)
	}
	cp, err := checkpoint.Parse(req.Note.Text)
	if err != nil {
		if size, _, ok := cutLine(req.Note.Text, 1); ok && size == "0" {
			return refuse(http.StatusUnprocessableEntity, "a checkpoint of size 0 must have the root of the empty tree: %v", err)
		}
		return refuse(http.StatusBadRequest, "the checkpoint is malformed: %v", err)
	}
	if cp.Origin != lg.Origin {
		return refuse(http.StatusBadRequest, "the checkpoint origin is %q, expected %q", cp.Origin, lg.Origin)
	}
	info, err := ParseExtensions(cp.Extensions)
	if err != nil {
		return refuse(http.StatusBadRequest, "the extension lines are not valid: %v", err)
	}
	var stored uint64
	storedRoot := merkle.EmptyRoot()
	if st != nil {
		stored, storedRoot = st.Size, st.RootHash()
	}
	if req.OldSize > cp.Size {
		// No evidence is kept for this: an old checkpoint of the log is public (anyone can replay it with an old size), so a request like
		// this proves nothing about the log. Only a different root at a size the witness holds, or at a consistent extension, needs the
		// holder of the log key to have signed two histories.
		return refuse(http.StatusBadRequest, "the old size %d is larger than the checkpoint size %d", req.OldSize, cp.Size)
	}
	if req.OldSize != stored {
		return Decision{Status: http.StatusConflict, Body: EncodeSize(stored), ContentType: ContentTypeSize, Reason: fmt.Sprintf("the old size is %d, the witness holds %d", req.OldSize, stored)}
	}
	if req.OldSize == 0 && len(req.Proof) != 0 {
		return refuse(http.StatusUnprocessableEntity, "a request from the empty tree carries a proof")
	}
	if err := merkle.VerifyConsistency(req.OldSize, cp.Size, storedRoot, cp.Root, req.Proof); err != nil {
		d := refuse(http.StatusUnprocessableEntity, "the checkpoint is not an extension of the one the witness holds: %v", err)
		d.Evidence = "fork"
		return d
	}
	if st != nil && st.Closed != nil && cp.Size != st.Size {
		d := refuse(http.StatusUnprocessableEntity, "the log was closed by an epoch change (successor %q) at size %d and does not grow", st.Closed.Successor, st.Closed.Size)
		d.Evidence = "closed-log"
		return d
	}
	epoch := 1
	if st != nil && st.Epoch > 0 {
		epoch = st.Epoch
	}
	// the time of a cosignature never goes back, so a clock that was stepped back does not give a log an older time than it had (L7)
	at := now.Unix()
	if st != nil && st.CosignedAt > at {
		at = st.CosignedAt
	}
	next := &State{Origin: lg.Origin, Size: cp.Size, Root: b64(cp.Root), CosignedAt: at, Epoch: epoch}
	if st != nil {
		next.Closed, next.Predecessor, next.Keys = st.Closed, st.Predecessor, st.Keys
	}
	if p := next.Predecessor; p != nil && !p.Satisfied {
		// the first checkpoint of an epoch names the closing statement
		want := Closing{Old: p.Origin, Size: p.Size}
		rb, _ := base64.StdEncoding.DecodeString(p.Root)
		copy(want.Root[:], rb)
		if info.Closes == nil || *info.Closes != want || info.Epoch != epoch {
			return refuse(http.StatusUnprocessableEntity, "the first checkpoint of epoch %d must carry the lines \"epoch %d\" and \"closes %s %d <root>\" of the closing statement", epoch, epoch, p.Origin, p.Size)
		}
		pc := *p
		pc.Satisfied = true
		next.Predecessor = &pc
	}
	// The lines epoch and closes are the log's claim about its own history and the verifier shows them as such; a witness cosigns them
	// only where it recorded the closing statement that they repeat: in the checkpoints of a recorded successor, unchanged. Any other
	// log, and any later change of the epoch line, is refused, so a log cannot label an unrelated restart as a witnessed handover.
	if p := next.Predecessor; p != nil {
		want := Closing{Old: p.Origin, Size: p.Size}
		rb, _ := base64.StdEncoding.DecodeString(p.Root)
		copy(want.Root[:], rb)
		if info.Epoch != epoch || (info.Closes != nil && *info.Closes != want) {
			return refuse(http.StatusUnprocessableEntity, "the epoch lines of this log must stay \"epoch %d\" and the recorded closing statement", epoch)
		}
	} else if info.Epoch > 1 || info.Closes != nil {
		return refuse(http.StatusUnprocessableEntity, "the checkpoint carries epoch or closes lines and this witness recorded no closing statement for %q", lg.Origin)
	}
	if st != nil && st.Note != "" && cp.Size == st.Size && cp.Root == st.RootHash() && strings.HasPrefix(st.Note, string(req.Note.Text)+"\n") && now.Unix()-st.CosignedAt < int64(RefreshInterval/time.Second) {
		return Decision{Status: http.StatusOK, Reuse: true}
	}
	return Decision{Status: http.StatusOK, Cosign: true, Text: req.Note.Text, Next: next}
}

func cutLine(text []byte, n int) (string, bool, bool) {
	lines := 0
	start := 0
	for i, c := range text {
		if c == '\n' {
			if lines == n {
				return string(text[start:i]), true, true
			}
			lines++
			start = i + 1
		}
	}
	return "", false, false
}

// CloseLog decides a closing statement (note) for the log lg (nil: unknown) with stored state st, the state of the origin the
// statement names as successor (succ, nil when the witness has none). It records "closed, successor = X" and creates the successor
// state; any other successor of the same origin is refused (finding N8).
func CloseLog(lg *Log, st *State, succ *State, note []byte, now time.Time) Decision {
	n, err := signednote.Parse(note)
	if err != nil {
		return refuse(http.StatusBadRequest, "the closing statement is not a signed note: %v", err)
	}
	// the statement is signed under the name of the old origin, which is its second line
	first, _, _ := cutLine(n.Text, 1)
	if lg == nil || first != lg.Origin {
		return refuse(http.StatusNotFound, "the origin of the statement is not followed by this witness")
	}
	if !lg.Epochs {
		return refuse(http.StatusForbidden, "this witness does not accept an epoch change for %q (the log is configured without epochs)", lg.Origin)
	}
	keys, err := lg.SignedKeys()
	if err != nil {
		return refuse(http.StatusInternalServerError, "the keys of the log are not usable: %v", err)
	}
	if _, err := signednote.Verify(n, keys); err != nil {
		return refuse(http.StatusForbidden, "no valid signature of a key for the old origin: %v", err)
	}
	c, err := ParseClosing(n.Text)
	if err != nil {
		return refuse(http.StatusBadRequest, "the closing statement is malformed: %v", err)
	}
	if c.Old != lg.Origin {
		return refuse(http.StatusBadRequest, "the statement closes %q, not %q", c.Old, lg.Origin)
	}
	if st == nil || st.Size == 0 && st.CosignedAt == 0 {
		return refuse(http.StatusUnprocessableEntity, "the witness has cosigned nothing for %q, so there is no head for the statement to name", lg.Origin)
	}
	if c.Size != st.Size || c.Root != st.RootHash() {
		return Decision{Status: http.StatusUnprocessableEntity, Reason: fmt.Sprintf("the statement names size %d and a root that are not the head this witness cosigned (size %d)", c.Size, st.Size), Evidence: "closing-mismatch"}
	}
	if st.Closed != nil {
		if st.Closed.Successor == c.New && st.Closed.Size == c.Size {
			return Decision{Status: http.StatusOK, Reason: "the log is already closed with this successor"}
		}
		return Decision{Status: http.StatusUnprocessableEntity, Reason: fmt.Sprintf("the log is closed with the successor %q; no other successor is accepted", st.Closed.Successor), Evidence: "second-successor"}
	}
	epoch := 1
	if st.Epoch > 0 {
		epoch = st.Epoch
	}
	if c.Epoch != epoch+1 {
		return refuse(http.StatusUnprocessableEntity, "the new epoch is %d, expected %d", c.Epoch, epoch+1)
	}
	if succ != nil {
		return refuse(http.StatusUnprocessableEntity, "the witness already follows %q", c.New)
	}
	// The successor must be one the operator of the witness declared for this log: a closing statement can never decide the fate of
	// another log (a configured log is not a declared successor), nor make the witness follow an origin nobody expected.
	declared := false
	for _, s := range lg.Successors {
		if s == c.New {
			declared = true
		}
	}
	if !declared {
		return refuse(http.StatusForbidden, "%q is not a successor that this witness was configured to accept for %q", c.New, lg.Origin)
	}
	if !ValidName(c.New) {
		return refuse(http.StatusBadRequest, "the successor origin is not valid")
	}
	closed := *st
	closed.Closed = &Closed{Successor: c.New, Size: c.Size, Root: b64(c.Root), At: now.Unix()}
	keysB64 := make([]string, 0, len(lg.Keys))
	for _, k := range lg.Keys {
		keysB64 = append(keysB64, base64.StdEncoding.EncodeToString(k))
	}
	var rest []string
	for _, s := range lg.Successors {
		if s != c.New {
			rest = append(rest, s)
		}
	}
	child := &State{Origin: c.New, Epoch: c.Epoch, Keys: keysB64, Successors: rest, Predecessor: &Predecessor{Origin: c.Old, Size: c.Size, Root: b64(c.Root)}}
	return Decision{Status: http.StatusOK, Next: &closed, Also: child, Reason: fmt.Sprintf("closed %q at size %d; successor %q", c.Old, c.Size, c.New)}
}

// LogOf rebuilds the configuration of a log that exists only through a closing statement (its keys came with the statement).
func LogOf(st *State) (*Log, error) {
	if st == nil || len(st.Keys) == 0 {
		return nil, errors.New("the state has no inherited keys")
	}
	lg := &Log{Origin: st.Origin, Epochs: true, Successors: st.Successors}
	for _, k := range st.Keys {
		b, err := base64.StdEncoding.DecodeString(k)
		if err != nil || len(b) != ed25519.PublicKeySize {
			return nil, errors.New("an inherited key is not valid")
		}
		lg.Keys = append(lg.Keys, b)
	}
	return lg, nil
}

// RefreshInterval is how long the stored cosignature of an unchanged head is answered again as it is: a request that repeats the head
// (the same text) inside it moves nothing and writes nothing (finding N7). After it the witness cosigns again with a new time, which is
// how a log that does not grow keeps a recent cosignature.
const RefreshInterval = 5 * time.Minute
