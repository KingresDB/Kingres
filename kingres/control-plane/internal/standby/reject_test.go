// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestConnectErrorSeparatesRejectionFromUnreachable(t *testing.T) {
	e := Entry{Group: 2, PrimaryServer: "node-b"}
	hba := fmt.Errorf("failed to connect: %w", &pgconn.PgError{Code: "28000", Message: `no pg_hba.conf entry for host "10.0.0.9", user "kingresd", database "postgres", SSL encryption`})
	err := connectError(e, hba)
	if !errors.Is(err, ErrConnectionRejected) {
		t.Fatalf("a pg_hba rejection must be reported as rejected: %v", err)
	}
	for _, want := range []string{"group 2", "node-b", "no pg_hba.conf entry", "peer-address-refresh"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("a rejection must not say unreachable: %v", err)
	}
	tlsErr := errors.New("remote error: tls: bad certificate")
	if !errors.Is(connectError(e, tlsErr), ErrConnectionRejected) {
		t.Error("a certificate refusal must be reported as rejected")
	}
	for _, other := range []error{errors.New("dial tcp: connection refused"), &pgconn.PgError{Code: "57P03", Message: "the database system is starting up"}} {
		got := connectError(e, other)
		if errors.Is(got, ErrConnectionRejected) || !strings.Contains(got.Error(), "the primary cannot be reached") {
			t.Errorf("%v must stay unreachable: %v", other, got)
		}
	}
}

func TestConnectErrorAdviceFitsTheCause(t *testing.T) {
	e := Entry{Group: 2, PrimaryServer: "node-b"}
	pw := fmt.Errorf("failed: %w", &pgconn.PgError{Code: "28P01", Message: `password authentication failed for user "kingresd"`})
	got := connectError(e, pw)
	if !errors.Is(got, ErrConnectionRejected) || strings.Contains(got.Error(), "peer-address-refresh") || !strings.Contains(got.Error(), "credentials") {
		t.Errorf("a wrong password must point to the credentials, not the address: %v", got)
	}
	cert := connectError(e, errors.New("remote error: tls: bad certificate"))
	if strings.Contains(cert.Error(), "peer-address-refresh") || !strings.Contains(cert.Error(), "certificates") {
		t.Errorf("a certificate refusal must point to the certificates: %v", cert)
	}
}
