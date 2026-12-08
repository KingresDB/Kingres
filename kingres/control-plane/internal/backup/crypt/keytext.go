// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package crypt

import (
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
)

// The text of a key, as it is written on the recovery sheet and typed back to check it (design 17). It is the label of the kind of key, a colon, and the 32 bytes of the
// key followed by a 4-byte check, in base32 without padding, in groups of five characters so that it can be read aloud and copied by hand. The check catches a typo before
// any object is opened; it is not a security feature. Case, spaces and hyphens are ignored when the text is read.
const (
	// KindShared labels the key of a shared-key repository, KindPrivate the private key and KindPublic the public key of a public-key repository.
	KindShared  = "kingres-shared-key-v1"
	KindPrivate = "kingres-private-key-v1"
	KindPublic  = "kingres-public-key-v1"
)

// ErrKeyText means a text is not a key in the format of the sheet: a wrong label, a wrong length or a check that does not match (a typo).
var ErrKeyText = errors.New("the text is not a key in the format of the recovery sheet")

var keyEnc = base32.StdEncoding.WithPadding(base32.NoPadding)

// EncodeKey writes a 32-byte key of the given kind as text.
func EncodeKey(kind string, key []byte) string {
	sum := sha256.Sum256(append([]byte(kind+":"), key...))
	raw := keyEnc.EncodeToString(append(append([]byte(nil), key...), sum[:4]...))
	var b strings.Builder
	b.WriteString(kind)
	b.WriteByte(':')
	for i := 0; i < len(raw); i += 5 {
		if i > 0 {
			b.WriteByte('-')
		}
		end := i + 5
		if end > len(raw) {
			end = len(raw)
		}
		b.WriteString(raw[i:end])
	}
	return b.String()
}

// DecodeKey reads the text of a key of the given kind. An error never repeats the text.
func DecodeKey(kind, text string) ([]byte, error) {
	label, body, ok := strings.Cut(strings.TrimSpace(text), ":")
	if !ok || !strings.EqualFold(strings.TrimSpace(label), kind) {
		return nil, fmt.Errorf("%w: the label must be %s", ErrKeyText, kind)
	}
	body = strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\n", "", "\r", "", "\t", "").Replace(body))
	raw, err := keyEnc.DecodeString(body)
	if err != nil || len(raw) != 36 {
		return nil, fmt.Errorf("%w: it is the wrong length or has a character that is not part of a key", ErrKeyText)
	}
	sum := sha256.Sum256(append([]byte(kind+":"), raw[:32]...))
	if string(sum[:4]) != string(raw[32:]) {
		return nil, fmt.Errorf("%w: the check does not match, a character was mistyped", ErrKeyText)
	}
	return append([]byte(nil), raw[:32]...), nil
}

// PrivateKeyOf reads the text of a private key of the public-key mode.
func PrivateKeyOf(text string) (*ecdh.PrivateKey, error) {
	b, err := DecodeKey(KindPrivate, text)
	if err != nil {
		return nil, err
	}
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return nil, fmt.Errorf("%w: it is not a private key", ErrKeyText)
	}
	return k, nil
}

// PublicKeyOf reads the text of a public key of the public-key mode.
func PublicKeyOf(text string) (*ecdh.PublicKey, error) {
	b, err := DecodeKey(KindPublic, text)
	if err != nil {
		return nil, err
	}
	k, err := ecdh.X25519().NewPublicKey(b)
	if err != nil {
		return nil, fmt.Errorf("%w: it is not a public key", ErrKeyText)
	}
	return k, nil
}

// KeyPairText makes a pair of keys for the public-key mode and returns both as text.
func KeyPairText() (private, public string, err error) {
	k, err := NewKeyPair()
	if err != nil {
		return "", "", err
	}
	return EncodeKey(KindPrivate, k.Bytes()), EncodeKey(KindPublic, k.PublicKey().Bytes()), nil
}
