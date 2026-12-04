// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package auth

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/scram"
)

// Integration tests against the fixture instance (see scripts/); they run
// only when KINGRES_PG_BIN is set (pgtest builds the fixture).

func testDSN(t *testing.T) string {
	t.Helper()
	if !pgtest.Available() {
		t.Skip("KINGRES_PG_BIN is not set; skipping the PostgreSQL integration test")
	}
	dsn := pgtest.Fixture(t)
	return dsn
}

func TestPostgresAuthenticate(t *testing.T) {
	p, err := NewPostgres(testDSN(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, user, pass string
		roles            []string
		err              error
	}{
		{"admin", "cp_admin", "cp_admin_pw", []string{RoleAdmin}, nil},
		{"readonly", "cp_ro", "cp_ro_pw", []string{RoleReadonly}, nil},
		{"role through another role", "cp_member", "cp_member_pw", []string{RoleOps}, nil},
		{"valid role without cluster role", "cp_none", "cp_none_pw", []string{}, nil},
		{"superuser is not admin", "cp_super", "cp_super_pw", []string{}, nil},
		{"wrong password", "cp_admin", "wrong", nil, ErrInvalidCredentials},
		{"unknown role", "no_such_role", "x", nil, ErrInvalidCredentials},
		{"role without LOGIN", "cp_disabled", "x", nil, ErrInvalidCredentials},
		{"user name that looks like SQL", `x"; drop table y; --`, "x", nil, ErrInvalidCredentials},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			roles, err := p.Authenticate(ctx, tc.user, tc.pass)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if tc.err == nil && !reflect.DeepEqual(roles, tc.roles) {
				t.Errorf("roles = %v, want %v", roles, tc.roles)
			}
		})
	}
}

func TestPostgresAuthenticateUnavailable(t *testing.T) {
	u, err := url.Parse(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	u.Host = "127.0.0.1:1" // nothing listens here
	p, err := NewPostgres(u.String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Authenticate(context.Background(), "cp_admin", "cp_admin_pw"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

func TestNewPostgresRejectsBadDSN(t *testing.T) {
	if _, err := NewPostgres("postgres://user:secret@host:notaport/db", time.Second); err == nil {
		t.Fatal("bad DSN accepted")
	} else if msg := err.Error(); strings.Contains(msg, "secret") {
		t.Errorf("error leaks the password: %v", err)
	}
}

// The console's check of the password against the stored verifier agrees with PostgreSQL's own (security review of increment 11, F3): PostgreSQL makes the
// verifier of a password with non-ASCII characters with SASLprep, and the connection and the check must both accept the typed password and its folded form.
func TestPostgresAuthenticateNonASCIIPasswords(t *testing.T) {
	dsn := testDSN(t)
	p, err := NewPostgres(dsn, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	super := pgtest.FixtureConnect(t, "postgres")
	p.SetVerifierSource(superVerifierSource(super))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for i, c := range []struct {
		typed, folded string
		// noConn: the raw-password fallback of a prohibited character that the client of pgx then changes with NFC (U+0340): the connection cannot be made, the check can
		noConn bool
	}{
		{"café-pass-1", "café-pass-1", false},
		{"café-pass-2", "café-pass-2", false},
		{"ﬁsh-pass-3", "fish-pass-3", false},
		{"pw１２３４-4", "pw1234-4", false},
		{"a b-pass-5", "a b-pass-5", false},
		{"über-päss-6", "über-päss-6", false},
		{string([]rune{'a', 0x200b, 'b', '-', 'p', 'a', 's', 's', '-', '7'}), "a b-pass-7", false},
		{string([]rune{0x1F600, 0xfb01, 's', 'h', '-', '8'}), string([]rune{0x1F600, 0xfb01, 's', 'h', '-', '8'}), false},
		{string([]rune{'e', 0x340, 'x', 0xe9, '-', '9'}), string([]rune{'e', 0x340, 'x', 0xe9, '-', '9'}), true},
	} {
		role := fmt.Sprintf("cp_sasl_%d", i)
		if _, err := super.Exec(ctx, "SET password_encryption = 'scram-sha-256'"); err != nil {
			t.Fatal(err)
		}
		if _, err := super.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", role, c.typed)); err != nil {
			t.Fatal(err)
		}
		for _, pw := range []string{c.typed, c.folded} {
			if _, err := p.Authenticate(ctx, role, pw); err != nil && !c.noConn {
				t.Errorf("%s: %q refused: %v", role, pw, err)
			}
			if err := p.checkVerifier(ctx, role, pw); err != nil {
				t.Errorf("%s: %q does not match the verifier that PostgreSQL made: %v", role, pw, err)
			}
		}
		if _, err := p.Authenticate(ctx, role, c.typed+"x"); !errors.Is(err, ErrInvalidCredentials) {
			t.Errorf("%s: a wrong password: %v", role, err)
		}
	}
}

// A role whose password is stored as MD5 (security review of increment 11, F2): what PostgreSQL does with it under the rules that kingresd renders
// (scram-sha-256 only) is recorded here; the check of the console accepts the hash too, so a rule that admits MD5 would not lock the role out.
func TestPostgresAuthenticateMD5Role(t *testing.T) {
	dsn := testDSN(t)
	p, err := NewPostgres(dsn, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	super := pgtest.FixtureConnect(t, "postgres")
	p.SetVerifierSource(superVerifierSource(super))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sum := md5.Sum([]byte("old-secret-pw" + "cp_md5_role"))
	if _, err := super.Exec(ctx, fmt.Sprintf("CREATE ROLE cp_md5_role LOGIN PASSWORD 'md5%s'", hex.EncodeToString(sum[:]))); err != nil {
		t.Fatal(err)
	}
	_, err = p.Authenticate(ctx, "cp_md5_role", "old-secret-pw")
	t.Logf("sign-in of an MD5 role under scram-sha-256: %v", err)
	if err != nil && !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unexpected: %v", err)
	}
	if _, err := p.Authenticate(ctx, "cp_md5_role", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("a wrong password: %v", err)
	}
}

// superVerifierSource reads verifiers with a superuser connection, as the managed instance's service connection does (cluster.Service.RoleVerifier).
func superVerifierSource(super *pgx.Conn) func(context.Context, string) (string, error) {
	return func(ctx context.Context, role string) (string, error) {
		var stored *string
		err := super.QueryRow(ctx, `SELECT rolpassword FROM pg_catalog.pg_authid WHERE rolname = $1 AND rolcanlogin`, role).Scan(&stored)
		switch {
		case errors.Is(err, pgx.ErrNoRows), err == nil && stored == nil:
			return "", scram.ErrNotSCRAM
		case err != nil:
			return "", err
		}
		return *stored, nil
	}
}

// A role of an external method has no verifier: the connection may accept the directory's password, the console must not (security review, M1). Here the
// role has a password in PostgreSQL that is not the typed one, as an ldap role has none at all.
func TestPostgresAuthenticateNeedsTheStoredVerifier(t *testing.T) {
	p, err := NewPostgres(testDSN(t), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	super := pgtest.FixtureConnect(t, "postgres")
	p.SetVerifierSource(superVerifierSource(super))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := super.Exec(ctx, "CREATE ROLE cp_nopw LOGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Authenticate(ctx, "cp_nopw", "whatever-it-is"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("a role without a password: %v", err)
	}
	for _, u := range []string{"cp_admin"} {
		if _, err := p.Authenticate(ctx, u, "cp_admin_pw"); err != nil {
			t.Fatalf("%s with the source: %v", u, err)
		}
	}
}
