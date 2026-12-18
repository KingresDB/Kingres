// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"sort"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// CdcHostReader reads the change data capture report of another server (membership.Manager implements it with the internal call POST /host/cdc).
type CdcHostReader interface {
	CdcHost(ctx context.Context, server string) (api.CdcServer, error)
}

// CdcHostLocal is the answer of the internal call POST /host/cdc: this server's report (design section 17).
func (o *Ops) CdcHostLocal(_ context.Context) api.CdcServer {
	var st api.CdcServer
	if o.CdcHost != nil {
		st = o.CdcHost()
	}
	if st.Runners == nil {
		st.Runners = []int64{}
	}
	st.ServerID = o.ServerHost
	return st
}

// CdcServers is listCdcServers: the report of every server, this one first and the others in order of their ids. A server that cannot be asked is listed with every
// member null and no runner, never as "none" (the contract: a value that the server did not report is null).
func (o *Ops) CdcServers(ctx context.Context) ([]api.CdcServer, error) {
	servers := []string{o.ServerHost}
	var rest []string
	for _, s := range o.others(ctx) {
		rest = append(rest, s.ID)
	}
	sort.Strings(rest)
	servers = append(servers, rest...)
	out := make([]api.CdcServer, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = api.CdcServer{ServerID: s, Runners: []int64{}, Unreported: i != 0}
			if i == 0 {
				out[i] = o.CdcHostLocal(ctx)
				return
			}
			if r, ok := o.Fanout.(CdcHostReader); ok && r != nil {
				if st, err := r.CdcHost(ctx, s); err == nil {
					st.ServerID, st.Unreported = s, false
					if st.Runners == nil {
						st.Runners = []int64{}
					}
					out[i] = st
				}
			}
		}()
	}
	wg.Wait()
	return out, nil
}
