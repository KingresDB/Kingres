// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgradestore is the store of the files of a release for the upgrade of a cluster (phase 19, design section 4) and the early checks that the control plane
// makes before it keeps a file: the signed sums, the manifest and the hash of each file.
//
// The checks here are a convenience and a gate: a file that fails them is never staged. They are NOT the authority. The authority is the root-owned helper of every
// server, which reads its own key set and checks everything again on its own private copy before it installs (ADR 0038). The control plane never holds a private key.
package upgradestore

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// KeyName is the name under which the release key signs (the signed-note name of kingres/verifier).
const KeyName = "kingres-verify-release"

// Key is a release key as the control plane knows it.
type Key struct {
	Public ed25519.PublicKey
}

// Fingerprint is what the project publishes: the SHA-256 of the public key, lower case hex.
func (k Key) Fingerprint() string {
	s := sha256.Sum256(k.Public)
	return hex.EncodeToString(s[:])
}

func (k Key) id() uint32 {
	h := sha256.New()
	h.Write([]byte(KeyName))
	h.Write([]byte{0x0A, 0x01})
	h.Write(k.Public)
	return binary.BigEndian.Uint32(h.Sum(nil)[:4])
}

// ParseKeyString reads the key string that the project publishes, "kingres-verify-release+<8 hex>+<base64 of 0x01 and the 32 byte key>".
func ParseKeyString(s string) (Key, error) {
	parts := strings.SplitN(strings.TrimSpace(s), "+", 3)
	if len(parts) != 3 || parts[0] != KeyName {
		return Key{}, errors.New("the key string is not a release key string (kingres-verify-release+<id>+<key>)")
	}
	raw, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil || len(raw) != 1+ed25519.PublicKeySize || raw[0] != 0x01 {
		return Key{}, errors.New("the key string does not hold an Ed25519 key")
	}
	k := Key{Public: ed25519.PublicKey(raw[1:])}
	if parts[1] != fmt.Sprintf("%08x", k.id()) {
		return Key{}, errors.New("the key id of the key string is not the id of its key")
	}
	return k, nil
}

// Entry is one line of the sums.
type Entry struct {
	Hash [sha256.Size]byte
	Name string
}

// MaxSums is the largest sums file that is read.
const MaxSums = 64 << 10

// ValidName reports whether name is a plain name of a release file: letters, digits, dot, dash, underscore and plus, not starting with a dash or a dot.
func ValidName(name string) bool {
	if name == "" || len(name) > 255 || name[0] == '-' || name[0] == '.' {
		return false
	}
	for _, c := range []byte(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_', c == '+':
		default:
			return false
		}
	}
	return true
}

// ParseSums reads the sums as sha256sum writes them: "<64 hex>  <name>" and a newline for each file, no name twice.
func ParseSums(text []byte) ([]Entry, error) {
	if len(text) == 0 || len(text) > MaxSums || text[len(text)-1] != '\n' {
		return nil, errors.New("the sums are empty, too large, or do not end with a newline")
	}
	var out []Entry
	seen := map[string]bool{}
	for i, line := range strings.Split(string(text[:len(text)-1]), "\n") {
		if len(line) < 67 || line[64:66] != "  " {
			return nil, fmt.Errorf("line %d of the sums is not \"<64 hex>, two spaces, a file name\"", i+1)
		}
		raw, err := hex.DecodeString(line[:64])
		if err != nil || hex.EncodeToString(raw) != line[:64] {
			return nil, fmt.Errorf("line %d of the sums: the hash is not 64 lower case hex characters", i+1)
		}
		name := line[66:]
		if !ValidName(name) || seen[name] {
			return nil, fmt.Errorf("line %d of the sums: %q is not a plain file name or is listed twice", i+1, name)
		}
		seen[name] = true
		var e Entry
		copy(e.Hash[:], raw)
		e.Name = name
		out = append(out, e)
	}
	return out, nil
}

// Find returns the entry of a name.
func Find(entries []Entry, name string) (Entry, bool) {
	for _, e := range entries {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// Errors of VerifyNote.
var (
	ErrNoteMalformed = errors.New("the sums note is not a well formed signed note")
	ErrNoteSignature = errors.New("no trusted release key signed the note")
	ErrNoteText      = errors.New("the text of the note is not the sums file")
)

// VerifyNote checks that note is a signed note over exactly sums and that a key of keys signed it. A signature of a key that is not in keys is ignored; a signature that
// names a key of keys by name and id but does not verify rejects the note. It returns the fingerprints of the keys that signed.
func VerifyNote(sums, note []byte, keys []Key) ([]string, error) {
	i := bytes.LastIndex(note, []byte("\n\n"))
	if i < 0 || len(note) > 128<<10 || note[len(note)-1] != '\n' {
		return nil, ErrNoteMalformed
	}
	text, sigPart := note[:i+1], note[i+2:]
	if len(sigPart) == 0 {
		return nil, ErrNoteMalformed
	}
	var signed, seenIDs []string
	for _, line := range strings.Split(strings.TrimSuffix(string(sigPart), "\n"), "\n") {
		rest, ok := strings.CutPrefix(line, "— ")
		if !ok {
			return nil, ErrNoteMalformed
		}
		name, b64, ok := strings.Cut(rest, " ")
		if !ok {
			return nil, ErrNoteMalformed
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || len(raw) != 4+ed25519.SignatureSize {
			return nil, ErrNoteMalformed
		}
		id := binary.BigEndian.Uint32(raw[:4])
		seenIDs = append(seenIDs, fmt.Sprintf("%s+%08x", name, id))
		for _, k := range keys {
			if name != KeyName || id != k.id() {
				continue
			}
			if !ed25519.Verify(k.Public, text, raw[4:]) {
				return nil, ErrNoteSignature
			}
			signed = append(signed, k.Fingerprint())
		}
	}
	if len(signed) == 0 {
		var trusted []string
		for _, k := range keys {
			trusted = append(trusted, fmt.Sprintf("%s (%s+%08x)", k.Fingerprint(), KeyName, k.id()))
		}
		if len(trusted) == 0 {
			trusted = []string{"none"}
		}
		return nil, fmt.Errorf("%w: the note is signed by %s, the trusted keys are %s", ErrNoteSignature, strings.Join(seenIDs, ", "), strings.Join(trusted, ", "))
	}
	if !bytes.Equal(text, sums) {
		return nil, ErrNoteText
	}
	return signed, nil
}
