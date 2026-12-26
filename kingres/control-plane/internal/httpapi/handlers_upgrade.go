// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/relay"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradesvc"
)

// The tag Upgrade (contract 0.39.0, phase 19): the handlers are thin. They read the request, ask the service of internal/upgradesvc and write the
// answer; the roles are the contract's (x-required-role, checked before a handler runs), and every change is an audit event under the operation id with the details that
// say what it was about (the target version, the fingerprint, the task).

func (s *Server) upgradeHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getUpgradeStatus":         s.getUpgradeStatus,
		"getUpgradeSettings":       s.getUpgradeSettings,
		"updateUpgradeSettings":    s.updateUpgradeSettings,
		"checkUpgrade":             s.checkUpgrade,
		"listUpgradeReleases":      s.listUpgradeReleases,
		"fetchUpgradeRelease":      s.fetchUpgradeRelease,
		"getUpgradePreflight":      s.getUpgradePreflight,
		"startUpgrade":             s.startUpgrade,
		"pauseUpgrade":             s.pauseUpgrade,
		"resumeUpgrade":            s.resumeUpgrade,
		"cancelUpgrade":            s.cancelUpgrade,
		"declareUpgradeConsistent": s.declareUpgradeConsistent,
		"restoreUpgradePrimaries":  s.restoreUpgradePrimaries,
		"listUpgradeKeys":          s.listUpgradeKeys,
		"addUpgradeKey":            s.addUpgradeKey,
		"retireUpgradeKey":         s.retireUpgradeKey,
		"createUpgradeUpload":      s.createUpgradeUpload,
		"getUpgradeUpload":         s.getUpgradeUpload,
		"uploadUpgradeChunk":       s.uploadUpgradeChunk,
		"deleteUpgradeUpload":      s.deleteUpgradeUpload,
	}
}

// containerUpgradeDetail is what a container deployment answers where the upgrade from the console is not there.
const containerUpgradeDetail = "This is a container deployment: it is upgraded by replacing the image, not from the console. Back up, stop the container and start the image of the new version on the same data volume, " +
	"one server at a time in a cluster; on Kubernetes use the operator. See \"Upgrading a container deployment\" in the upgrade guide (kingres/docs/guide/upgrade.md)."

// needUpgrade is the service, or 422 unsupported_operation on a server that has none (a container image without the internal API, or a build or a configuration without it).
func (s *Server) needUpgrade() (*upgradesvc.Service, error) {
	if s.deps.Upgrade == nil && s.deps.ImageServer != nil {
		return nil, problem.New(problem.UnsupportedOp, containerUpgradeDetail)
	}
	if s.deps.Upgrade == nil {
		return nil, problem.New(problem.UnsupportedOp, "The upgrade from the console is not configured on this server.")
	}
	return s.deps.Upgrade, nil
}

// upgradeErr maps the errors of the service: a problem is itself, the exclusions and the busy subject are the task engine's, a chunk at another offset says where the
// upload is, and anything else is logged and answered as an internal error.
func (s *Server) upgradeErr(w http.ResponseWriter, r *http.Request, err error) error {
	var off *upgradesvc.OffsetError
	if errors.As(err, &off) {
		return problem.New(problem.UploadOffsetMismatch, "The offset of the chunk is not the offset of the upload.").WithHeader("Upload-Offset", strconv.FormatInt(off.Offset, 10))
	}
	return s.taskProblem(r, err)
}

func (s *Server) getUpgradeStatus(_ *call, w http.ResponseWriter, r *http.Request) error {
	if s.deps.Upgrade == nil && s.deps.ImageServer != nil {
		servers := []upgradesvc.ServerState{*s.deps.ImageServer}
		s.writeJSON(w, r, http.StatusOK, upgradesvc.Status{State: "none", Servers: servers, Method: upgradesvc.ImageMethod(servers)})
		return nil
	}
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	out, err := u.Status(r.Context())
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) getUpgradeSettings(_ *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	out, err := u.GetSettings(r.Context())
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) updateUpgradeSettings(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	var in upgradesvc.Settings
	if err := s.bodyWith(w, r, &in, true, "checkEnabled", "checkIntervalSeconds", "fetchEnabled"); err != nil {
		return err
	}
	out, err := u.UpdateSettings(r.Context(), in)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"checkEnabled": out.CheckEnabled, "checkIntervalSeconds": out.CheckIntervalSeconds, "fetchEnabled": out.FetchEnabled})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) checkUpgrade(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	out, err := u.Check(r.Context())
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"found": len(out.Items)})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) listUpgradeReleases(_ *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	out, err := u.Releases(r.Context())
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) fetchUpgradeRelease(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	version := r.PathValue("version")
	t, err := u.Fetch(r.Context(), version, c.session.Username)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"version": version, "taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) getUpgradePreflight(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	var in struct {
		Version string `json:"version"`
		Driver  string `json:"driver"`
	}
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	ctx := s.withClusterAlerts(c, r)
	out, err := u.Preflight(ctx, in.Version, in.Driver)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"version": in.Version, "startable": out.Startable})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) startUpgrade(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	var in upgradesvc.StartRequest
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	// the audit event of the start is written before the first install: the task is made here, and its first step is the preflight
	c.addDetails(map[string]any{"version": in.Version, "confirmBackup": in.ConfirmBackup, "acceptOutageGroups": in.AcceptOutageGroups, "acceptVisibilityGap": in.AcceptVisibilityGap, "driver": in.Driver, "approvedBy": in.ApprovedBy, "imageDigest": in.ImageDigest})
	t, err := u.Start(s.withClusterAlerts(c, r), in, c.session.Username)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

// upgradeRunAnswer writes the run as the task read gives it (what getTask answers), after the change.
func (s *Server) upgradeRunAnswer(w http.ResponseWriter, r *http.Request, id int64) error {
	t, err := s.deps.Store.Task(r.Context(), id)
	if err != nil {
		return s.storeProblem(r, err, "No such upgrade run.")
	}
	s.writeJSON(w, r, http.StatusOK, withCancelGuard(t))
	return nil
}

func (s *Server) runControl(w http.ResponseWriter, r *http.Request, c *call, do func(u *upgradesvc.Service, id int64) error) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	pp := newParams(r)
	id := pp.pathInt64("taskId")
	if p := pp.err(); p != nil {
		return p
	}
	if err := do(u, id); err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"taskId": id})
	return s.upgradeRunAnswer(w, r, id)
}

func (s *Server) pauseUpgrade(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.runControl(w, r, c, func(u *upgradesvc.Service, id int64) error { _, err := u.Pause(r.Context(), id); return err })
}

func (s *Server) resumeUpgrade(c *call, w http.ResponseWriter, r *http.Request) error {
	return s.runControl(w, r, c, func(u *upgradesvc.Service, id int64) error { _, err := u.Resume(r.Context(), id); return err })
}

func (s *Server) cancelUpgrade(c *call, w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Confirm string `json:"confirm"`
	}
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	return s.runControl(w, r, c, func(u *upgradesvc.Service, id int64) error {
		_, err := u.Cancel(r.Context(), id, in.Confirm)
		return err
	})
}

func (s *Server) declareUpgradeConsistent(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	var in upgradesvc.ClearRequest
	if hasBody(r) {
		if err := s.bodyClosed(w, r, &in); err != nil {
			return err
		}
	}
	c.addDetails(map[string]any{"force": in.Force, "servers": in.Servers})
	out, err := u.Clear(r.Context(), in)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) restoreUpgradePrimaries(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	t, err := u.RestorePrimaries(r.Context(), c.session.Username)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"taskId": t.ID})
	s.accepted(w, r, t)
	return nil
}

func (s *Server) listUpgradeKeys(_ *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	out, err := u.ListKeys(r.Context())
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) addUpgradeKey(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	var in struct {
		Key         string `json:"key"`
		Endorsement string `json:"endorsement"`
	}
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	out, err := u.AddKey(r.Context(), in.Key, in.Endorsement, c.session.Username)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"fingerprint": out.Fingerprint, "endorsed": out.Endorsed, "state": out.State})
	s.writeJSON(w, r, http.StatusCreated, out)
	return nil
}

func (s *Server) retireUpgradeKey(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	var in struct {
		Statement string `json:"statement"`
	}
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	fp := r.PathValue("fingerprint")
	out, err := u.RetireKey(r.Context(), fp, in.Statement)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"fingerprint": fp})
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) createUpgradeUpload(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	var in upgradesvc.CreateUploadRequest
	if err := s.bodyClosed(w, r, &in); err != nil {
		return err
	}
	out, err := u.Uploads.Create(in)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"uploadId": out.UploadID, "fileName": out.FileName, "sizeBytes": out.SizeBytes})
	w.Header().Set("Location", "/api/v1/upgrade/uploads/"+out.UploadID)
	s.writeJSON(w, r, http.StatusCreated, out)
	return nil
}

func (s *Server) getUpgradeUpload(_ *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	out, err := u.Uploads.Get(r.PathValue("uploadId"))
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	s.writeJSON(w, r, http.StatusOK, out)
	return nil
}

func (s *Server) uploadUpgradeChunk(_ *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	hdr := r.Header.Get("Upload-Offset")
	offset, perr := strconv.ParseInt(hdr, 10, 64)
	if hdr == "" || perr != nil || offset < 0 {
		return problem.Validation("The header Upload-Offset is required.", problem.FieldError{Field: "Upload-Offset", Message: "must be a non-negative integer", Code: "pattern"})
	}
	body := relay.NewIdleBody(r.Body, http.NewResponseController(w), relay.IdleTimeout)
	next, err := u.Uploads.Chunk(r.PathValue("uploadId"), offset, r.ContentLength, body)
	if err != nil {
		return s.upgradeErr(w, r, err)
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(next, 10))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) deleteUpgradeUpload(c *call, w http.ResponseWriter, r *http.Request) error {
	u, err := s.needUpgrade()
	if err != nil {
		return err
	}
	id := r.PathValue("uploadId")
	if err := u.Uploads.Delete(id); err != nil {
		return s.upgradeErr(w, r, err)
	}
	c.addDetails(map[string]any{"uploadId": id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// withClusterAlerts puts the open critical alerts of the whole cluster, counted as the overview counts them, into the context of a preflight: the alerts are kept by the server that
// raised them, and the leader's own table does not hold them all (issue 91, P6).
func (s *Server) withClusterAlerts(c *call, r *http.Request) context.Context {
	oa := s.clusterOpenAlerts(c, r)
	return upgradesvc.WithOpenAlerts(r.Context(), upgradesvc.OpenAlertFact{Critical: oa.Critical, Partial: oa.Partial})
}
