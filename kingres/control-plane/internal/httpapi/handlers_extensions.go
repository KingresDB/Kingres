// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package httpapi

import (
	"net/http"
	"path/filepath"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// Phase 15 (contract 0.35.0): extension management.

func (s *Server) extensionHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"listExtensionCatalog":          s.listExtensionCatalog,
		"getExtensionCatalogEntry":      s.getExtensionCatalogEntry,
		"getExtensionPackages":          s.getExtensionPackages,
		"getServerPackages":             s.getServerPackages,
		"listDatabaseExtensions":        s.listDatabaseExtensions,
		"getDatabaseExtensionCatalogue": s.getDatabaseExtensionCatalogue,
		"planDatabaseExtensionSwitch":   s.planDatabaseExtensionSwitch,
		"getDatabaseFeatureSet":         s.getDatabaseFeatureSet,
		"getPreloadLibraries":           s.getPreloadLibraries,
		"installDatabaseExtension":      s.installDatabaseExtension,
		"updateDatabaseExtension":       s.updateDatabaseExtension,
		"removeDatabaseExtension":       s.removeDatabaseExtension,
		"setPreloadLibraries":           s.setPreloadLibraries,
		"checkPreloadLibraries":         s.checkPreloadLibraries,
		"planPreloadLibraries":          s.planPreloadLibraries,
	}
}

func (s *Server) listExtensionCatalog(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, o.ExtensionCatalog())
	return nil
}

func (s *Server) getExtensionCatalogEntry(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	name := pp.pathName("extensionName")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := o.ExtensionCatalogEntry(name)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// getServerPackages is getServerPackages (contract 0.40.0): the build options, the optional packages and the authentication files of every server.
// A role below kingres_ops sees the source of the LDAP TLS setting without the directory it is in (security review of increment 11, L7).
func (s *Server) getServerPackages(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	out := o.GetServerPackages(r.Context())
	if c == nil || c.session == nil || !auth.Allows(c.session.ClusterRoles, auth.RoleOps) {
		out = hidePackagePaths(out)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

// hidePackagePaths cuts the directories out of the sources of the LDAP TLS setting (a file name stays: "ldaprc", "ldap.conf").
func hidePackagePaths(p api.ServerPackages) api.ServerPackages {
	items := make([]api.ServerPackageState, len(p.Items))
	copy(items, p.Items)
	for i := range items {
		if src := items[i].LdapTLS.Source; strings.ContainsAny(src, `/\`) {
			items[i].LdapTLS.Source = filepath.Base(filepath.FromSlash(strings.ReplaceAll(src, `\`, "/")))
		}
	}
	p.Items = items
	return p
}

func (s *Server) getExtensionPackages(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, o.GetExtensionPackages(r.Context()))
	return nil
}

// dbRead is the shape of the three reads of one database.
func (s *Server) dbRead(w http.ResponseWriter, r *http.Request, f func(o *ops.Ops, db string) (any, error)) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	out, err := f(o, db)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listDatabaseExtensions(_ *call, w http.ResponseWriter, r *http.Request) error {
	return s.dbRead(w, r, func(o *ops.Ops, db string) (any, error) { return o.ListDatabaseExtensions(r.Context(), db) })
}

func (s *Server) getDatabaseExtensionCatalogue(_ *call, w http.ResponseWriter, r *http.Request) error {
	return s.dbRead(w, r, func(o *ops.Ops, db string) (any, error) { return o.GetDatabaseExtensionCatalogue(r.Context(), db) })
}

func (s *Server) getDatabaseFeatureSet(_ *call, w http.ResponseWriter, r *http.Request) error {
	return s.dbRead(w, r, func(o *ops.Ops, db string) (any, error) { return o.GetDatabaseFeatureSet(r.Context(), db) })
}

func (s *Server) planDatabaseExtensionSwitch(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, name := pp.pathName("databaseName"), pp.pathName("extensionName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.ExtensionSwitchPlanRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	out, err := o.PlanSwitch(r.Context(), db, name, req)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getPreloadLibraries(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	out, err := o.GetPreloadLibraries(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) installDatabaseExtension(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db := pp.pathName("databaseName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.InstallExtensionRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	in, err := o.PrepareInstallExtension(r.Context(), c.session.Username, db, req)
	if err != nil {
		return err
	}
	if ops.UnsupportedExtensionTask(in) {
		c.details = map[string]any{"extension": req.Name, "database": db, "unsupported": true}
	}
	t, err := o.StartTask(r.Context(), ops.KindExtensionInstall, "extension", ops.ExtensionSubject(db, req.Name), in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) updateDatabaseExtension(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, name := pp.pathName("databaseName"), pp.pathName("extensionName")
	if p := pp.err(); p != nil {
		return p
	}
	var req api.UpdateExtensionRequest
	if err := s.body(w, r, &req); err != nil {
		return err
	}
	in, err := o.PrepareUpdateExtension(r.Context(), c.session.Username, db, name, req)
	if err != nil {
		return err
	}
	t, err := o.StartTask(r.Context(), ops.KindExtensionUpdate, "extension", ops.ExtensionSubject(db, name), in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) removeDatabaseExtension(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	pp := newParams(r)
	db, name := pp.pathName("databaseName"), pp.pathName("extensionName")
	dry := pp.boolQuery("dryRun")
	if p := pp.err(); p != nil {
		return p
	}
	if dry != nil && *dry {
		out, err := o.PlanRemoveExtension(r.Context(), db, name)
		if err != nil {
			return err
		}
		s.writeJSON(w, r, http.StatusOK, out)
		return nil
	}
	in, err := o.PrepareRemoveExtensionWithReason(r.Context(), c.session.Username, db, name, r.URL.Query().Get("reason"))
	if err != nil {
		return err
	}
	t, err := o.StartTask(r.Context(), ops.KindExtensionRemove, "extension", ops.ExtensionSubject(db, name), in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) setPreloadLibraries(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.PreloadUpdateRequest
	if err := s.bodyWith(w, r, &req, false, "libraries"); err != nil {
		return err
	}
	in, err := o.PreparePreloadUpdate(r.Context(), c.session.Username, req)
	if err != nil {
		return err
	}
	t, err := o.StartTask(r.Context(), ops.KindPreloadUpdate, "cluster", "preload", in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) checkPreloadLibraries(c *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.PreloadCheckRequest
	if err := s.bodyWith(w, r, &req, false, "libraries"); err != nil {
		return err
	}
	in, err := o.PreparePreloadCheck(r.Context(), c.session.Username, req)
	if err != nil {
		return err
	}
	t, err := o.StartTask(r.Context(), ops.KindPreloadCheck, "cluster", "preload", in, c.session.Username)
	if err != nil {
		return s.taskProblem(r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) planPreloadLibraries(_ *call, w http.ResponseWriter, r *http.Request) error {
	o, err := s.needOps()
	if err != nil {
		return err
	}
	var req api.PreloadCheckRequest
	if err := s.bodyWith(w, r, &req, false, "libraries"); err != nil {
		return err
	}
	out, err := o.PlanPreload(r.Context(), req)
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}
