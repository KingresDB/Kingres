// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/serverinfo"
)

// resourcesTTL is how long the resource figures of the servers are kept: the console asks for the server list every few seconds, and a figure that is a few
// seconds old is as good as one taken now.
const resourcesTTL = 5 * time.Second

type resourcesCache struct {
	mu  sync.Mutex
	at  time.Time
	got map[string]api.ServerResourceSummary
}

// summaryOf is the compact form of the resources of one server that Server.resources carries (the CPU, the memory and the file system of the data directory).
func summaryOf(res api.ServerResources) api.ServerResourceSummary {
	var out api.ServerResourceSummary
	out.CPUUsagePercent = res.CPU.UsagePercent
	out.MemoryUsedBytes, out.MemoryTotalBytes = res.Memory.UsedBytes, res.Memory.TotalBytes
	for _, d := range res.Disks {
		if d.Purpose == "data" {
			out.DiskUsedBytes, out.DiskTotalBytes = d.UsedBytes, d.TotalBytes
		}
	}
	return out
}

// fillResources fills Server.resources of the servers of an answer (C07: it was null for every server although the charts and /this-server/resources had values). This
// server measures itself; the others are asked in parallel for their getThisServerResources through the gather call within the gather timeout, and a server that does not
// answer (down, an older revision, too slow) keeps null, which the contract says means "not available".
func (s *Server) fillResources(c *call, r *http.Request, servers []*api.Server) {
	if len(servers) == 0 {
		return
	}
	s.resCache.mu.Lock()
	fresh := s.resCache.got != nil && s.now().Sub(s.resCache.at) < resourcesTTL
	if fresh {
		for _, sv := range servers {
			if v, ok := s.resCache.got[sv.ID]; ok {
				sv.Resources = v
			}
		}
		s.resCache.mu.Unlock()
		return
	}
	s.resCache.mu.Unlock()

	got := map[string]api.ServerResourceSummary{}
	self := s.localServerID(r.Context())
	if self != nil && s.deps.DataDir != "" {
		disks := map[string]string{}
		if abs, err := filepath.Abs(s.deps.DataDir); err == nil {
			disks["data"] = filepath.Join(abs, "instances")
		}
		got[*self] = summaryOf(serverinfo.Resources(disks, nil))
	}
	if s.deps.Gatherer != nil && c != nil && c.session != nil && gatheredOf(r) == nil {
		peers, err := s.otherServers(r.Context(), self, "")
		if err != nil {
			s.log.Debug("the list of servers cannot be read; resources are shown for this server only", "request_id", stateOf(r).id, "error", err)
		}
		for _, o := range s.askAll(c, r, "getThisServerResources", peers, 1<<20) {
			if o.Err != nil {
				continue
			}
			var res api.ServerResources
			if json.Unmarshal(o.Body, &res) == nil {
				got[o.Peer.ID] = summaryOf(res)
			}
		}
	}
	s.resCache.mu.Lock()
	s.resCache.got, s.resCache.at = got, s.now()
	s.resCache.mu.Unlock()
	for _, sv := range servers {
		if v, ok := got[sv.ID]; ok {
			sv.Resources = v
		}
	}
}
