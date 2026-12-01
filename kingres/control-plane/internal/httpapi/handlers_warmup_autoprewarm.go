// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// getAutoPrewarm answers from the light probe that the keeper's job stored; no server is read (part autoPrewarm).
func (s *Server) getAutoPrewarm(_ *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "getAutoPrewarm"); err != nil {
		return err
	}
	o, _ := s.needOps()
	v, err := o.AutoPrewarmState(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

// stopAutoPrewarm ends the load of the automatic prewarm (M25). It works only while Warm-up and the part autoPrewarm are on (M31): the first line is
// the same read of the settings as every handler of the phase, with no exception for the stop.
func (s *Server) stopAutoPrewarm(c *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "stopAutoPrewarm"); err != nil {
		return err
	}
	o, _ := s.needOps()
	var req ops.AutoPrewarmStopRequest
	if err := s.bodyClosed(w, r, &req); err != nil {
		return err
	}
	res, err := o.StopAutoPrewarm(r.Context(), req)
	workers, signalled := res.Workers()
	outcomes := map[string]int{}
	for _, it := range res.Items {
		outcomes[it.Outcome]++
	}
	c.addDetails(map[string]any{"reason": req.Reason, "instances": len(res.Items), "outcomes": outcomes, "workersEnded": workers, "leaderSignalled": signalled})
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, res)
	return nil
}

// getHostReport answers from the stored host report; no server is read (part master: it works while Warm-up is on).
func (s *Server) getHostReport(_ *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "getHostReport"); err != nil {
		return err
	}
	o, _ := s.needOps()
	v, err := o.GetHostReport(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}

// refreshHostReport reads every server now and stores the report.
func (s *Server) refreshHostReport(_ *call, w http.ResponseWriter, r *http.Request) error {
	if _, err := s.warmupRequire(r, "refreshHostReport"); err != nil {
		return err
	}
	o, _ := s.needOps()
	v, err := o.RefreshHostReport(r.Context())
	if err != nil {
		return err
	}
	s.writeJSON(w, r, http.StatusOK, v)
	return nil
}
