// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scram"
)

// The console takes the password of the role itself: a role of ldap or pam (no verifier, or a verifier of another password) is refused like a wrong password,
// whatever pg_hba.conf accepted (security review of increment 11, M1).
func TestCheckVerifier(t *testing.T) {
	good, err := scram.Verifier("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	down := errors.New("connection refused")
	cases := []struct {
		name   string
		stored string
		srcErr error
		pass   string
		want   error
	}{
		{"right password", good, nil, "correct horse battery", nil},
		{"wrong password", good, nil, "directory password", ErrInvalidCredentials},
		{"empty password", good, nil, "", ErrInvalidCredentials},
		{"no verifier (ldap, pam, gss role)", "", scram.ErrNotSCRAM, "directory password", ErrInvalidCredentials},
		{"md5 verifier", "md5aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil, "x", ErrInvalidCredentials},
		{"backend down", "", down, "x", ErrUnavailable},
	}
	for _, c := range cases {
		p := &Postgres{}
		p.SetVerifierSource(func(context.Context, string) (string, error) { return c.stored, c.srcErr })
		err := p.checkVerifier(context.Background(), "alice", c.pass)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}
