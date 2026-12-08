// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// An error that something else made is cleaned of the secrets of the call, and what it says it is (its kind) survives the cleaning: the HTTP layer reads the kind, not the text.
func TestAnErrorIsCleanedOfTheSecretsOfTheCallAndKeepsItsKind(t *testing.T) {
	secret, token := "secret-value-0123456789", "token-value-9876543210"
	err := fmt.Errorf("%w: the store said no to %s with token %s", ErrOlderGeneration, secret, token)
	got := redact(err, "AKIA", secret, "", token)
	if strings.Contains(got.Error(), secret) || strings.Contains(got.Error(), token) || !strings.Contains(got.Error(), "[redacted]") {
		t.Fatalf("%v", got)
	}
	if !errors.Is(got, ErrOlderGeneration) {
		t.Fatalf("the cleaned error is no longer an older generation: %v", got)
	}
	// nothing to clean: the very same error comes back, and a nil stays nil
	clean := errors.New("nothing secret here")
	if redact(clean, secret) != clean || redact(nil, secret) != nil {
		t.Fatal("an error with no secret in it was changed")
	}
	// a value shorter than four characters is not a secret that can be found by its text (it would be everywhere)
	if got := redact(errors.New("abc abc"), "abc"); got.Error() != "abc abc" {
		t.Fatalf("%v", got)
	}
}
