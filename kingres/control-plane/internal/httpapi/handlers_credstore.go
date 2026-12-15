// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The shared credential store (contract 0.43.0; ADR 0067, design credential-store-040.md section 9.2). No operation here returns a secret, and
// none accepts one: the write calls belong to the owner of each kind (a backup repository, a transfer connection, an LDAP rule). Every answer is Cache-Control:
// no-store (writeJSON sets it).

func (s *Server) credStoreHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listSecrets":          s.listSecrets,
		"getSecret":            s.getSecret,
		"discardStagedSecret":  s.discardStagedSecret,
		"confirmSecretRotated": s.confirmSecretRotated,
		"rekeyServerStore":     s.rekeyServerStore,
	}
}

func storedSecretIDOf(r *http.Request) (string, error) {
	id := r.PathValue("secretId")
	if !secretstore.ValidID(id) {
		return "", problem.Validation("The secret id is invalid.", problem.FieldError{Field: "secretId", Message: "must be 1 to 64 letters, digits, - and _", Code: "invalid"})
	}
	return id, nil
}

// optionalServerID is the serverId member of a body that may leave it out ("" then means every server). A member that is present is a ServerId of the contract: 1 to 255
// characters, so an empty string is refused and never read as "every server".
func optionalServerID(p *string) (string, error) {
	if p == nil {
		return "", nil
	}
	if n := len(*p); n < 1 || n > 255 {
		return "", problem.Validation("The server id is invalid.", problem.FieldError{Field: "/serverId", Message: "must be between 1 and 255 characters", Code: "out_of_range"})
	}
	return *p, nil
}

func (s *Server) listSecrets(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	out, err := o.ListSecrets(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getSecret(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	id, err := storedSecretIDOf(r)
	if err != nil {
		return err
	}
	out, err := o.GetSecret(r.Context(), id)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) discardStagedSecret(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	id, err := storedSecretIDOf(r)
	if err != nil {
		return err
	}
	var gen int64
	if v := r.URL.Query().Get("generation"); v != "" {
		gen, err = strconv.ParseInt(v, 10, 64)
		if err != nil || gen < 1 {
			return problem.Validation("The generation is invalid.", problem.FieldError{Field: "generation", Message: "must be a positive integer", Code: "invalid"})
		}
	}
	out, err := o.DiscardStagedSecret(r.Context(), c.session.Username, id, gen)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"secretId": id, "generation": gen})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) confirmSecretRotated(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	id, err := storedSecretIDOf(r)
	if err != nil {
		return err
	}
	var req api.StoredSecretRotationConfirmation
	if hasBody(r) {
		if err := s.bodyClosed(w, r, &req); err != nil {
			return err
		}
	}
	server, err := optionalServerID(req.ServerID)
	if err != nil {
		return err
	}
	out, err := o.ConfirmSecretRotated(r.Context(), id, server)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"secretId": id, "servers": out.Cleared})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) rekeyServerStore(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	server := pp.pathServerID("serverId")
	if p := pp.err(); p != nil {
		return p
	}
	t, err := o.RekeyServerStore(r.Context(), c.session.Username, server)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "serverId": server})
	s.accepted(w, r, t)
	return nil
}
