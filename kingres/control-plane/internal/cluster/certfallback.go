// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cluster

import (
	"errors"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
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
	s.log.Warn("the request with the extra certificate names was refused; retrying with the server names only (the next renewal tries the full set again)", "error", err.Error())
	return ask(true)
}

// PrepareMemberForLeader answers the call /bootstrap/prepare of a leader that adds this server. The leader that signs may be of an older version (or have another certificate-dns-names) and
// refuse a request that names more; this server is passive there, so a second ask before an install is taken to mean that the first request was refused, and it answers with the server names
// only (with a warning). The state ends with the install of the certificate.
func (s *Service) PrepareMemberForLeader(version string) (wire.PrepareResponse, error) {
	s.memberMu.Lock()
	again := s.preparedForLeader
	s.preparedForLeader = true
	s.memberMu.Unlock()
	base := again && s.HasExtraCertificateNames()
	if base {
		s.log.Warn("the leader asked for the certificate request again before installing a certificate: the request with the extra certificate names was refused; answering with the server names only")
	}
	return s.PrepareMemberNames(version, base)
}

// CertificateRefusedProblem says that err is the refusal of a certificate request by this server's own CA (the problem 422 that introduce makes).
func CertificateRefusedProblem(err error) bool {
	var p *problem.Problem
	return errors.As(err, &p) && p.Status == http.StatusUnprocessableEntity
}
