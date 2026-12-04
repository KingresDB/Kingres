// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package auth

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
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
		{"a verifier of neither kind", "plain-text-password", nil, "x", ErrInvalidCredentials},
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

// The MD5 hash of PostgreSQL: "md5" and the hex of md5(password + role name) (security review of increment 11, F2).
func TestCheckVerifierMD5(t *testing.T) {
	md5Of := func(pw, role string) string { s := md5.Sum([]byte(pw + role)); return "md5" + hex.EncodeToString(s[:]) }
	cases := []struct {
		name, stored, role, pass string
		want                     error
	}{
		{"md5, right password", md5Of("old-secret", "alice"), "alice", "old-secret", nil},
		{"md5, wrong password", md5Of("old-secret", "alice"), "alice", "other-secret", ErrInvalidCredentials},
		{"md5 made for another role name", md5Of("old-secret", "bob"), "alice", "old-secret", ErrInvalidCredentials},
		{"md5, empty password", md5Of("old-secret", "alice"), "alice", "", ErrInvalidCredentials},
		{"md5 that is not hexadecimal", "md5" + strings.Repeat("z", 32), "alice", "x", ErrInvalidCredentials},
	}
	for _, c := range cases {
		p := &Postgres{}
		p.SetVerifierSource(func(context.Context, string) (string, error) { return c.stored, nil })
		if err := p.checkVerifier(context.Background(), c.role, c.pass); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}

// The warning about MD5 is logged once for a role, with the role's name and never the password.
func TestMD5WarningIsOncePerRole(t *testing.T) {
	var buf bytes.Buffer
	s := md5.Sum([]byte("old-secret" + "alice"))
	stored := "md5" + hex.EncodeToString(s[:])
	p := &Postgres{Log: slog.New(slog.NewTextHandler(&buf, nil))}
	p.SetVerifierSource(func(context.Context, string) (string, error) { return stored, nil })
	for i := 0; i < 3; i++ {
		if err := p.checkVerifier(context.Background(), "alice", "old-secret"); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(buf.String(), "MD5"); n != 1 {
		t.Fatalf("%d warnings:\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), "old-secret") || !strings.Contains(buf.String(), "alice") {
		t.Fatalf("%s", buf.String())
	}
}
