// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package witness

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/merkle"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/tlog"
)

// Epochs (design 5.1, "Epochs", findings H7 and N8).
//
// A log that was restored to an older state cannot go on under its origin: a witness refuses it, which is the detection. The operator
// starts a new epoch, a new origin, and a witness accepts the new origin only with a closing statement of the old log:
//
//  1. The closing statement is a signed note, signed by the key of the old log under the name of the old origin, whose text is
//
//     kingres-epoch-closed/v1
//     <old origin>
//     <size of the old log>
//     <base64 root of the old log>
//     <new origin>
//     <number of the new epoch, from 2>
//
//     and it must name exactly the size and the root of the largest checkpoint the witness cosigned for the old origin (the tail
//     above it, which the restore lost, is thereby declared). The witness records "closed, successor = <new origin>" and refuses
//     every other successor for that origin, and any further growth of the old log.
//  2. The first checkpoint of the new log that the witness cosigns must carry the extension lines
//
//     epoch <number>
//     closes <old origin> <size> <base64 root>
//
//     that repeat the statement. The log's own signature covers them.
//
// This makes an epoch change visible and countable and a second successor impossible at a witness that holds the old head; it does not
// prevent an operator from starting a new epoch and losing history.

// ClosingMagic is the first line of a closing statement.
const ClosingMagic = "kingres-epoch-closed/v1"

// Closing is a parsed closing statement.
type Closing struct {
	Old   string
	Size  uint64
	Root  merkle.Hash
	New   string
	Epoch int
}

// MaxEpoch bounds the epoch number (it is counted in a text line and shown to people).
const MaxEpoch = 1 << 20

// Text is the text of the statement.
func (c Closing) Text() string {
	return ClosingMagic + "\n" + c.Old + "\n" + strconv.FormatUint(c.Size, 10) + "\n" + base64.StdEncoding.EncodeToString(c.Root[:]) + "\n" + c.New + "\n" + strconv.Itoa(c.Epoch) + "\n"
}

// Extensions are the two extension lines the first checkpoint of the new log carries.
func (c Closing) Extensions() []string {
	return []string{"epoch " + strconv.Itoa(c.Epoch), "closes " + c.Old + " " + strconv.FormatUint(c.Size, 10) + " " + base64.StdEncoding.EncodeToString(c.Root[:])}
}

// ParseClosing parses the text of a closing statement (after its signature was verified).
func ParseClosing(text []byte) (Closing, error) {
	body, ok := strings.CutSuffix(string(text), "\n")
	if !ok {
		return Closing{}, errors.New("the closing statement does not end with a newline")
	}
	l := strings.Split(body, "\n")
	if len(l) != 6 || l[0] != ClosingMagic {
		return Closing{}, fmt.Errorf("the closing statement has %d lines, expected 6 and the first line %q", len(l), ClosingMagic)
	}
	var c Closing
	c.Old, c.New = l[1], l[4]
	if !ValidName(c.Old) || !ValidName(c.New) {
		return Closing{}, errors.New("the closing statement names an origin that is not valid")
	}
	if c.Old == c.New {
		return Closing{}, errors.New("the closing statement names the same origin as its successor")
	}
	size, err := canonicalUint(l[2], tlog.MaxTreeSize)
	if err != nil {
		return Closing{}, fmt.Errorf("size: %w", err)
	}
	c.Size = size
	rb, err := signednote.DecodeBase64(l[3])
	if err != nil || len(rb) != len(c.Root) {
		return Closing{}, errors.New("the root is not 32 bytes of canonical base64")
	}
	copy(c.Root[:], rb)
	e, err := canonicalUint(l[5], MaxEpoch)
	if err != nil || e < 2 {
		return Closing{}, errors.New("the epoch number is not a canonical decimal of at least 2")
	}
	c.Epoch = int(e) //nolint:gosec // bounded above
	return c, nil
}

func canonicalUint(s string, limit uint64) (uint64, error) {
	if s == "" || (len(s) > 1 && s[0] == '0') || len(s) > 19 {
		return 0, fmt.Errorf("%q is not a canonical decimal", s)
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("%q is not a canonical decimal", s)
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n >= limit {
		return 0, fmt.Errorf("%q is out of range", s)
	}
	return n, nil
}

// EpochInfo is what the extension lines of a checkpoint say about epochs.
type EpochInfo struct {
	// Epoch is the number from the line "epoch" (0 when there is none, which is epoch 1).
	Epoch int
	// Closes is the closing the first checkpoint of the epoch names (nil when there is no such line).
	Closes *Closing
}

// ParseExtensions reads the lines epoch and closes of a checkpoint. Other lines are opaque. A malformed one of these two is an error,
// so that a log cannot carry a statement the verifier reads differently from the witness.
func ParseExtensions(ext []string) (EpochInfo, error) {
	var info EpochInfo
	for _, e := range ext {
		switch {
		case strings.HasPrefix(e, "epoch "):
			if info.Epoch != 0 {
				return info, errors.New("two epoch lines")
			}
			n, err := canonicalUint(strings.TrimPrefix(e, "epoch "), MaxEpoch)
			if err != nil || n < 1 {
				return info, fmt.Errorf("the epoch line %q is not valid", e)
			}
			info.Epoch = int(n) //nolint:gosec // bounded above
		case strings.HasPrefix(e, "closes "):
			if info.Closes != nil {
				return info, errors.New("two closes lines")
			}
			f := strings.Split(e, " ")
			if len(f) != 4 || !ValidName(f[1]) {
				return info, fmt.Errorf("the closes line %q is not valid", e)
			}
			size, err := canonicalUint(f[2], tlog.MaxTreeSize)
			if err != nil {
				return info, fmt.Errorf("the closes line: %w", err)
			}
			rb, err := signednote.DecodeBase64(f[3])
			if err != nil || len(rb) != 32 {
				return info, errors.New("the closes line has a root that is not 32 bytes of canonical base64")
			}
			c := &Closing{Old: f[1], Size: size}
			copy(c.Root[:], rb)
			info.Closes = c
		}
	}
	if info.Closes != nil && info.Epoch < 2 {
		return info, errors.New("a closes line needs an epoch line of at least 2")
	}
	return info, nil
}

// SignNote signs a note text with an Ed25519 key under a name (signature type 0x01), the way a log signs a checkpoint. The
// publisher has its own signer; this is for the closing statement tools and for tests.
func SignNote(priv ed25519.PrivateKey, name string, text []byte) []byte {
	pub := priv.Public().(ed25519.PublicKey)
	raw := binary.BigEndian.AppendUint32(nil, signednote.KeyID(name, pub))
	raw = append(raw, ed25519.Sign(priv, text)...)
	var b bytes.Buffer
	b.Write(text)
	b.WriteByte('\n')
	b.WriteString("— " + name + " " + base64.StdEncoding.EncodeToString(raw) + "\n")
	return b.Bytes()
}
