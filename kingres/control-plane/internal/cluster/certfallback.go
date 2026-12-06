// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"errors"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
)

// HasExtraCertificateNames says that this server asks for names beyond its own (the setting certificate-dns-names).
func (s *Service) HasExtraCertificateNames() bool {
	for _, d := range s.cfg.CertificateDNSNames {
		if d != "" && d != s.cfg.ServerHost {
			return true
		}
	}
	return false
}

// CertificateRefused says that the CA refused the certificate request (422 of the internal API).
func CertificateRefused(err error) bool {
	var ae *peerclient.APIError
	return errors.As(err, &ae) && ae.Status == http.StatusUnprocessableEntity
}

// AskWithNameFallback asks the CA for a certificate with the full request (ask(false)). The CA stays strict and signs exactly the names it allows, so a CA of an older version (or one
// whose certificate-dns-names differs) refuses a request that names more. When that refusal comes and this server asked for further names, it logs a warning and asks once more with the base
// names (ask(true)); the next renewal tries the full set again, so the names arrive as soon as the CA allows them. Any other error, or a refusal of the base request, is returned.
func (s *Service) AskWithNameFallback(ask func(base bool) error) error {
	err := ask(false)
	if err == nil || !CertificateRefused(err) || !s.HasExtraCertificateNames() {
		return err
	}
	s.log.Warn("the CA refused the certificate request that names the client Service; asking again without the further names (the CA of this cluster does not allow them yet: it is on an older version or has another certificate-dns-names); the next renewal tries the full set again", "error", err.Error())
	return ask(true)
}
