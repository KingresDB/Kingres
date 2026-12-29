// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcruntime"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

// Change data capture over REST (contract 0.56.0, phase 25, design section 16). The records are read and written here through internal/cdcstore, the secrets of a source through
// internal/cdcsource. The operations that start work (the tasks of design section 18) go through Deps.Cdc; a build without it answers 503 runner_unavailable and changes nothing.

// tagCdc is the tag of the operations of change data capture.
const tagCdc = "Cdc"

// CdcRuntime is what the operations that start a task, and the report of the servers, need from the code that owns the tasks and the keeper (phase 25, design section 18).
type CdcRuntime interface {
	// Start creates the task kind (cdc.preflight and the others) for the mirror, with the request in its input (never a secret), and returns it. The runtime checks what the
	// state of the mirror allows and answers a *problem.Problem for a refusal.
	Start(ctx context.Context, kind string, mirrorID int64, by cdcstore.Actor, input map[string]any) (task.Task, error)
	// Servers reports, per server, what it can run (the package, the drivers, the runners).
	Servers(ctx context.Context) ([]api.CdcServer, error)
	// TestSource runs the checks of a source and returns them; the code is "ok" or the first check that failed.
	TestSource(ctx context.Context, src cdcstore.Source) (api.CdcSourceTest, error)
	// RequireCapability refuses a source kind that needs the package of change data capture while a server lacks it (422 package_missing); a postgres source needs none.
	RequireCapability(ctx context.Context, sourceKind string) error
	// RequireHost refuses a source kind that needs a runner where none can run (422 not_available_in_container: a cluster of the Kubernetes chart or operator without the sidecar) or where the
	// runner has no memory for one more (503 runner_memory_unavailable); a postgres source is never refused. Asked where a mirror is started and a source is tested.
	RequireHost(ctx context.Context, sourceKind string, runnerRunning bool) error
	// KeyRefusals returns the tables of a PostgreSQL source (by "schema.table", with their insertOnly) that cannot be mirrored because of their key; empty when the source cannot be read now.
	KeyRefusals(ctx context.Context, sourceID int64, insertOnly map[string]bool) []cdcnative.TableRefusal
	// CheckStart makes the check of the start in the request: 409 preflight_stale, 422 preflight_failed (with the blockers) or ack_required (with every open acknowledgement).
	CheckStart(ctx context.Context, mirrorID int64, req map[string]any) error
}

func cdcOp(op contract.Operation) bool { return op.Tag == tagCdc }

// cdcEnabled is the guard of the switch cdc.enabled (rule C1), run by the server that runs the operation, the leader: while it is off every operation of the tag answers 403
// cdc_disabled, and a switch that cannot be read refuses and never lets one through.
func (s *Server) cdcEnabled(c *call, r *http.Request) *problem.Problem {
	if !cdcOp(c.op) {
		return nil
	}
	cs, err := s.deps.Store.ClusterSettings(r.Context())
	if err != nil {
		s.log.Error("reading the cdc setting", "request_id", stateOf(r).id, "error", err)
		return problem.New(problem.ServiceUnavailable, "The change data capture setting cannot be read right now.").WithRetryAfter(5)
	}
	if on, _ := cs.Cdc["enabled"].(bool); !on {
		return problem.New(problem.CdcDisabled, "An administrator must turn on cdc.enabled in the cluster settings.")
	}
	return nil
}

func (s *Server) cdcHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listCdcSources": s.listCdcSources, "createCdcSource": s.createCdcSource, "getCdcSource": s.getCdcSource, "updateCdcSource": s.updateCdcSource,
		"deleteCdcSource": s.deleteCdcSource, "testCdcSource": s.testCdcSource,
		"listCdcMirrors": s.listCdcMirrors, "createCdcMirror": s.createCdcMirror, "getCdcMirror": s.getCdcMirror, "updateCdcMirror": s.updateCdcMirror,
		"deleteCdcMirror": s.cdcTask("cdc.abandon", nil, cdcmirror.ReqDelete), "updateCdcMirrorSettings": s.updateCdcMirrorSettings,
		"preflightCdcMirror": s.cdcTask("cdc.preflight", nil, cdcmirror.ReqPreflight), "startCdcMirror": s.startCdcMirror,
		"pauseCdcMirror": s.pauseCdcMirror, "resumeCdcMirror": s.resumeCdcMirror, "stopCdcMirror": s.stopCdcMirror, "resnapshotCdcMirror": s.resnapshotCdcMirror,
		"listCdcMirrorTables": s.listCdcMirrorTables, "retryCdcTable": s.retryCdcTable, "excludeCdcTable": s.excludeCdcTable, "applyCdcTruncate": s.applyCdcTruncate,
		"listCdcMirrorEvents": s.listCdcMirrorEvents, "repairCdcMirrorGuard": s.repairCdcMirrorGuard,
		"resumeCdcMirrorAfterRestore": s.cdcTask("cdc.resumeAfterRestore", nil, ""), "releaseCdcMirrorTables": s.releaseCdcMirrorTables,
		"listCdcServers": s.listCdcServers, "confirmCdcDriver": s.confirmCdcDriver,
		"planCdcCutover": s.cdcTask("cdc.cutover.plan", nil, ""), "cutoverCdcMirror": s.cutoverCdcMirror, "getCdcCutover": s.getCdcCutover,
		"finishCdcMirror": s.finishCdcMirror, "cancelCdcCutover": s.cdcTask("cdc.cutover.cancel", nil, ""),
	}
}

// ------------------------------------------------------------------ the records and the sources

func (s *Server) cdcRecords() (cdcstore.Records, error) {
	if s.deps.CdcRecords.Run != nil {
		return s.deps.CdcRecords, nil
	}
	o, err := s.needOps()
	if err != nil {
		return cdcstore.Records{}, err
	}
	return cdcstore.Records{Run: o.SystemTx}, nil
}

// cdcSources builds the service of the sources over the records and the credential store that this process was given (none: a login cannot be saved).
func (s *Server) cdcSources() (*cdcsource.Service, error) {
	o, err := s.needOps()
	if err != nil {
		return nil, err
	}
	rec := cdcstore.Records{Run: o.SystemTx}
	svc := &cdcsource.Service{Records: rec, Pending: cdcsource.Pending{Records: rec}, Guard: &transferconn.Guard{ClusterAddrs: s.clusterAddrs}}
	if o.Creds != nil {
		cs := transferconn.NewCredStore(o.Creds)
		svc.Vault = o.Creds
		svc.Local = o.Creds.Local
		svc.NotReady = cs.NotReady
	}
	if s.deps.CdcSources != nil {
		return s.deps.CdcSources(svc), nil
	}
	return svc, nil
}

func (s *Server) cdcActor(ctx context.Context, c *call) (cdcstore.Actor, error) {
	a, err := s.actor(ctx, c)
	return cdcstore.Actor{Name: a.Name, OID: a.OID}, err
}

func sourceID(r *http.Request) (int64, error) {
	pp := newParams(r)
	id := pp.pathInt64("sourceId")
	if p := pp.err(); p != nil {
		return 0, p
	}
	return id, nil
}

func mirrorID(r *http.Request) (int64, error) {
	pp := newParams(r)
	id := pp.pathInt64("mirrorId")
	if p := pp.err(); p != nil {
		return 0, p
	}
	return id, nil
}

func strOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func cdcSourceOf(x cdcstore.Source) api.CdcSource {
	out := api.CdcSource{SourceID: x.ID, Name: x.Name, Kind: x.Kind, Host: x.Host, Port: x.Port, DatabaseName: x.Database, Container: strOrNil(x.Container), Instance: strOrNil(x.Instance),
		UserName: x.User, SSLMode: x.SSLMode, CADigest: strOrNil(x.CADigest), HasPassword: x.HasSecret, CreatedBy: x.CreatedBy, CreatedAt: x.CreatedAt}
	if x.LastTestAt != nil && x.LastTestCode != "" {
		out.LastTest = &struct {
			At            time.Time `json:"at"`
			Code          string    `json:"code"`
			ServerVersion *string   `json:"serverVersion"`
		}{At: *x.LastTestAt, Code: x.LastTestCode, ServerVersion: strOrNil(x.LastTestVersion)}
	}
	return out
}

func (s *Server) listCdcSources(c *call, w http.ResponseWriter, r *http.Request) error {
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	list, err := rec.ListSources(r.Context())
	if err != nil {
		return cdcsource.Problem(err)
	}
	out := api.CdcSourceList{Items: []api.CdcSource{}}
	for _, x := range list {
		out.Items = append(out.Items, cdcSourceOf(x))
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getCdcSource(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := sourceID(r)
	if err != nil {
		return err
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	x, err := rec.GetSource(r.Context(), id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	s.writeJSON(w, r, http.StatusOK, cdcSourceOf(x))
	return nil
}

func cdcSecrets(pairs map[string]string) cdcsource.Secrets {
	out := cdcsource.Secrets{}
	for k, v := range pairs {
		if v != "" {
			out[k] = []byte(v)
		}
	}
	return out
}

func (s *Server) createCdcSource(c *call, w http.ResponseWriter, r *http.Request) error {
	var req api.CdcSourceCreate
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	svc, err := s.cdcSources()
	if err != nil {
		return err
	}
	by, err := s.cdcActor(r.Context(), c)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"name": req.Name, "kind": req.Kind, "host": req.Host, "port": req.Port})
	x, err := svc.Create(r.Context(), by, cdcsource.Input{SourceInput: cdcstore.SourceInput{Name: req.Name, Kind: req.Kind, Host: req.Host, Port: req.Port, Database: req.DatabaseName,
		Container: req.Container, Instance: req.Instance, User: req.UserName, SSLMode: req.SSLMode}, Secrets: cdcSecrets(map[string]string{cdcsource.SecretPassword: req.Password,
		cdcsource.SecretClientKey: req.ClientKey, cdcsource.SecretClientCert: req.ClientCertificate, cdcsource.SecretRootCertificate: req.RootCertificate})})
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"sourceId": x.ID, "name": x.Name, "kind": x.Kind, "host": x.Host, "port": x.Port})
	s.writeJSON(w, r, http.StatusCreated, cdcSourceOf(x))
	return nil
}

func (s *Server) updateCdcSource(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := sourceID(r)
	if err != nil {
		return err
	}
	var req api.CdcSourceUpdate
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if (api.CdcSourceUpdate{}) == req {
		return problem.Validation("The source is not valid.", problem.FieldError{Field: "", Message: "must have at least one member", Code: "min_properties"})
	}
	var errs []problem.FieldError
	for name, p := range map[string]*string{"kind": req.Kind, "host": req.Host, "databaseName": req.DatabaseName, "userName": req.UserName, "sslmode": req.SSLMode} {
		if p != nil && *p == "" {
			errs = append(errs, problem.FieldError{Field: "/" + name, Message: "must not be empty", Code: "required"})
		}
	}
	if req.Port != nil && (*req.Port < 1 || *req.Port > 65535) {
		errs = append(errs, problem.FieldError{Field: "/port", Message: "must be 1 to 65535", Code: "out_of_range"})
	}
	if len(errs) > 0 {
		return problem.Validation("The source is not valid.", errs...)
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	in := cdcsource.Input{SourceInput: cdcstore.SourceInput{Kind: str(req.Kind), Host: str(req.Host), Database: str(req.DatabaseName), Container: str(req.Container), Instance: str(req.Instance),
		User: str(req.UserName), SSLMode: str(req.SSLMode)}, Secrets: cdcsource.Secrets{}}
	if req.Port != nil {
		in.Port = *req.Port
	}
	for k, p := range map[string]*string{cdcsource.SecretPassword: req.Password, cdcsource.SecretClientKey: req.ClientKey, cdcsource.SecretClientCert: req.ClientCertificate,
		cdcsource.SecretRootCertificate: req.RootCertificate} {
		if p != nil {
			if *p == "" {
				return problem.Validation("The source is not valid.", problem.FieldError{Field: "/" + k, Message: "must not be empty", Code: "required"})
			}
			in.Secrets[k] = []byte(*p)
		}
	}
	svc, err := s.cdcSources()
	if err != nil {
		return err
	}
	x, changed, err := svc.Update(r.Context(), id, in)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"sourceId": x.ID, "name": x.Name, "changed": []string(changed)})
	s.writeJSON(w, r, http.StatusOK, cdcSourceOf(x))
	return nil
}

func (s *Server) deleteCdcSource(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := sourceID(r)
	if err != nil {
		return err
	}
	svc, err := s.cdcSources()
	if err != nil {
		return err
	}
	if err := svc.Delete(r.Context(), id); err != nil {
		return err
	}
	c.addDetails(map[string]any{"sourceId": id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) testCdcSource(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := sourceID(r)
	if err != nil {
		return err
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	src, err := rec.GetSource(r.Context(), id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	var res api.CdcSourceTest
	if s.deps.Cdc != nil {
		if err := s.deps.Cdc.RequireHost(r.Context(), src.Kind, false); err != nil {
			return err
		}
		res, err = s.deps.Cdc.TestSource(r.Context(), src)
		if err != nil {
			return err
		}
	} else {
		// without a runner only the checks the leader can make by itself are made: the address rule, and the answer says the rest was not run
		res = api.CdcSourceTest{Code: string(problem.RunnerUnavailable), Checks: []api.CdcSourceCheck{{Name: "runner", OK: false}}}
		if svc, e := s.cdcSources(); e == nil && svc.Guard != nil {
			_, gerr := svc.Guard.Check(r.Context(), src.Host)
			res.Checks = append([]api.CdcSourceCheck{{Name: "address", OK: gerr == nil}}, res.Checks...)
			if gerr != nil {
				res.Code = "address"
			}
		}
	}
	if res.Checks == nil {
		res.Checks = []api.CdcSourceCheck{}
	}
	ver := ""
	if res.ServerVersion != nil {
		ver = *res.ServerVersion
	}
	if err := rec.RecordSourceTest(r.Context(), id, res.Code, ver); err != nil {
		return cdcsource.Problem(err)
	}
	c.addDetails(map[string]any{"sourceId": id, "code": res.Code})
	s.writeJSON(w, r, http.StatusOK, res)
	return nil
}

// ------------------------------------------------------------------ the mirrors

func cdcMirrorOf(m cdcstore.Mirror, sum cdcstore.TableSummary) api.CdcMirror {
	opts := map[string]any{}
	_ = json.Unmarshal(m.Options, &opts)
	by := sum.ByState
	if by == nil {
		by = map[string]int{}
	}
	out := api.CdcMirror{MirrorID: m.ID, Name: m.Name, SourceID: m.SourceID, DatabaseName: m.Database, State: m.State, StateDetail: strOrNil(m.StateDetail), NameCase: m.NameCase,
		OnTruncate: m.OnTruncate, OnBlockedTable: m.OnBlockedTable, SnapshotMode: m.SnapshotMode, Options: opts, Tables: api.CdcTables{Total: sum.Total, ByState: by},
		Preflight: m.Preflight, CreatedBy: m.CreatedBy, CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, StartedAt: m.StartedAt, StoppedAt: m.StoppedAt}
	// the lag and the position come from the summary that the keeper writes at each pass (the progress member); a mirror without one shows null, never zero
	var prog struct {
		LagSeconds *float64 `json:"lagSeconds"`
		Position   *string  `json:"position"`
	}
	if len(m.Progress) > 0 && json.Unmarshal(m.Progress, &prog) == nil {
		out.LagSeconds, out.Position = prog.LagSeconds, prog.Position
	}
	return out
}

func (s *Server) cdcMirrorView(ctx context.Context, rec cdcstore.Records, m cdcstore.Mirror) (api.CdcMirror, error) {
	sums, err := rec.TableSummaries(ctx)
	if err != nil {
		return api.CdcMirror{}, err
	}
	return cdcMirrorOf(m, sums[m.ID]), nil
}

func (s *Server) listCdcMirrors(c *call, w http.ResponseWriter, r *http.Request) error {
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	list, err := rec.ListMirrors(r.Context())
	if err != nil {
		return cdcsource.Problem(err)
	}
	sums, err := rec.TableSummaries(r.Context())
	if err != nil {
		return err
	}
	out := api.CdcMirrorList{Items: []api.CdcMirror{}}
	for _, m := range list {
		out.Items = append(out.Items, cdcMirrorOf(m, sums[m.ID]))
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	m, err := rec.GetMirror(r.Context(), id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	v, err := s.cdcMirrorView(r.Context(), rec, m)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func tableInputs(in []api.CdcMirrorTableSpec, nameCase string) ([]cdcstore.TableInput, error) {
	var errs []problem.FieldError
	out := make([]cdcstore.TableInput, 0, len(in))
	for i, t := range in {
		kind := t.Kind
		if kind == "" {
			kind = "local"
		}
		ts, tt := t.TargetSchema, t.TargetTable
		fold := func(s string) string {
			if nameCase == "exact" {
				return s
			}
			return strings.ToLower(s)
		}
		if ts == "" {
			ts = fold(t.SourceSchema)
		}
		if tt == "" {
			tt = fold(t.SourceTable)
		}
		if reservedTargetSchema(ts) {
			errs = append(errs, problem.FieldError{Field: "/tables/" + strconv.Itoa(i) + "/targetSchema", Message: "the schema " + ts + " is one of the cluster's own (kingres, kingres_*, pg_*, information_schema): name another target schema", Code: "reserved_name"})
		}
		if t.OnTruncate != "" && t.OnTruncate != "inherit" && t.OnTruncate != "block" && t.OnTruncate != "apply" {
			errs = append(errs, problem.FieldError{Field: "/tables/" + strconv.Itoa(i) + "/onTruncate", Message: "must be inherit, block or apply", Code: "unknown_value"})
		}
		var dist json.RawMessage
		if len(t.Distribution) > 0 {
			dist, _ = json.Marshal(t.Distribution)
		}
		out = append(out, cdcstore.TableInput{SourceSchema: t.SourceSchema, SourceTable: t.SourceTable, TargetSchema: ts, TargetTable: tt, Kind: kind, Distribution: dist, InsertOnly: t.InsertOnly})
	}
	if len(errs) > 0 {
		return nil, problem.Validation("The tables are not valid.", errs...)
	}
	return out, nil
}

// validateMirrorCreate checks the members of CdcMirrorCreate that have a pattern or a length in the contract, so a name the table of mirrors would refuse
// with its CHECK is answered with a 400 and the member's pointer instead of a 500.
func validateMirrorCreate(req api.CdcMirrorCreate) []problem.FieldError {
	var errs []problem.FieldError
	if !cdcstore.NameRE.MatchString(req.Name) {
		errs = append(errs, problem.FieldError{Field: "/name", Message: "must match ^[a-z0-9][a-z0-9_-]{0,62}$", Code: "pattern"})
	}
	if n := utf8.RuneCountInString(req.DatabaseName); n < 1 || n > 63 {
		errs = append(errs, problem.FieldError{Field: "/databaseName", Message: "must be 1 to 63 characters", Code: "out_of_range"})
	}
	for i, t := range req.Tables {
		switch t.Kind {
		case "", "distributed", "reference", "local", "schema":
		default:
			errs = append(errs, problem.FieldError{Field: "/tables/" + strconv.Itoa(i) + "/kind", Message: "must be distributed, reference, local or schema", Code: "unknown_value"})
		}
	}
	return errs
}

func (s *Server) createCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	var req api.CdcMirrorCreate
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if errs := validateMirrorCreate(req); len(errs) > 0 {
		return problem.Validation("The mirror is not valid.", errs...)
	}
	c.addDetails(map[string]any{"name": req.Name, "sourceId": req.SourceID, "databaseName": req.DatabaseName})
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	if err := s.requireCdcCapability(r.Context(), rec, req.SourceID); err != nil {
		return err
	}
	by, err := s.cdcActor(r.Context(), c)
	if err != nil {
		return err
	}
	tabs, err := tableInputs(req.Tables, req.NameCase)
	if err != nil {
		return err
	}
	if err := s.checkMirrorOptions(r.Context(), rec, req.SourceID, req.Options); err != nil {
		return err
	}
	if err := s.checkTableKeys(r.Context(), req.SourceID, req.Tables); err != nil {
		return err
	}
	var opts json.RawMessage
	if len(req.Options) > 0 {
		opts, _ = json.Marshal(req.Options)
	}
	m, err := rec.CreateMirror(r.Context(), cdcstore.MirrorInput{Name: req.Name, SourceID: req.SourceID, Database: req.DatabaseName, NameCase: req.NameCase, OnTruncate: req.OnTruncate,
		OnBlockedTable: req.OnBlockedTable, SnapshotMode: req.SnapshotMode, Options: opts}, by)
	if err != nil {
		return cdcsource.Problem(err)
	}
	if len(tabs) > 0 {
		if err := rec.AddTables(r.Context(), m.ID, tabs); err != nil {
			// the mirror is a draft with no table: the record is removed again, so a refused table list leaves nothing
			_ = rec.DeleteMirror(r.Context(), m.ID)
			return cdcsource.Problem(err)
		}
		for i, t := range req.Tables {
			if t.OnTruncate != "" && t.OnTruncate != "inherit" {
				if _, _, err := rec.UpdateSettingsBy(r.Context(), m.ID, "", []cdcstore.TableSettings{{Schema: t.SourceSchema, Table: t.SourceTable, OnTruncate: t.OnTruncate}}, by.Name); err != nil {
					_ = rec.DeleteMirror(r.Context(), m.ID)
					return cdcsource.Problem(err)
				}
				_ = i
			}
		}
	}
	c.addDetails(map[string]any{"mirrorId": m.ID})
	v, err := s.cdcMirrorView(r.Context(), rec, m)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusCreated, v)
	return nil
}

func (s *Server) updateCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	var req api.CdcMirrorUpdate
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	in := cdcstore.MirrorUpdate{NameCase: req.NameCase, OnBlockedTable: req.OnBlockedTable, SnapshotMode: req.SnapshotMode}
	if len(req.Options) > 0 {
		in.Options, _ = json.Marshal(req.Options)
	}
	cur, err := rec.GetMirror(r.Context(), id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	if err := s.checkMirrorOptions(r.Context(), rec, cur.SourceID, req.Options); err != nil {
		return err
	}
	var tabs []cdcstore.TableInput
	if req.Tables != nil {
		nc := cur.NameCase
		if req.NameCase != nil {
			nc = *req.NameCase
		}
		// before the source is asked: the tables of a mirror that runs are not replaced
		if st := cdcmirror.State(cur.State); !cdcmirror.OtherSettingsApplicable(st) || st == cdcmirror.Paused {
			return problem.New(problem.MirrorActive, "The tables of a "+cur.State+" mirror cannot be replaced.")
		}
		if tabs, err = tableInputs(*req.Tables, nc); err != nil {
			return err
		}
		if err := s.checkTableKeys(r.Context(), cur.SourceID, *req.Tables); err != nil {
			return err
		}
	}
	m, err := rec.UpdateMirror(r.Context(), id, in)
	if err != nil {
		return cdcsource.Problem(err)
	}
	if req.Tables != nil {
		if err := rec.AddTables(r.Context(), id, tabs); err != nil {
			return cdcsource.Problem(err)
		}
	}
	c.addDetails(map[string]any{"mirrorId": id})
	v, err := s.cdcMirrorView(r.Context(), rec, m)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) updateCdcMirrorSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	var req api.CdcMirrorSettingsUpdate
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if req.OnTruncate == nil && req.Tables == nil {
		return problem.Validation("The settings are not valid.", problem.FieldError{Field: "/", Message: "at least one property is required", Code: "required"})
	}
	if req.OnTruncate != nil && *req.OnTruncate != "block" && *req.OnTruncate != "apply" {
		return problem.Validation("The settings are not valid.", problem.FieldError{Field: "/onTruncate", Message: "must be block or apply", Code: "unknown_value"})
	}
	var ts []cdcstore.TableSettings
	if req.Tables != nil {
		for i, t := range *req.Tables {
			if t.OnTruncate != "inherit" && t.OnTruncate != "block" && t.OnTruncate != "apply" {
				return problem.Validation("The settings are not valid.", problem.FieldError{Field: "/tables/" + strconv.Itoa(i) + "/onTruncate", Message: "must be inherit, block or apply", Code: "unknown_value"})
			}
			ts = append(ts, cdcstore.TableSettings{Schema: t.Schema, Table: t.Table, OnTruncate: t.OnTruncate})
		}
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	ot := ""
	if req.OnTruncate != nil {
		ot = *req.OnTruncate
	}
	m, changes, err := rec.UpdateSettingsBy(r.Context(), id, ot, ts, c.session.Username)
	if err != nil {
		return cdcsource.Problem(err)
	}
	// the audit event names the mirror, each setting and its old and new value (design section 21; no secret is among them)
	list := make([]map[string]string, 0, len(changes))
	for _, ch := range changes {
		list = append(list, map[string]string{"scope": ch.Scope, "old": ch.Old, "new": ch.New})
	}
	c.addDetails(map[string]any{"mirrorId": id, "changes": list})
	tabs, err := rec.ListTables(r.Context(), id)
	if err != nil {
		return err
	}
	out := api.CdcMirrorSettings{OnTruncate: m.OnTruncate, Tables: []api.CdcTableTruncate{}}
	for _, t := range tabs {
		out.Tables = append(out.Tables, api.CdcTableTruncate{Schema: t.SourceSchema, Table: t.SourceTable, OnTruncate: t.OnTruncate})
	}
	if by, at, err := rec.LastSettingsChange(r.Context(), id); err == nil {
		out.ChangedBy, out.ChangedAt = strOrNil(by), at
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) pauseCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.cdcTransition(c, w, r, cdcmirror.ReqPause)
}

func (s *Server) resumeCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.cdcTransition(c, w, r, cdcmirror.ReqResume)
}

func (s *Server) cdcTransition(c *call, w http.ResponseWriter, r *http.Request, req cdcmirror.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	if req == cdcmirror.ReqResume {
		// a blocked table holds the mirror paused (decision P25-11): the check of the tables comes before the edge
		cur, err := rec.GetMirror(r.Context(), id)
		if err != nil {
			return cdcsource.Problem(err)
		}
		tabs, err := rec.ListTables(r.Context(), id)
		if err != nil {
			return err
		}
		var ts []cdcmirror.Table
		for _, t := range tabs {
			ts = append(ts, cdcmirror.Table{State: cdcmirror.TableState(t.State), OnTruncate: cdcmirror.OnTruncate(t.OnTruncate)})
		}
		if _, err := cdcmirror.ResumeCheck(cdcmirror.OnBlocked(cur.OnBlockedTable), ts); err != nil {
			return cdcsource.Problem(err)
		}
		// a resume restarts the runner: a driver whose digest changed waits for its acknowledgement (driver_changed, design section 12)
		if err := s.checkCdcDriver(r.Context(), rec, cur); err != nil {
			return err
		}
	}
	m, err := rec.Transition(r.Context(), id, req, "")
	if err != nil {
		return cdcsource.Problem(err)
	}
	c.addDetails(map[string]any{"mirrorId": id, "state": m.State})
	v, err := s.cdcMirrorView(r.Context(), rec, m)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

// ------------------------------------------------------------------ the tasks

// cdcTask is the handler of an operation with no body that starts a task of the kind; check is the request of the lifecycle that the state must allow (empty: the runtime checks).
func (s *Server) cdcTask(kind string, input func(*http.Request) map[string]any, check cdcmirror.Request) handlerFunc {
	return func(c *call, w http.ResponseWriter, r *http.Request) error {
		id, err := mirrorID(r)
		if err != nil {
			return err
		}
		var in map[string]any
		if input != nil {
			in = input(r)
		}
		return s.startCdcTask(c, w, r, kind, id, in, check)
	}
}

func (s *Server) startCdcTask(c *call, w http.ResponseWriter, r *http.Request, kind string, id int64, input map[string]any, check cdcmirror.Request) error {
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	m, err := rec.GetMirror(r.Context(), id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	if check != "" {
		if _, err := cdcmirror.Apply(cdcmirror.State(m.State), check); err != nil {
			return cdcsource.Problem(err)
		}
	}
	if s.deps.Cdc == nil {
		return problem.New(problem.RunnerUnavailable, "This build cannot run the tasks of a mirror.").WithRetryAfter(30)
	}
	by, err := s.cdcActor(r.Context(), c)
	if err != nil {
		return err
	}
	t, err := s.deps.Cdc.Start(r.Context(), kind, id, by, input)
	if err != nil {
		return cdcsource.Problem(err)
	}
	c.addDetails(map[string]any{"mirrorId": id, "taskId": t.ID, "kind": kind})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) startCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	cur, err := rec.GetMirror(r.Context(), id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	if s.deps.Cdc != nil {
		src, err := rec.GetSource(r.Context(), cur.SourceID)
		if err != nil {
			return cdcsource.Problem(err)
		}
		if err := s.deps.Cdc.RequireHost(r.Context(), src.Kind, cdcRunnerRunning(cur.State)); err != nil { // before the package: a cluster of the chart without the sidecar cannot be helped by installing a package
			return err
		}
	}
	if err := s.requireCdcCapability(r.Context(), rec, cur.SourceID); err != nil {
		return err
	}
	var req api.CdcMirrorStart
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if _, err := cdcmirror.Apply(cdcmirror.State(cur.State), cdcmirror.ReqStart); err != nil {
		return cdcsource.Problem(err)
	}
	in := map[string]any{"preflightDigest": req.PreflightDigest, "acknowledge": req.Acknowledge}
	if s.deps.Cdc != nil {
		if err := s.deps.Cdc.CheckStart(r.Context(), id, in); err != nil {
			return err
		}
	}
	if err := s.checkCdcDriver(r.Context(), rec, cur); err != nil {
		return err
	}
	return s.startCdcTask(c, w, r, "cdc.prepare", id, in, cdcmirror.ReqStart)
}

func (s *Server) stopCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	var req api.CdcMirrorStop
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if req.Tables != "keep" && req.Tables != "drop" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/tables", Message: "must be keep or drop", Code: "unknown_value"})
	}
	if req.Confirm != "stop the mirror" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/confirm", Message: `must be the text "stop the mirror"`, Code: "confirmation"})
	}
	return s.startCdcTask(c, w, r, "cdc.stop", id, map[string]any{"tables": req.Tables}, cdcmirror.ReqStop)
}

func (s *Server) resnapshotCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	var req api.CdcMirrorResnapshot
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if req.Confirm != "copy the tables again" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/confirm", Message: `must be the text "copy the tables again"`, Code: "confirmation"})
	}
	have := map[string]bool{}
	for _, a := range req.Acknowledge {
		have[a] = true
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	if err := cdcCopyAgainRefusal(r.Context(), rec, id); err != nil {
		return err
	}
	tabs, err := rec.ListTables(r.Context(), id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	want := map[string]bool{}
	for _, t := range req.Tables {
		want[t] = true
	}
	for _, t := range tabs {
		name := t.SourceSchema + "." + t.SourceTable
		if len(want) > 0 && !want[name] {
			continue
		}
		if code := cdcmirror.AckTableUnavailable(name); !have[code] {
			return problem.New(problem.AckRequired, "The table is empty, then partial, for readers until it is copied: acknowledge "+code+".")
		}
	}
	return s.startCdcTask(c, w, r, "cdc.snapshot.table", id, map[string]any{"tables": req.Tables, "acknowledge": req.Acknowledge}, cdcmirror.ReqResnapshot)
}

type cdcMirrorSourceReader interface {
	GetMirror(context.Context, int64) (cdcstore.Mirror, error)
	GetSource(context.Context, int64) (cdcstore.Source, error)
}

// cdcCopyAgainRefusal refuses a copy again before a task and before an acknowledgement is asked for, when the source's kind cannot do it.
func cdcCopyAgainRefusal(ctx context.Context, rec cdcMirrorSourceReader, id int64) error {
	m, err := rec.GetMirror(ctx, id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	src, err := rec.GetSource(ctx, m.SourceID)
	if err != nil {
		return cdcsource.Problem(err)
	}
	return cdcruntime.CopyAgainRefusal(src.Kind)
}

func (s *Server) repairCdcMirrorGuard(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	var req api.CdcConfirm
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if req.Confirm != "repair the guard" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/confirm", Message: `must be the text "repair the guard"`, Code: "confirmation"})
	}
	return s.startCdcTask(c, w, r, "cdc.guard.repair", id, nil, "")
}

func (s *Server) releaseCdcMirrorTables(c *call, w http.ResponseWriter, r *http.Request) error {
	var req api.CdcRelease
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if req.Confirm != "release the tables" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/confirm", Message: `must be the text "release the tables"`, Code: "confirmation"})
	}
	if p := releaseRequestProblem(req); p != nil {
		return p
	}
	if s.deps.Cdc == nil {
		return problem.New(problem.RunnerUnavailable, "This build cannot run the tasks of a mirror.").WithRetryAfter(30)
	}
	by, err := s.cdcActor(r.Context(), c)
	if err != nil {
		return err
	}
	// the orphan guard of a database has no mirror: the task is made for the mirror id 0 and carries the database and the tables
	t, err := s.deps.Cdc.Start(r.Context(), "cdc.release", 0, by, map[string]any{"databaseName": req.DatabaseName, "tables": req.Tables})
	if err != nil {
		return cdcsource.Problem(err)
	}
	c.addDetails(map[string]any{"databaseName": req.DatabaseName, "tables": req.Tables, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

// releaseRequestProblem checks the members of CdcRelease that the contract limits (databaseName 1 to 63 bytes, tables 1 or more of at most 130 bytes), so that a request
// that cannot name a table is a 400 and not a task that fails after it was made.
func releaseRequestProblem(req api.CdcRelease) *problem.Problem {
	var errs []problem.FieldError
	if n := len(req.DatabaseName); n < 1 || n > 63 {
		errs = append(errs, problem.FieldError{Field: "/databaseName", Message: "must be between 1 and 63 bytes", Code: "out_of_range"})
	}
	if len(req.Tables) == 0 {
		errs = append(errs, problem.FieldError{Field: "/tables", Message: "name at least one table", Code: "required"})
	}
	for i, t := range req.Tables {
		if len(t) < 3 || len(t) > 130 || !strings.Contains(t, ".") {
			errs = append(errs, problem.FieldError{Field: "/tables/" + strconv.Itoa(i), Message: "must be a table as schema.table of at most 130 bytes", Code: "pattern"})
			break
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return problem.Validation("The request is not valid.", errs...)
}

func (s *Server) cutoverCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	var req api.CdcCutoverRequest
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if req.Confirm != "the writers of the source are stopped" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/confirm", Message: `must be the text "the writers of the source are stopped"`, Code: "confirmation"})
	}
	if req.Owner == "" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/owner", Message: "is required", Code: "required"})
	}
	in := map[string]any{"planDigest": req.PlanDigest, "verification": req.Verification, "tableVerification": req.TableVerification, "owner": req.Owner, "acknowledge": req.Acknowledge}
	if req.SequenceMargin != nil {
		in["sequenceMargin"] = *req.SequenceMargin
	}
	return s.startCdcTask(c, w, r, "cdc.cutover", id, in, "")
}

func (s *Server) finishCdcMirror(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	var req api.CdcFinishRequest
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if req.Confirm != "finish the mirror: this cannot be undone" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/confirm", Message: `must be the text "finish the mirror: this cannot be undone"`, Code: "confirmation"})
	}
	if req.Owner == "" {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/owner", Message: "is required", Code: "required"})
	}
	return s.startCdcTask(c, w, r, "cdc.finish", id, map[string]any{"owner": req.Owner}, "")
}

// ------------------------------------------------------------------ the tables, the journal, the servers, the cutover record

func cdcTableOf(t cdcstore.TableRecord) api.CdcMirrorTable {
	return api.CdcMirrorTable{SourceSchema: t.SourceSchema, SourceTable: t.SourceTable, TargetSchema: t.TargetSchema, TargetTable: t.TargetTable, Kind: t.Kind, State: t.State,
		InsertOnly: t.InsertOnly, BlockedCode: strOrNil(t.BlockedCode), SkippedEvents: t.SkippedEvents, OnTruncate: t.OnTruncate, RowsCopied: t.RowsCopied, RowsApplied: t.RowsApplied,
		LastCode: strOrNil(t.LastCode)}
}

func (s *Server) listCdcMirrorTables(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	if _, err := rec.GetMirror(r.Context(), id); err != nil {
		return cdcsource.Problem(err)
	}
	list, err := rec.ListTables(r.Context(), id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	out := api.CdcMirrorTableList{Items: []api.CdcMirrorTable{}}
	for _, t := range list {
		out.Items = append(out.Items, cdcTableOf(t))
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// cdcTableOp is the handler of the three operations on one table of a mirror.
func (s *Server) cdcTableOp(c *call, w http.ResponseWriter, r *http.Request, do func(rec cdcstore.Records, id int64, schema, table string) error) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	schema, table := r.PathValue("schemaName"), r.PathValue("tableName")
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	if err := do(rec, id, schema, table); err != nil {
		return cdcsource.Problem(err)
	}
	c.addDetails(map[string]any{"mirrorId": id, "table": schema + "." + table})
	list, err := rec.ListTables(r.Context(), id)
	if err != nil {
		return err
	}
	for _, t := range list {
		if t.SourceSchema == schema && t.SourceTable == table {
			s.writeJSON(w, r, http.StatusOK, cdcTableOf(t))
			return nil
		}
	}
	return problem.New(problem.NotFound, "There is no such table in this mirror.")
}

func (s *Server) retryCdcTable(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.cdcTableOp(c, w, r, func(rec cdcstore.Records, id int64, sc, t string) error {
		return rec.RetryTable(r.Context(), id, sc, t)
	})
}

func (s *Server) excludeCdcTable(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.cdcTableOp(c, w, r, func(rec cdcstore.Records, id int64, sc, t string) error {
		return rec.ExcludeTable(r.Context(), id, sc, t)
	})
}

func (s *Server) applyCdcTruncate(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.cdcTableOp(c, w, r, func(rec cdcstore.Records, id int64, sc, t string) error {
		if err := rec.ApproveTruncate(r.Context(), id, sc, t); err != nil {
			return err
		}
		// "apply it now" (design E4): a mirror that paused because of this table resumes, and the transaction is applied once with its truncate
		if m, err := rec.GetMirror(r.Context(), id); err == nil && m.State == "paused" && strings.HasPrefix(m.StateDetail, sc+"."+t+" ") {
			_, err = rec.Transition(r.Context(), id, cdcmirror.ReqResume, "")
			return err
		}
		return nil
	})
}

func (s *Server) listCdcMirrorEvents(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	var before int64
	if pg.Cursor != "" {
		if before, err = strconv.ParseInt(pg.Cursor, 10, 64); err != nil || before < 1 {
			return problem.Validation("One or more parameters are invalid.", problem.FieldError{Field: "cursor", Message: "is not a cursor of this list", Code: "invalid"})
		}
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	if _, err := rec.GetMirror(r.Context(), id); err != nil {
		return cdcsource.Problem(err)
	}
	list, err := rec.ListEvents(r.Context(), id, before, pg.Limit+1)
	if err != nil {
		return err
	}
	out := api.CdcEventList{Items: []api.CdcEvent{}}
	if len(list) > pg.Limit {
		list = list[:pg.Limit]
		next := strconv.FormatInt(list[len(list)-1].ID, 10)
		out.NextCursor = &next
	}
	for _, e := range list {
		out.Items = append(out.Items, api.CdcEvent{EventID: e.ID, At: e.At, Code: e.Code, Table: strOrNil(e.Table), Detail: e.Info})
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listCdcServers(c *call, w http.ResponseWriter, r *http.Request) error {
	out := api.CdcServerList{Items: []api.CdcServer{}}
	if s.deps.Cdc != nil {
		list, err := s.deps.Cdc.Servers(r.Context())
		if err != nil {
			return err
		}
		out.Items = list
	} else if servers, err := s.deps.Store.Servers(r.Context()); err == nil {
		// a build without the report lists the servers and says nothing about what they can run: every member is null, never "none"
		for _, sv := range servers {
			out.Items = append(out.Items, api.CdcServer{ServerID: sv.ID, Drivers: nil, Runners: []int64{}})
		}
	}
	normalizeCdcServers(out.Items)
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// normalizeCdcServers makes the two lists of every item arrays on the wire: the contract types `drivers` and `runners` as arrays that are never null, and a server that
// reported no driver manifest (or a build without the report) left `drivers` nil, which the JSON encoder writes as null (the Mirrors page of the console failed on it).
func normalizeCdcServers(items []api.CdcServer) {
	for i := range items {
		if items[i].Runners == nil {
			items[i].Runners = []int64{}
		}
		if items[i].Drivers == nil {
			items[i].Drivers = make([]struct {
				Kind    string `json:"kind"`
				File    string `json:"file"`
				Version string `json:"version"`
				Digest  string `json:"digest"`
			}, 0)
		}
	}
}

func (s *Server) confirmCdcDriver(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	var req api.CdcDriverConfirm
	if err := s.decodeStrict(w, r, &req); err != nil {
		return err
	}
	if req.Digest == "" || len(req.Digest) > 128 {
		return problem.Validation("The request is not valid.", problem.FieldError{Field: "/digest", Message: "is required", Code: "required"})
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	if err := rec.ConfirmDriver(r.Context(), id, req.Kind, req.Digest, c.session.Username); err != nil {
		return cdcsource.Problem(err)
	}
	c.addDetails(map[string]any{"mirrorId": id, "kind": req.Kind})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) getCdcCutover(c *call, w http.ResponseWriter, r *http.Request) error {
	id, err := mirrorID(r)
	if err != nil {
		return err
	}
	rec, err := s.cdcRecords()
	if err != nil {
		return err
	}
	cut, err := rec.GetCutover(r.Context(), id)
	if err != nil {
		return cdcsource.Problem(err)
	}
	s.writeJSON(w, r, http.StatusOK, api.CdcCutover{MirrorID: cut.MirrorID, Phase: cut.Phase, Plan: cut.Plan, PlanDigest: cut.PlanDigest, PlannedBy: cut.PlannedBy, PlannedAt: cut.PlannedAt,
		Options: cut.Options, LevelTarget: cut.LevelTarget, LevelReached: cut.LevelReached, ProofAt: cut.ProofAt, Verification: cut.Verification, ConfirmedBy: cut.ConfirmedBy,
		ConfirmedAt: cut.ConfirmedAt, FinishedAt: cut.FinishedAt, LastCode: cut.LastCode})
	return nil
}

// cdcRunnerRunning says that the runner of a mirror in this state is running already, so the free memory of the server is not asked again for it (its own memory is counted as used).
func cdcRunnerRunning(state string) bool {
	switch state {
	case "snapshotting", "streaming", "degraded", "cutover", "finishing":
		return true
	}
	return false
}

// requireCdcCapability refuses (422 package_missing) a mirror of a source kind that needs the package of change data capture while a server lacks it; a PostgreSQL source needs
// none. It is asked where a mirror is created and where one is started (main-session decision of 2026-12-12).
func (s *Server) requireCdcCapability(ctx context.Context, rec cdcstore.Records, sourceID int64) error {
	if s.deps.Cdc == nil {
		return nil
	}
	src, err := rec.GetSource(ctx, sourceID)
	if err != nil {
		return cdcsource.Problem(err)
	}
	return s.deps.Cdc.RequireCapability(ctx, src.Kind)
}

// checkTableKeys refuses a list of tables that holds a table of a PostgreSQL source whose key does not allow a mirror, before the mirror is recorded or changed.
func (s *Server) checkTableKeys(ctx context.Context, sourceID int64, tables []api.CdcMirrorTableSpec) error {
	if s.deps.Cdc == nil {
		return nil
	}
	names := make([]string, len(tables))
	insertOnly := map[string]bool{}
	for i, t := range tables {
		names[i] = t.SourceSchema + "." + t.SourceTable
		insertOnly[names[i]] = t.InsertOnly
	}
	var errs []problem.FieldError
	for _, r := range s.deps.Cdc.KeyRefusals(ctx, sourceID, insertOnly) {
		if i := slices.Index(names, r.Table); i >= 0 {
			errs = append(errs, problem.FieldError{Field: fmt.Sprintf("/tables/%d", i), Message: r.Text, Code: r.Code})
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return problem.Validation("The mirror is not valid: the key of a table does not allow it to be mirrored.", errs...)
}

// reservedTargetSchema says whether a target schema is one of the control schemas of the cluster or of PostgreSQL: a mirror table must never land in them (review of phase 25 L1).
func reservedTargetSchema(s string) bool {
	l := strings.ToLower(s)
	return l == "kingres" || l == "information_schema" || strings.HasPrefix(l, "kingres_") || strings.HasPrefix(l, "pg_")
}

// checkMirrorOptions refuses the members of a mirror's options that this version reads and that are wrong for the source: the heartbeat table of a Db2 source (P25-19).
// The other members are the client's own (the acknowledgements) and are kept as they come.
func (s *Server) checkMirrorOptions(ctx context.Context, rec cdcstore.Records, sourceID int64, opts map[string]any) error {
	_, t := opts[cdcstore.OptHeartbeatTable]
	_, n := opts[cdcstore.OptHeartbeatSeconds]
	if !t && !n {
		return nil
	}
	src, err := rec.GetSource(ctx, sourceID)
	if err != nil {
		return cdcsource.Problem(err)
	}
	if member, reason := cdcstore.CheckHeartbeatOptions(src.Kind, opts); member != "" {
		return problem.Validation("The options are not valid.", problem.FieldError{Field: "/options/" + member, Message: reason, Code: "invalid"})
	}
	return nil
}
