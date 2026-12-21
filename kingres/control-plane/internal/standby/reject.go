// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package standby

import (
	"crypto/x509"
	"errors"
	"fmt"
	"strings"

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
		return fmt.Errorf("standby: the primary of group %d (server %s) rejected the connection of this member, so the group has no working standby until it is accepted again: %s. "+
			"The managed access rules of the primary usually still list an old address of this server (it came back with a new address). "+
			"Enable peer-address-refresh (KINGRES_PEER_ADDRESS_REFRESH, for example 5s) on every server and restart kingresd, or give the server its old address back: %w",
			e.Group, e.PrimaryServer, reason, ErrConnectionRejected)
	}
	return fmt.Errorf("standby: connecting to the primary of group %d: %w", e.Group, errors.New("the primary cannot be reached"))
}
