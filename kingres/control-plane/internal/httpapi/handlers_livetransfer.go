// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// The live transfer of a database (contract 0.49.0, phase 24). This file has the connections to other servers.

// tagLiveTransfer is the tag of the operations of the live transfer.
const tagLiveTransfer = "LiveTransfer"

func liveOp(op contract.Operation) bool { return op.Tag == tagLiveTransfer }

// liveEnabled is the guard of the switch liveTransfer.enabled (rule R1), run by the server that runs the operation, the leader: while it is
// off every operation of the tag answers 403 live_transfer_disabled, and a switch that cannot be read refuses and never lets one through.
func (s *Server) liveEnabled(c *call, r *http.Request) *problem.Problem {
	if !liveOp(c.op) {
		return nil
	}
	cs, err := s.deps.Store.ClusterSettings(r.Context())
	if err != nil {
		s.log.Error("reading the live transfer setting", "request_id", stateOf(r).id, "error", err)
		return problem.New(problem.ServiceUnavailable, "The live transfer setting cannot be read right now.").WithRetryAfter(5)
	}
	if cs.LiveTransfer == nil || !cs.LiveTransfer.Enabled {
		return problem.New(problem.LiveTransferDisabled, "An administrator must turn on liveTransfer.enabled in the cluster settings.")
	}
	return nil
}

func (s *Server) liveHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listTransferConnections":  s.listTransferConnections,
		"createTransferConnection": s.createTransferConnection,
		"getTransferConnection":    s.getTransferConnection,
		"updateTransferConnection": s.updateTransferConnection,
		"deleteTransferConnection": s.deleteTransferConnection,
		"testTransferConnection":   s.testTransferConnection,
	}
}

// clusterAddrs lists the addresses of the servers of this cluster for the address rule: a server that is an address is taken as it is, a
// name is resolved, and a name that does not resolve adds nothing. A catalog that cannot be read is an error, and the rule refuses.
func (s *Server) clusterAddrs(ctx context.Context) ([]netip.Addr, error) {
	servers, err := s.deps.Store.Servers(ctx)
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, sv := range servers {
		for _, h := range []string{sv.ID, sv.Hostname, sv.Address} {
			if host, _, err := net.SplitHostPort(h); err == nil {
				h = host
			}
			if h == "" {
				continue
			}
			if a, err := netip.ParseAddr(h); err == nil {
				out = append(out, a)
				continue
			}
			if as, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h); err == nil {
				out = append(out, as...)
			}
		}
	}
	return out, nil
}

// liveConnections is the service of the records of the connections on the system database of this cluster. The credential store is the
// one that the process was given (nil: none, so nothing can be saved and the switch cannot go on).
func (s *Server) liveConnections() (*transferconn.Service, error) {
	o, err := s.needOps()
	if err != nil {
		return nil, err
	}
	var store transferconn.SecretStore = transferconn.NoStore{}
	if s.deps.LiveSecrets != nil {
		store = s.deps.LiveSecrets
	}
	return connectionService(livetransfer.Records{Run: o.SystemTx}, store, s.clusterAddrs), nil
}

// connectionService builds the service of the connections: the records, the credential store and the guard of the address rule, and the check that tries a changed
// login on the other server before it replaces a working one (design 8.1 step 2 of the credential store).
func connectionService(records livetransfer.Records, store transferconn.SecretStore, addrs func(context.Context) ([]netip.Addr, error)) *transferconn.Service {
	guard := &transferconn.Guard{ClusterAddrs: addrs}
	return &transferconn.Service{Records: records, Store: store, Guard: guard, Pending: livetransfer.SecretPending{Records: records}, Check: transferconn.ProbeCheck(guard, 10*time.Second)}
}

func connectionID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("connectionId"), 10, 64)
	if err != nil || id < 1 {
		return 0, problem.New(problem.NotFound, "There is no such connection.")
	}
	return id, nil
}

func connectionOf(c transferconn.Connection) api.TransferConnection {
	out := api.TransferConnection{ConnectionID: c.ID, Name: c.Name, Purpose: c.Purpose, SingleUse: c.SingleUse, Host: c.Host, Port: c.Port, DatabaseName: c.Database,
		UserName: c.User, SSLMode: c.SSLMode, HasPassword: c.HasPassword, HasClientCertificate: c.HasClientCertificate, CreatedBy: c.CreatedBy, CreatedAt: c.CreatedAt}
	if c.RootCertificateDigest != "" {
		d := c.RootCertificateDigest
		out.RootCertificateDigest = &d
	}
	if c.LastTestAt != nil && c.LastTestCode != nil {
		out.LastTest = &struct {
			At            time.Time `json:"at"`
			Code          string    `json:"code"`
			ServerVersion *int      `json:"serverVersion"`
		}{At: *c.LastTestAt, Code: *c.LastTestCode, ServerVersion: c.LastTestVersion}
	}
	return out
}

// decodeStrict reads the body as one JSON object into v and refuses a member that v does not have. The secrets in it never reach a log or
// an error: a body that does not parse is answered with a fixed text.
func (s *Server) decodeStrict(w http.ResponseWriter, r *http.Request, v any) error {
	raw, err := s.bodyObject(w, r)
	if err != nil {
		return err
	}
	// bodyObject has the members; marshal them back so that the unknown ones can be refused by name.
	b, _ := json.Marshal(raw)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return problem.New(problem.BadRequest, "The request body does not match the schema of the request.")
	}
	return nil
}

func (s *Server) actor(ctx context.Context, c *call) (transferconn.Actor, error) {
	o, err := s.needOps()
	if err != nil {
		return transferconn.Actor{}, err
	}
	oid, err := o.RoleOID(ctx, c.session.Username)
	if err != nil {
		return transferconn.Actor{}, err
	}
	return transferconn.Actor{Name: c.session.Username, OID: oid}, nil
}

func secretsOf(pairs map[string]string) transferconn.Secrets {
	out := transferconn.Secrets{}
	for k, v := range pairs {
		if v != "" {
			out[k] = []byte(v)
		}
	}
	return out
}

func (s *Server) listTransferConnections(c *call, w http.ResponseWriter, r *http.Request) error {
	svc, err := s.liveConnections()
	if err != nil {
		return err
	}
	list, err := svc.List(r.Context())
	if err != nil {
		return err
	}
	out := api.TransferConnectionList{Items: []api.TransferConnection{}}
	for _, x := range list {
		out.Items = append(out.Items, connectionOf(x))
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getTransferConnection(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := connectionID(r)
	if err != nil {
		return err
	}
	svc, err := s.liveConnections()
	if err != nil {
		return err
	}
	x, err := svc.Get(r.Context(), id)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, connectionOf(x))
	return nil
}

func (s *Server) createTransferConnection(c *call, w http.ResponseWriter, r *http.Request) error {
	var req api.TransferConnectionCreate
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	svc, err := s.liveConnections()
	if err != nil {
		return err
	}
	by, err := s.actor(r.Context(), c)
	if err != nil {
		return err
	}
	// The names of the request are in the audit event even when the create is refused (no secret among them).
	c.addDetails(map[string]any{"name": req.Name, "purpose": req.Purpose, "host": req.Host, "port": req.Port})
	x, err := svc.Create(r.Context(), by, transferconn.Input{Name: req.Name, Purpose: req.Purpose, SingleUse: req.SingleUse, Host: req.Host, Port: req.Port,
		Database: req.DatabaseName, User: req.UserName, SSLMode: req.SSLMode, Secrets: secretsOf(map[string]string{transferconn.SecretPassword: req.Password,
			transferconn.SecretClientKey: req.ClientKey, transferconn.SecretClientCertificate: req.ClientCertificate, transferconn.SecretRootCertificate: req.RootCertificate})})
	if err != nil {
		return err
	}
	// The audit event names the connection and the host, never a secret.
	c.addDetails(map[string]any{"connectionId": x.ID, "name": x.Name, "purpose": x.Purpose, "host": x.Host, "port": x.Port})
	s.writeJSON(w, r, http.StatusCreated, connectionOf(x))
	return nil
}

func (s *Server) updateTransferConnection(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := connectionID(r)
	if err != nil {
		return err
	}
	var req api.TransferConnectionUpdate
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	// A member that is present and empty is a mistake, not an absent member: the service reads "" and 0 as absent.
	var errs []problem.FieldError
	for name, p := range map[string]*string{"host": req.Host, "databaseName": req.DatabaseName, "userName": req.UserName, "sslmode": req.SSLMode} {
		if p != nil && *p == "" {
			errs = append(errs, problem.FieldError{Field: "/" + name, Message: "must not be empty", Code: "required"})
		}
	}
	if req.Port != nil && (*req.Port < 1 || *req.Port > 65535) {
		errs = append(errs, problem.FieldError{Field: "/port", Message: "must be 1 to 65535", Code: "out_of_range"})
	}
	if len(errs) > 0 {
		return problem.Validation("The connection is not valid.", errs...)
	}
	in := transferconn.Input{Secrets: transferconn.Secrets{}}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	in.Host, in.Database, in.User, in.SSLMode = str(req.Host), str(req.DatabaseName), str(req.UserName), str(req.SSLMode)
	if req.Port != nil {
		in.Port = *req.Port
	}
	for k, p := range map[string]*string{transferconn.SecretPassword: req.Password, transferconn.SecretClientKey: req.ClientKey,
		transferconn.SecretClientCertificate: req.ClientCertificate, transferconn.SecretRootCertificate: req.RootCertificate} {
		if p != nil {
			in.Secrets[k] = []byte(*p) // an empty string is given and refused by the validation, never dropped
		}
	}
	svc, err := s.liveConnections()
	if err != nil {
		return err
	}
	by, err := s.actor(r.Context(), c)
	if err != nil {
		return err
	}
	in.Actor = by.Name
	x, changed, err := svc.Update(r.Context(), id, in)
	if err != nil {
		return err
	}
	// The audit event names what changed and never the values: a host or a user is not a secret, but the log is not the place for them.
	c.addDetails(map[string]any{"connectionId": x.ID, "name": x.Name, "changed": []string(changed)})
	s.writeJSON(w, r, http.StatusOK, connectionOf(x))
	return nil
}

func (s *Server) deleteTransferConnection(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := connectionID(r)
	if err != nil {
		return err
	}
	svc, err := s.liveConnections()
	if err != nil {
		return err
	}
	if err := svc.Delete(r.Context(), id); err != nil {
		return err
	}
	c.addDetails(map[string]any{"connectionId": id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) testTransferConnection(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := connectionID(r)
	if err != nil {
		return err
	}
	svc, err := s.liveConnections()
	if err != nil {
		return err
	}
	timeout := 10 * time.Second
	if cs, err := s.deps.Store.ClusterSettings(r.Context()); err == nil && cs.LiveTransfer != nil {
		timeout = time.Duration(cs.LiveTransfer.ConnectTimeoutSeconds) * time.Second
	}
	res, err := svc.Test(r.Context(), id, timeout)
	if err != nil {
		return err
	}
	out := api.ConnectionTest{Code: res.Code, Checks: []struct {
		Name string `json:"name"`
		OK   bool   `json:"ok"`
	}{}}
	if res.Version > 0 {
		v := res.Version
		out.ServerVersion = &v
	}
	for _, ch := range res.Checks {
		out.Checks = append(out.Checks, struct {
			Name string `json:"name"`
			OK   bool   `json:"ok"`
		}{Name: ch.Name, OK: ch.OK})
	}
	c.addDetails(map[string]any{"connectionId": id, "code": res.Code})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
