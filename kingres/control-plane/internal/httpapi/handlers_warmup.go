// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/hostcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/warmup"
)

// Warm-up (phase 20, contract 0.40.0, a placeholder number). Rule 1 of the design, "off means nothing": every handler of the phase that
// is not one of the few that work while the feature is off reads the settings as its first line (a fresh read of the document, never a
// copy) and answers 409 warmup_disabled before it reads a table, resolves a name or opens a session. An operation whose work is not built
// yet has no handler: the router answers it with 422 unsupported_operation, and the build of each part registers its handlers with the
// same first line (the table warmupPart says which part each operation needs).

// warmupPart is the part each operation of the tag needs. An operation that is absent works while the feature is off.
var warmupPart = map[string]warmup.Part{
	"pauseAllWarming": warmup.PartMaster, "setServerWarmupSettings": warmup.PartMaster, "listWarmupDatabases": warmup.PartMaster,
	"getHostReport": warmup.PartMaster, "refreshHostReport": warmup.PartMaster,
	"getWarmupReport": warmup.PartManual, "refreshWarmupReport": warmup.PartManual,
	"startWarmupRun": warmup.PartManual, "listWarmupRuns": warmup.PartManual, "getWarmupRun": warmup.PartManual,
	"pauseWarmupRun": warmup.PartManual, "resumeWarmupRun": warmup.PartManual,
	"listWarmTables": warmup.PartKeeper, "getWarmPolicy": warmup.PartKeeper, "putWarmPolicy": warmup.PartKeeper,
	"deleteWarmPolicy": warmup.PartKeeper, "previewWarmPolicy": warmup.PartKeeper, "adoptWarmPolicy": warmup.PartKeeper,
	"computeMemoryAdvice": warmup.PartAdvice, "applyMemoryAdvice": warmup.PartAdvice,
	"getAutoPrewarm": warmup.PartAutoPrewarm, "stopAutoPrewarm": warmup.PartAutoPrewarm,
	"moveWalDirectory": warmup.PartWalMove,
}

func (s *Server) warmupHandlers() map[string]handlerFunc {
	m := map[string]handlerFunc{
		"getWarmup":               s.getWarmup,
		"getWarmupSettings":       s.getWarmupSettings,
		"updateWarmupSettings":    s.updateWarmupSettings,
		"pauseAllWarming":         s.pauseAllWarming,
		"setServerWarmupSettings": s.setServerWarmupSettings,
		"listWarmupDatabases":     s.listWarmupDatabases,
		"listWarmTables":          s.listWarmTables,
		"getWarmPolicy":           s.getWarmPolicy,
		"deleteWarmPolicy":        s.deleteWarmPolicy,
		"listWarmupRuns":          s.listWarmupRuns,
		"getWarmupRun":            s.getWarmupRun,
		"checkSetupMemory":        s.checkSetupMemory,
		"setWarmupDatabase":       s.setWarmupDatabase,
		"putWarmPolicy":           s.putWarmPolicy,
		"getWarmupReport":         s.getWarmupReport,
		"refreshWarmupReport":     s.refreshWarmupReport,
		"previewWarmPolicy":       s.previewWarmPolicy,
		"adoptWarmPolicy":         s.adoptWarmPolicy,
		"startWarmupRun":          s.startWarmupRun,
		"pauseWarmupRun":          s.pauseWarmupRun,
		"resumeWarmupRun":         s.resumeWarmupRun,
		"computeMemoryAdvice":     s.computeMemoryAdvice,
		"applyMemoryAdvice":       s.applyMemoryAdvice,
		"revertStagedMemory":      s.revertStagedMemory,
		"calculateMemory":         s.calculateMemory,
		"getAutoPrewarm":          s.getAutoPrewarm,
		"getHostReport":           s.getHostReport,
		"refreshHostReport":       s.refreshHostReport,
		"stopAutoPrewarm":         s.stopAutoPrewarm,
		"getWalDirectory":         s.getWalDirectory,
		"moveWalDirectory":        s.moveWalDirectory,
	}
	return m
}

// warmupRequire is the first line of a handler: a fresh read of the settings and 409 warmup_disabled when the part the operation needs is off.
func (s *Server) warmupRequire(r *http.Request, id string) (*warmup.Core, error) {
	o, err := s.needOps()
	if err != nil {
		return nil, err
	}
	core := o.Warmup()
	if part, ok := warmupPart[id]; ok {
		if _, err := core.Reader.Require(r.Context(), part); err != nil {
			return nil, err
		}
	}
	return core, nil
}

func (s *Server) getWarmup(_ *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "getWarmup")
	if err != nil {
		return err
	}
	v, err := core.Overview(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) getWarmupSettings(_ *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "getWarmupSettings")
	if err != nil {
		return err
	}
	v, err := core.View(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) updateWarmupSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "updateWarmupSettings")
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := s.body(w, r, &raw); err != nil {
		return err
	}
	before, _ := core.Reader.Read(r.Context())
	next, _, err := core.Service.Update(r.Context(), raw)
	if err != nil {
		return err
	}
	// The audit event names the switches that changed (never a value of a limit that is not a switch).
	c.addDetails(map[string]any{"switches": switchChanges(before, next), "generation": next.Generation})
	v, err := core.View(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

// switchChanges lists the switches whose value changed, as name to the new value.
func switchChanges(before, after warmup.Settings) map[string]bool {
	out := map[string]bool{}
	if before.Enabled != after.Enabled {
		out["enabled"] = after.Enabled
	}
	for _, p := range warmup.Parts {
		b, a := partSwitch(before, p), partSwitch(after, p)
		if a != b {
			out[string(p)] = a
		}
	}
	return out
}

// partSwitch is the switch of one part by itself (the master switch is not counted).
func partSwitch(s warmup.Settings, p warmup.Part) bool {
	t := s
	t.Enabled = true
	return t.PartEnabled(p)
}

func (s *Server) pauseAllWarming(c *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "pauseAllWarming")
	if err != nil {
		return err
	}
	var req struct {
		Minutes *int `json:"minutes"`
	}
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	if req.Minutes == nil {
		return problem.Validation("The request is invalid.", problem.FieldError{Field: "/minutes", Message: "is required", Code: "required"})
	}
	if _, err := core.Service.PauseAll(r.Context(), *req.Minutes); err != nil {
		return err
	}
	c.addDetails(map[string]any{"minutes": *req.Minutes})
	v, err := core.Overview(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) setServerWarmupSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "setServerWarmupSettings")
	if err != nil {
		return err
	}
	o, _ := s.needOps()
	pp := newParams(r)
	id := pp.pathServerID("serverId")
	if p := pp.err(); p != nil {
		return p
	}
	var req warmup.ServerSettingsRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	out, err := core.SetServerSettings(r.Context(), id, c.session.Username, req, o.WarmupServerKnown)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"serverId": id})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listWarmupDatabases(_ *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "listWarmupDatabases")
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	if p := pp.err(); p != nil {
		return p
	}
	v, err := core.Databases(r.Context(), pg)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) listWarmTables(_ *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "listWarmTables")
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	f := warmup.PolicyFilter{
		Database: pp.maxLen("database", 255),
		State:    pp.enum("state", "unknown", "off", "absent", "warming", "warm", "belowTarget", "overBudget", "waiting", "tableMissing", "tableChanged", "failed"),
		Binding:  pp.enum("binding", "ok", "tableMissing", "tableChanged"),
	}
	if p := pp.err(); p != nil {
		return p
	}
	v, err := core.Policies(r.Context(), f, pg)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) getWarmPolicy(_ *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "getWarmPolicy")
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	if p := pp.err(); p != nil {
		return p
	}
	v, err := core.Policy(r.Context(), db, schema, table)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) deleteWarmPolicy(c *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "deleteWarmPolicy")
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, schema, table := pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	if p := pp.err(); p != nil {
		return p
	}
	if err := core.DeletePolicy(r.Context(), db, schema, table); err != nil {
		return err
	}
	c.addDetails(map[string]any{"database": db, "schema": schema, "table": table})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) listWarmupRuns(_ *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "listWarmupRuns")
	if err != nil {
		return err
	}
	pp := newParams(r)
	pg := pp.page()
	state := pp.enum("state", "pending", "running", "paused", "succeeded", "partial", "failed", "canceled")
	if p := pp.err(); p != nil {
		return p
	}
	v, err := core.Runs(r.Context(), state, pg)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) getWarmupRun(_ *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "getWarmupRun")
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("runId")
	if p := pp.err(); p != nil {
		return p
	}
	v, err := core.GetRun(r.Context(), id)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

// checkSetupMemory is the check of the setup form (contract 0.40.0): the figures of this machine for the huge pages, read from the files that
// every user can read, nothing written, no cluster needed. The check of the WAL directory is not built yet: a request that names one gets a
// warning that says so (and never a reassurance).
func (s *Server) checkSetupMemory(_ *call, w http.ResponseWriter, r *http.Request) error {
	var req struct {
		MemoryQuota  json.RawMessage `json:"memoryQuota"`
		WalDirectory *string         `json:"walDirectory"`
	}
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	q, errs := cluster.ParseSetupMemoryRequest(req.MemoryQuota)
	if len(errs) > 0 {
		fe := make([]problem.FieldError, len(errs))
		for i, e := range errs {
			fe[i] = problem.FieldError{Field: e.Field, Message: e.Message, Code: e.Code}
		}
		return problem.Validation("The memory check request is invalid.", fe...)
	}
	out := map[string]any{"reasons": []any{}, "warnings": []string{}, "hugePages": hostcheck.Read("").Info(nil)}
	if q != nil {
		phys, known := cluster.PhysicalMB()
		if !known {
			phys = 0
		}
		res, err := cluster.SetupMemory(*q, phys)
		if err != nil {
			return problem.Validation("The memory profile is invalid.", problem.FieldError{Field: "/memoryQuota", Message: err.Error(), Code: "invalid_value"})
		}
		refused := []map[string]string{}
		for _, r := range res.Refused {
			refused = append(refused, map[string]string{"reason": r.Reason, "detail": r.Detail})
		}
		m := map[string]any{"ceilingPercent": res.Params.CeilingPercent, "takenBytes": res.Calc.After.Taken, "backendsBytes": res.Calc.After.Backends,
			"reserveBytes": res.Calc.After.Reserve, "leftBytes": res.Calc.After.Left, "refused": refused, "physicalMegabytes": nil, "largestQuotaMegabytes": nil}
		if phys > 0 {
			m["physicalMegabytes"], m["largestQuotaMegabytes"] = phys, res.LargestQuotaMB
		}
		out["memory"] = m
	}
	if req.WalDirectory != nil && *req.WalDirectory != "" {
		if c, ok := s.deps.SetupService.(walChecker); ok {
			resp := c.CheckWalDirectory(*req.WalDirectory, 1)
			out["reasons"] = resp.Reasons
			warn := []string{}
			for _, w := range resp.Warnings {
				warn = append(warn, w.Text)
			}
			out["warnings"] = warn
		} else {
			out["warnings"] = []string{"This server cannot check a WAL directory."}
		}
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// setWarmupDatabase switches Warm-up on for a database (the task warmup.install, 202) or off (200; nothing is removed from the database). Off works
// while the feature is off; on needs the part manual or keeper, read fresh by the preparation before any database is touched.
func (s *Server) setWarmupDatabase(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	name := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	var req struct {
		Enabled      *bool `json:"enabled"`
		RevokePublic bool  `json:"revokePublic"`
	}
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	if req.Enabled == nil {
		return problem.Validation("The request is invalid.", problem.FieldError{Field: "/enabled", Message: "is required", Code: "required"})
	}
	if !*req.Enabled {
		if err := o.SetWarmupDatabaseOff(r.Context(), c.session.Username, name); err != nil {
			return err
		}
		c.addDetails(map[string]any{"database": name, "enabled": false})
		d, err := o.Warmup().Database(r.Context(), name)
		if err != nil {
			return err
		}
		s.writeJSON(w, r, http.StatusOK, d)
		return nil
	}
	in, err := o.PrepareWarmupInstall(r.Context(), c.session.Username, name, req.RevokePublic)
	if err != nil {
		return err
	}
	t, err := o.StartTaskHeld(r.Context(), ops.KindWarmupInstall, "warmup", "database:"+name, in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"database": name, "enabled": true, "revokePublic": req.RevokePublic, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) tableRefs(r *http.Request) (db, schema, table string, err error) {
	pp := newParams(r)
	db, schema, table = pp.pathName("databaseName"), pp.pathName("schemaName"), pp.pathName("tableName")
	if p := pp.err(); p != nil {
		return "", "", "", p
	}
	return db, schema, table, nil
}

func (s *Server) readPolicyRequest(w http.ResponseWriter, r *http.Request) (warmup.PolicyRequest, error) {
	var raw json.RawMessage
	if err := s.body(w, r, &raw); err != nil {
		return warmup.PolicyRequest{}, err
	}
	return warmup.ParsePolicyRequest(raw)
}

func (s *Server) putWarmPolicy(c *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "putWarmPolicy")
	if err != nil {
		return err
	}
	db, schema, table, err := s.tableRefs(r)
	if err != nil {
		return err
	}
	req, err := s.readPolicyRequest(w, r)
	if err != nil {
		return err
	}
	o, _ := s.needOps()
	p, err := core.PutPolicy(r.Context(), o.WarmupInspector(), c.session.Username, db, schema, table, req)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"database": db, "schema": schema, "table": table, "revision": p.Revision})
	s.writeJSON(w, r, http.StatusOK, p)
	return nil
}

func (s *Server) previewWarmPolicy(_ *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "previewWarmPolicy")
	if err != nil {
		return err
	}
	db, schema, table, err := s.tableRefs(r)
	if err != nil {
		return err
	}
	req, err := s.readPolicyRequest(w, r)
	if err != nil {
		return err
	}
	o, _ := s.needOps()
	v, err := core.PreviewPolicy(r.Context(), o.WarmupInspector(), db, schema, table, req)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) adoptWarmPolicy(c *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "adoptWarmPolicy")
	if err != nil {
		return err
	}
	db, schema, table, err := s.tableRefs(r)
	if err != nil {
		return err
	}
	var req warmup.AdoptRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	if req.ExpectedTableOID < 1 || req.ExpectedDatabaseOID < 1 {
		return problem.Validation("The request is invalid.", problem.FieldError{Field: "/expectedTableOid", Message: "the identity of the table that was shown is required", Code: "required"})
	}
	o, _ := s.needOps()
	before, _ := core.Policy(r.Context(), db, schema, table)
	p, err := core.AdoptPolicy(r.Context(), o.WarmupInspector(), c.session.Username, db, schema, table, req)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"database": db, "schema": schema, "table": table, "oldTableOid": before.Binding.BoundOid, "newTableOid": p.Binding.BoundOid})
	s.writeJSON(w, r, http.StatusOK, p)
	return nil
}

func (s *Server) getWarmupReport(_ *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "getWarmupReport")
	if err != nil {
		return err
	}
	rep, err := core.StoredReport(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, rep)
	return nil
}

func (s *Server) refreshWarmupReport(c *call, w http.ResponseWriter, r *http.Request) error {
	core, err := s.warmupRequire(r, "refreshWarmupReport")
	if err != nil {
		return err
	}
	var req struct {
		Exact          bool      `json:"exact"`
		TimeoutSeconds *int      `json:"timeoutSeconds"`
		ServerIDs      *[]string `json:"serverIds"`
	}
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	timeout := 30
	if req.TimeoutSeconds != nil {
		if *req.TimeoutSeconds < 1 || *req.TimeoutSeconds > 120 {
			return problem.Validation("The request is invalid.", problem.FieldError{Field: "/timeoutSeconds", Message: "must be 1 to 120", Code: "out_of_range"})
		}
		timeout = *req.TimeoutSeconds
	}
	o, _ := s.needOps()
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(timeout)*time.Second)
	defer cancel()
	rep, err := core.RefreshReport(ctx, o.WarmupInspector(), req.Exact, time.Now())
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"exact": req.Exact})
	s.writeJSON(w, r, http.StatusOK, rep)
	return nil
}

// startWarmupRun starts a manual run (the task memory.run, 202): the preparation reads the part manual and plans the run, so every refusal of the start
// is answered here before a task exists.
func (s *Server) startWarmupRun(c *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "startWarmupRun"); err != nil {
		return err
	}
	o, _ := s.needOps()
	var req warmup.RunRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	t, err := o.StartWarmupRun(r.Context(), c.session.Username, req)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID, "force": req.Force, "policies": len(req.PolicyIDs), "tables": len(req.Tables), "servers": len(req.ServerIDs)})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) pauseWarmupRun(c *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "pauseWarmupRun"); err != nil {
		return err
	}
	o, _ := s.needOps()
	pp := newParams(r)
	id := pp.pathInt64("runId")
	if p := pp.err(); p != nil {
		return p
	}
	v, err := o.PauseWarmupRun(r.Context(), id)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"runId": id})
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

func (s *Server) resumeWarmupRun(c *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "resumeWarmupRun"); err != nil {
		return err
	}
	o, _ := s.needOps()
	pp := newParams(r)
	id := pp.pathInt64("runId")
	if p := pp.err(); p != nil {
		return p
	}
	v, err := o.ResumeWarmupRun(r.Context(), id)
	if err != nil {
		return err
	}
	c.addDetails(map[string]any{"runId": id})
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}
