// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"crypto/x509"
	"errors"
	"fmt"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrConnectionRejected marks a connection that reached a primary and was refused by it
// (an access rule of pg_hba.conf, an authentication failure or a certificate check), as
// opposed to a primary that cannot be reached at all (issue 113).
var ErrConnectionRejected = errors.New("the connection was rejected")

// rejectedReason returns a short reason when err is a refusal by the server that was
// reached, and "" when the connection failed for another reason (network, timeout).
func rejectedReason(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		// class 28: invalid authorization specification (no pg_hba.conf entry, failed
		// authentication); 42501 insufficient privilege is a refusal as well.
		if strings.HasPrefix(pe.Code, "28") || pe.Code == "42501" {
			return "the primary answered: " + pe.Message
		}
		return ""
	}
	var ua x509.UnknownAuthorityError
	var ci x509.CertificateInvalidError
	var hn x509.HostnameError
	if errors.As(err, &ua) || errors.As(err, &ci) || errors.As(err, &hn) {
		return "a certificate check failed: " + err.Error()
	}
	if m := err.Error(); strings.Contains(m, "tls: bad certificate") || strings.Contains(m, "tls: unknown certificate") || strings.Contains(m, "tls: certificate required") {
		return "a certificate check failed: " + m
	}
	return ""
}

// connectError turns the error of a connection to the primary of e into the error of the
// reconcile loop. A refusal names the group, the primary server, the reason and the next
// action; anything else stays "cannot be reached".
func connectError(e Entry, err error) error {
	if reason := rejectedReason(err); reason != "" {
		return fmt.Errorf("standby: the primary of group %d (server %s) rejected the connection of this member, so the group has no working standby until it is accepted again: %s. %s: %w",
			e.Group, e.PrimaryServer, reason, rejectedAdvice(err), ErrConnectionRejected)
	}
	return fmt.Errorf("standby: connecting to the primary of group %d: %w", e.Group, errors.New("the primary cannot be reached"))
}

// rejectedAdvice names the next action for a refusal. A member of the cluster signs in to a primary with its certificate and never with a password, so both a missing
// entry of pg_hba.conf and a request for a password (28P01, or "password authentication failed") mean that no certificate rule of the primary matched the address of
// this server: the managed rules list an old one, and in the second case a password rule of the network access rules that covers the new address answered instead.
// Other class 28 answers point to the role or the certificates of the member, and a certificate check to the certificates.
func rejectedAdvice(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch {
		case strings.Contains(pe.Message, "no pg_hba.conf entry"):
			return "The managed access rules of the primary usually still list an old address of this server (it came back with a new address). " + newAddressAction
		case pe.Code == "28P01" || strings.Contains(pe.Message, "password authentication failed"):
			return "This server signs in with its certificate, not with a password: the primary asked for one because no certificate rule of its managed access rules " +
				"matched the address of this server, and a password rule of the network access rules that covers the address answered instead. " +
				"Usually this server came back with a new address and the managed rules still list the old one. " + newAddressAction
		case pe.Code == "42501":
			return "The role of this member lacks a privilege on the primary: check the grants of the member's role on that server"
		default:
			return "The member's certificate or role was not accepted: check the certificates of this server and of the primary, and that the primary has the role kingresd with the right to log in"
		}
	}
	return "Check the certificates of this server and of the primary (the CA that signed them, the host names and the expiry)"
}

// newAddressAction is what to do when the managed access rules of the primary do not match the address of this server.
const newAddressAction = "Enable peer-address-refresh (KINGRES_PEER_ADDRESS_REFRESH, for example 5s) on every server and restart kingresd, or give the server its old address back"

// codeConnectionRejected is the code of the internal answer that carries a refusal by the primary of a group from the
// server that made the standby to the leader (issue 113): the text of connectError travels in its message, so the
// task error names the group, the primary, the reason the primary gave and the advice, instead of "The call failed."
const codeConnectionRejected = "connection_rejected"

// relayRejected turns the internal answer that carries a refusal back into an error with that text, which is still
// ErrConnectionRejected for errors.Is; any other error is returned as it is.
func relayRejected(err error) error {
	var ae *peerclient.APIError
	if errors.As(err, &ae) && ae.Code == codeConnectionRejected {
		return fmt.Errorf("%s: %w", ae.Message, ErrConnectionRejected)
	}
	var ce *internalapi.CallError
	if errors.As(err, &ce) && ce.Code == codeConnectionRejected {
		return fmt.Errorf("%s: %w", ce.Message, ErrConnectionRejected)
	}
	return err
}
