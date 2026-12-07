// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package witness is the witness protocol of the multi-node ledger (design
// phase8-multinode-ledger.md, 3.3 and 5.1; ADR 0033): the checkpoint cosignature
// of C2SP tlog-cosignature (Ed25519, signed-note signature type 0x04), the
// request and the answer of the add-checkpoint call of C2SP tlog-witness, the
// decision a witness takes on a request, the epoch rules, and the policy a
// verifier applies to the cosignatures of a checkpoint (the rule 2k - n > f, and
// the age of a cosignature).
//
// It uses the standard library and the packages of this module only, so that the
// verifier, the service kingres-witness and the publisher in kingresd share one
// reading of the formats. The specifications were read on 2026-11-28 at commit
// d35150e795e178b7ad26cdff0ec1877bcc9e9723 of github.com/C2SP/C2SP
// (tlog-cosignature.md, tlog-witness.md, signed-note.md, tlog-checkpoint.md).
//
// Where this package departs from the specification, on purpose:
//
//   - Only the Ed25519 algorithm (type 0x04) is implemented. tlog-cosignature
//     recommends ML-DSA-44 (type 0x06) for new deployments; the standard library
//     of the Go release in go.mod has crypto/mldsa, so it can be added without a
//     dependency, and a key of another type is refused today with that reason.
//   - The call close-log and the extension lines epoch and closes (epoch.go) are
//     the project's own; they are not in tlog-witness.
package witness

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/edkey"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// SigType is the signed-note signature type byte of a timestamped Ed25519
// checkpoint cosignature (signed-note, "Signature types": 0x04).
const SigType byte = 0x04

// SigLen is the length of the signature value in a note line after the key id:
// the eight byte timestamp and the 64 byte Ed25519 signature.
const SigLen = 8 + ed25519.SignatureSize

// MaxNameLength is the longest cosigner name (tlog-cosignature).
const MaxNameLength = 255

// Cosigner is a trusted cosigner: a name and an Ed25519 key.
type Cosigner struct {
	Name   string
	Public ed25519.PublicKey
	// Operator is free text naming who runs the witness; Independent is what the auditor states: the witness is run by a party
	// that is not the operator of the log (design 18). Neither is part of a signature; the policy only reports them.
	Operator    string
	Independent bool
}

// ValidName reports whether s can be a cosigner name or an origin.
func ValidName(s string) bool { return len(s) <= MaxNameLength && signednote.ValidName(s) }

// NewCosigner validates a name and a key. The key must be the canonical
// encoding of a point of the curve that does not have small order (the same
// test the verifier applies to every key it pins).
func NewCosigner(name string, pub []byte) (Cosigner, error) {
	if !ValidName(name) {
		return Cosigner{}, fmt.Errorf("cosigner name %q is not valid, expected 1 to %d bytes without spaces, plus signs or control characters", name, MaxNameLength)
	}
	if len(pub) != ed25519.PublicKeySize {
		return Cosigner{}, fmt.Errorf("cosigner key has %d bytes, expected %d", len(pub), ed25519.PublicKeySize)
	}
	if err := edkey.Check(pub); err != nil {
		return Cosigner{}, fmt.Errorf("cosigner key of %q: %w", name, err)
	}
	return Cosigner{Name: name, Public: append(ed25519.PublicKey(nil), pub...)}, nil
}

// KeyID is the key id of a cosigner key: SHA-256(name || 0x0A || 0x04 ||
// public key)[:4], big endian (signed-note, "Key IDs").
func KeyID(name string, pub ed25519.PublicKey) uint32 {
	h := sha256.New()
	h.Write([]byte(name))
	h.Write([]byte{0x0A, SigType})
	h.Write(pub)
	return binary.BigEndian.Uint32(h.Sum(nil)[:4])
}

// ID returns the key id.
func (c Cosigner) ID() uint32 { return KeyID(c.Name, c.Public) }

// VKey is the verifier key string "<name>+<hex id>+<base64(0x04 || key)>".
func (c Cosigner) VKey() string {
	return c.Name + "+" + fmt.Sprintf("%08x", c.ID()) + "+" + base64.StdEncoding.EncodeToString(append([]byte{SigType}, c.Public...))
}

// ParseVKey parses a verifier key of signature type 0x04. Another type is
// refused and the message says which, so that a key of type 0x06 (ML-DSA-44) is
// not mistaken for a malformed one.
func ParseVKey(s string) (Cosigner, error) {
	parts := strings.SplitN(s, "+", 3)
	if len(parts) != 3 {
		return Cosigner{}, errors.New("verifier key must have three parts separated by plus signs")
	}
	idb, err := hex.DecodeString(parts[1])
	if err != nil || len(idb) != 4 || hex.EncodeToString(idb) != parts[1] {
		return Cosigner{}, errors.New("verifier key id must be 8 lower case hex characters")
	}
	raw, err := signednote.DecodeBase64(parts[2])
	if err != nil {
		return Cosigner{}, fmt.Errorf("verifier key material: %w", err)
	}
	if len(raw) < 1 {
		return Cosigner{}, errors.New("verifier key has no signature type")
	}
	if raw[0] != SigType {
		return Cosigner{}, fmt.Errorf("verifier key has the signature type 0x%02x, expected 0x%02x (timestamped Ed25519 cosignature); other algorithms are not supported", raw[0], SigType)
	}
	c, err := NewCosigner(parts[0], raw[1:])
	if err != nil {
		return Cosigner{}, err
	}
	if c.ID() != binary.BigEndian.Uint32(idb) {
		return Cosigner{}, errors.New("verifier key id does not match its name and key")
	}
	return c, nil
}

// Cosignature is one checkpoint cosignature line of a note.
type Cosignature struct {
	Name string
	ID   uint32
	// Time is the POSIX time (seconds) at which the cosigner generated it.
	Time int64
	Sig  []byte
}

// SignedMessage is the byte string an Ed25519 cosigner signs: the lines
// "cosignature/v1", "time <decimal>" and then the text of the checkpoint (origin,
// size, base64 root and the extension lines, each ending in a newline), as
// tlog-cosignature defines it.
func SignedMessage(checkpointText []byte, t int64) []byte {
	m := []byte("cosignature/v1\ntime " + strconv.FormatInt(t, 10) + "\n")
	return append(m, checkpointText...)
}

// Sign makes the cosignature of a checkpoint text at time t. The name is the
// cosigner's name; the key id is derived from it and from the key.
func Sign(priv ed25519.PrivateKey, name string, checkpointText []byte, t int64) (Cosignature, error) {
	if !ValidName(name) {
		return Cosignature{}, fmt.Errorf("cosigner name %q is not valid", name)
	}
	if t < 0 {
		return Cosignature{}, errors.New("a cosignature time is not negative")
	}
	pub := priv.Public().(ed25519.PublicKey)
	return Cosignature{Name: name, ID: KeyID(name, pub), Time: t, Sig: ed25519.Sign(priv, SignedMessage(checkpointText, t))}, nil
}

// Signature converts the cosignature to a signed-note signature (the value is
// the time and the signature).
func (c Cosignature) Signature() signednote.Signature {
	v := binary.BigEndian.AppendUint64(nil, uint64(c.Time)) //nolint:gosec // checked at Sign and at parse
	return signednote.Signature{Name: c.Name, ID: c.ID, Sig: append(v, c.Sig...)}
}

func sigLine(s signednote.Signature) string {
	raw := binary.BigEndian.AppendUint32(nil, s.ID)
	raw = append(raw, s.Sig...)
	return "— " + s.Name + " " + base64.StdEncoding.EncodeToString(raw) + "\n"
}

// Line is the signature line of the cosignature, ending in a newline.
func (c Cosignature) Line() string { return sigLine(c.Signature()) }

// maxTime bounds a cosignature time (about 2^62 seconds is far beyond any clock; it keeps the conversions safe).
const maxTime = int64(1) << 62

// FromSignature reads a cosignature from a note signature, false when the value
// is not the 72 bytes of a cosignature (a plain Ed25519 signature has 64) or the
// time is out of range.
func FromSignature(s signednote.Signature) (Cosignature, bool) {
	if len(s.Sig) != SigLen {
		return Cosignature{}, false
	}
	t := binary.BigEndian.Uint64(s.Sig[:8])
	if t > uint64(maxTime) { //nolint:gosec // maxTime is positive
		return Cosignature{}, false
	}
	return Cosignature{Name: s.Name, ID: s.ID, Time: int64(t), Sig: append([]byte(nil), s.Sig[8:]...)}, true //nolint:gosec // bounded above
}

// Cosignatures lists the cosignature lines of a note (the lines whose value has
// the length of one), in the order of the note.
func Cosignatures(n *signednote.Note) []Cosignature {
	var out []Cosignature
	for _, s := range n.Signatures {
		if c, ok := FromSignature(s); ok {
			out = append(out, c)
		}
	}
	return out
}

// ParseLines parses the body of a 200 answer of add-checkpoint: one or more
// signature lines of cosignatures. Anything else is an error.
func ParseLines(body []byte) ([]Cosignature, error) {
	if len(body) == 0 || len(body) > signednote.MaxNoteSize {
		return nil, fmt.Errorf("the answer has %d bytes, expected 1 to %d", len(body), signednote.MaxNoteSize)
	}
	if body[len(body)-1] != '\n' {
		return nil, errors.New("the answer does not end with a newline")
	}
	if body[0] == '\n' || strings.Contains(string(body), "\n\n") {
		return nil, errors.New("the answer has an empty line: it must be signature lines only")
	}
	// A note needs a text and a blank line; the answer is signature lines only, so a one line text lets the note parser read it.
	n, err := signednote.Parse(append([]byte("x\n\n"), body...))
	if err != nil {
		return nil, fmt.Errorf("the answer is not a list of signature lines: %w", err)
	}
	var out []Cosignature
	for _, s := range n.Signatures {
		c, ok := FromSignature(s)
		if !ok {
			return nil, fmt.Errorf("the signature of %q is not a checkpoint cosignature (it has %d bytes, expected %d)", s.Name, len(s.Sig), SigLen)
		}
		out = append(out, c)
	}
	return out, nil
}

// Valid is a cosignature that verified under a cosigner of a list.
type Valid struct {
	Cosigner Cosigner
	Time     int64
}

// Verify checks the cosignature lines of a note over its text against the cosigners. A line that names a
// cosigner (name and key id) and does not verify is reported in wrong and counts for nothing; a line of an unknown key is ignored, as
// signed-note says. At most one cosignature of each cosigner is returned (the newest valid one).
func Verify(n *signednote.Note, cosigners []Cosigner) (valid []Valid, wrong []string) {
	best := map[[2]string]Valid{}
	var order [][2]string
	for _, s := range n.Signatures {
		c, ok := FromSignature(s)
		if !ok {
			continue
		}
		for _, k := range cosigners {
			if k.Name != c.Name || k.ID() != c.ID {
				continue
			}
			if !ed25519.Verify(k.Public, SignedMessage(n.Text, c.Time), c.Sig) {
				wrong = append(wrong, k.Name)
				break
			}
			id := [2]string{k.Name, strconv.FormatUint(uint64(c.ID), 10)}
			prev, seen := best[id]
			if !seen {
				order = append(order, id)
			}
			if !seen || c.Time > prev.Time {
				best[id] = Valid{Cosigner: k, Time: c.Time}
			}
			break
		}
	}
	for _, id := range order {
		valid = append(valid, best[id])
	}
	return valid, wrong
}

// Attach adds cosignatures to a signed note and returns the new note. The text and every line the note has stay as they are; a
// cosignature of a cosigner (name and key id) that the note already has replaces it when it is newer and is dropped otherwise. It is
// an error when the result would exceed the limits of signednote.
func Attach(note []byte, add []Cosignature) ([]byte, error) {
	n, err := signednote.Parse(note)
	if err != nil {
		return nil, err
	}
	sigs := append([]signednote.Signature(nil), n.Signatures...)
	for _, c := range add {
		found := false
		for i, s := range sigs {
			if s.Name == c.Name && s.ID == c.ID {
				if old, isCos := FromSignature(s); isCos && c.Time > old.Time {
					sigs[i] = c.Signature()
				}
				found = true
				break
			}
		}
		if !found {
			sigs = append(sigs, c.Signature())
		}
	}
	if len(sigs) > signednote.MaxSignatures {
		return nil, fmt.Errorf("the note would have %d signatures, expected at most %d", len(sigs), signednote.MaxSignatures)
	}
	out := append([]byte(nil), n.Text...)
	out = append(out, '\n')
	for _, s := range sigs {
		out = append(out, sigLine(s)...)
	}
	if _, err := signednote.Parse(out); err != nil {
		return nil, err
	}
	return out, nil
}

// OriginHash is the lower case hex SHA-256 of an origin, the path element of the monitoring call of tlog-witness.
func OriginHash(origin string) string {
	h := sha256.Sum256([]byte(origin))
	return hex.EncodeToString(h[:])
}
