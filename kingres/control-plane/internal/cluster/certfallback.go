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
// refuse a request that names more; this server is passive there, so the leader says so explicitly (serverNamesOnly, after a refusal) and only then does this server answer with its server
// names. Nothing is remembered between calls: an add that was aborted leaves no trace, and the next add asks for the full set again.
func (s *Service) PrepareMemberForLeader(version string, serverNamesOnly bool) (wire.PrepareResponse, error) {
	base := serverNamesOnly && s.HasExtraCertificateNames()
	if base {
		s.log.Warn("the leader reports that it refused the certificate request with the extra certificate names: answering with the server names only")
	}
	return s.PrepareMemberNames(version, base)
}

// CertificateRefusedProblem says that err is the refusal of a certificate request by this server's own CA (the problem 422 that introduce makes).
func CertificateRefusedProblem(err error) bool {
	var p *problem.Problem
	return errors.As(err, &p) && p.Status == http.StatusUnprocessableEntity
}
