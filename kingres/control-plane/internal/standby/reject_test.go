// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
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
	// A member never uses a password: a request for one means that no certificate rule matched its address.
	if !errors.Is(got, ErrConnectionRejected) || !strings.Contains(got.Error(), "peer-address-refresh") || !strings.Contains(got.Error(), "certificate") ||
		strings.Contains(got.Error(), "join the member again") {
		t.Errorf("a password request must point to the address: %v", got)
	}
	other := connectError(e, &pgconn.PgError{Code: "28000", Message: `certificate authentication failed for user "kingresd"`})
	if !errors.Is(other, ErrConnectionRejected) || strings.Contains(other.Error(), "peer-address-refresh") || !strings.Contains(other.Error(), "certificate") {
		t.Errorf("another refusal of class 28 must not point to the address: %v", other)
	}
	cert := connectError(e, errors.New("remote error: tls: bad certificate"))
	if strings.Contains(cert.Error(), "peer-address-refresh") || !strings.Contains(cert.Error(), "certificates") {
		t.Errorf("a certificate refusal must point to the certificates: %v", cert)
	}
}

// The refusal travels from the server that makes the standby to the leader with its text (issue 113 follow-up): the
// task error names the group, the primary, the reason and the advice, not "The call failed.".
func TestARejectedMemberKeepsItsMessageThroughTheInternalCall(t *testing.T) {
	e := Entry{Group: 2, PrimaryServer: "node-b"}
	hba := fmt.Errorf("failed to connect: %w", &pgconn.PgError{Code: "28000", Message: `no pg_hba.conf entry for host "10.0.0.9", user "kingresd", database "postgres", SSL encryption`})
	sent := mapErr(connectError(e, hba))
	var ce *internalapi.CallError
	if !errors.As(sent, &ce) || ce.Status != http.StatusConflict || ce.Code != "connection_rejected" {
		t.Fatalf("a refusal must be answered as 409 connection_rejected: %v", sent)
	}
	if strings.Contains(ce.Message, "the connection was rejected") && strings.HasSuffix(ce.Message, "the connection was rejected") {
		t.Errorf("the marker is not repeated in the message: %q", ce.Message)
	}
	// what the leader reads: the answer of another server (peerclient.APIError) or the answer of its own agent (CallError)
	for name, received := range map[string]error{
		"remote": &peerclient.APIError{Status: ce.Status, Code: ce.Code, Message: ce.Message},
		"local":  sent,
	} {
		got := relayRejected(received)
		if !errors.Is(got, ErrConnectionRejected) {
			t.Errorf("%s: must stay rejected: %v", name, got)
		}
		for _, want := range []string{"group 2", "node-b", "no pg_hba.conf entry", "peer-address-refresh"} {
			if !strings.Contains(got.Error(), want) {
				t.Errorf("%s: the task error lacks %q: %v", name, want, got)
			}
		}
		if strings.Contains(got.Error(), "The call failed") || strings.Contains(got.Error(), "internal API answered") {
			t.Errorf("%s: the task error must not be the generic text: %v", name, got)
		}
	}
	other := &peerclient.APIError{Status: 500, Code: "failed", Message: "The call failed."}
	if relayRejected(other) != error(other) {
		t.Error("another answer is returned unchanged")
	}
}
