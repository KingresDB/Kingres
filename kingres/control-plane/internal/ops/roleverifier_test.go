// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scram"
)

func sp(s string) *string { return &s }

func TestVerifierOrPassword(t *testing.T) {
	good, err := scram.VerifierWithSalt("a long enough secret", []byte("0123456789abcdef"), 4096)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := verifierOrPassword(nil, &good, "/password", "/passwordVerifier"); err != nil || v != good {
		t.Fatalf("a well-formed verifier must be kept byte for byte: %q %v", v, err)
	}
	if v, err := verifierOrPassword(nil, nil, "/password", "/passwordVerifier"); err != nil || v != "" {
		t.Fatalf("nothing given: %q %v", v, err)
	}
	if v, err := verifierOrPassword(sp("a long enough secret"), nil, "/password", "/passwordVerifier"); err != nil || !strings.HasPrefix(v, "SCRAM-SHA-256$") {
		t.Fatalf("a password still becomes a verifier: %q %v", v, err)
	}
	bad := []string{
		"md5" + strings.Repeat("a", 32),
		"plain secret text",
		"",
		"SCRAM-SHA-256$4096:AAAA$bad:bad",
		"SCRAM-SHA-256$0:" + strings.Join(strings.Split(good, ":")[1:], ":"),
		strings.TrimPrefix(good, "SCRAM-SHA-256$"),
	}
	for _, b := range bad {
		b := b
		_, err := verifierOrPassword(nil, &b, "/password", "/passwordVerifier")
		if err == nil {
			t.Fatalf("%q must be refused", b)
		}
		if b != "" && strings.Contains(err.Error(), b) {
			t.Fatalf("the refusal repeats the value: %v", err)
		}
	}
	if _, err := verifierOrPassword(sp("a long enough secret"), &good, "/password", "/passwordVerifier"); err == nil {
		t.Fatal("password and verifier together must be refused")
	}
}
