// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"errors"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The stored LDAP bind password (contract 0.40.0, phase 16, design 4.3a A.7). Every operation is kingres_admin only (the contract table decides, the guard checks).
// The password is in the request of setLdapBindSecret only and reaches the steps of the task in memory; the audit details are limited to the members below.

func (s *Server) ldapSecretHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listLdapBindSecrets":            s.listLdapBindSecrets,
		"getLdapBindSecretStatus":        s.getLdapBindSecretStatus,
		"setLdapBindSecret":              s.setLdapBindSecret,
		"deleteLdapBindSecret":           s.deleteLdapBindSecret,
		"activateLdapBindSecret":         s.activateLdapBindSecret,
		"confirmLdapBindPasswordChanged": s.confirmLdapBindPasswordChanged,
	}
}

func secretIDOf(r *http.Request) (string, error) {
	id := r.PathValue("secretId")
	if !secretstore.ValidID(id) {
		return "", problem.Validation("The reference is invalid.", problem.FieldError{Field: "secretId", Message: "must be 1 to 64 letters, digits, - and _", Code: "invalid"})
	}
	return id, nil
}

func (s *Server) listLdapBindSecrets(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	out, err := o.ListLdapBindSecrets(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getLdapBindSecretStatus(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	id, err := secretIDOf(r)
	if err != nil {
		return err
	}
	out, err := o.GetLdapBindSecretStatus(r.Context(), id)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) setLdapBindSecret(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	id, err := secretIDOf(r)
	if err != nil {
		return err
	}
	var req api.LdapBindSecretWriteRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	t, err := o.StageLdapBindSecret(r.Context(), c.session.Username, id, req)
	if err != nil {
		return s.secretProblem(r, err)
	}
	// the audit record: the reference, the generation (the task input has it), the digest of the tuple and the acknowledgement; never the value
	c.addDetails(map[string]any{"taskId": t.ID, "generation": ops.TaskGeneration(t), "secretId": id, "acknowledged": req.AcknowledgeClearPassword, "tupleDigest": o.SecretTupleDigest(req, id), "servers": len(req.Servers)})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) activateLdapBindSecret(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	id, err := secretIDOf(r)
	if err != nil {
		return err
	}
	var req api.LdapBindSecretActivationRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	t, err := o.ActivateLdapBindSecret(r.Context(), c.session.Username, id, req.Generation)
	if err != nil {
		return s.secretProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "generation": ops.TaskGeneration(t), "secretId": id})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) deleteLdapBindSecret(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	id, err := secretIDOf(r)
	if err != nil {
		return err
	}
	t, err := o.DeleteLdapBindSecret(r.Context(), c.session.Username, id)
	if err != nil {
		return s.secretProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "secretId": id})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) confirmLdapBindPasswordChanged(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	id, err := secretIDOf(r)
	if err != nil {
		return err
	}
	var req api.LdapBindPasswordConfirmation
	if hasBody(r) {
		if err := s.bodyClosed(w, r, &req); err != nil {
			return err
		}
	}
	server, err := optionalServerID(req.ServerID)
	if err != nil {
		return err
	}
	out, err := o.ConfirmLdapBindPasswordChanged(r.Context(), id, server)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"secretId": id, "servers": out.Cleared})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// secretProblem maps what the engine answers (a second task of the reference is 409 operation_in_progress) and leaves a problem as it is.
func (s *Server) secretProblem(r *http.Request, err error) error {
	var p *problem.Problem
	if errors.As(err, &p) {
		return p
	}
	return s.taskProblem(r, err)
}
