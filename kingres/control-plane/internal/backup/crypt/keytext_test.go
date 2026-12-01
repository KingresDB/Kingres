// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package crypt

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// The text of a key is what the administrator keeps on paper and types back: it reads back whatever case, spacing and hyphens it was copied with, and a mistyped character
// is found by its check before any object is opened.
func TestTheTextOfAKeyReadsBackAndFindsATypo(t *testing.T) {
	k, err := NewSharedKey()
	if err != nil {
		t.Fatal(err)
	}
	text := EncodeKey(KindShared, k)
	if !strings.HasPrefix(text, KindShared+":") {
		t.Fatalf("the label is missing: %s", text)
	}
	label, rest, _ := strings.Cut(text, ":")
	for name, v := range map[string]string{"as written": text, "lower case": strings.ToLower(text), "with spaces for hyphens": label + ":" + strings.ReplaceAll(rest, "-", " "),
		"no separators": label + ":" + strings.ReplaceAll(rest, "-", ""), "with a line break": label + ":" + strings.Replace(rest, "-", "\n", 3) + "\n"} {
		got, err := DecodeKey(KindShared, v)
		if err != nil || !bytes.Equal(got, k) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// one character changed: the check does not match
	body := strings.TrimPrefix(text, KindShared+":")
	i := strings.IndexAny(body, "ABCDEFGH")
	other := map[byte]byte{'A': 'B', 'B': 'C', 'C': 'D', 'D': 'E', 'E': 'F', 'F': 'G', 'G': 'H', 'H': 'A'}[body[i]]
	bad := KindShared + ":" + body[:i] + string(rune(other)) + body[i+1:]
	if bad == text {
		t.Fatal("the test did not change the key")
	}
	if _, err := DecodeKey(KindShared, bad); !errors.Is(err, ErrKeyText) {
		t.Errorf("a typo was accepted: %v", err)
	}
	// the text of one kind of key is not the key of another, a short text is not a key, and an error repeats none of the text
	if _, err := DecodeKey(KindPrivate, text); !errors.Is(err, ErrKeyText) {
		t.Errorf("a shared key was read as a private key: %v", err)
	}
	if _, err := DecodeKey(KindShared, KindShared+":AAAAA"); !errors.Is(err, ErrKeyText) {
		t.Errorf("a short text: %v", err)
	}
	if _, err := DecodeKey(KindShared, bad); err != nil && strings.Contains(err.Error(), body[:10]) {
		t.Errorf("the error repeats the key: %v", err)
	}
}

func TestAPairOfKeysIsWrittenAndReadAsText(t *testing.T) {
	priv, pub, err := KeyPairText()
	if err != nil {
		t.Fatal(err)
	}
	k, err := PrivateKeyOf(priv)
	if err != nil {
		t.Fatal(err)
	}
	p, err := PublicKeyOf(pub)
	if err != nil || !k.PublicKey().Equal(p) {
		t.Fatalf("the public key is not the private key's: %v", err)
	}
	if _, err := PublicKeyOf(priv); err == nil {
		t.Error("a private key was read as a public key")
	}
}
