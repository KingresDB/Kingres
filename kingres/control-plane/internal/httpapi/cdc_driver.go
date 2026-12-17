// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The check of a changed driver (design cdc-phase25 section 12, item 4): a mirror records the digest of the driver it was started with (cdc_mirror.driver_digest), and a start or
// a resume on a cluster where a server has a driver of the kind with another digest is refused with 409 driver_changed until an administrator acknowledges that digest
// (confirmCdcDriver). The check is made by the request, before a task is created, so a refused start leaves nothing behind; the runner still reports driver_digest_mismatch for a
// file that changes under a running mirror.

// driverDecision is the outcome of the check: record is the digest to write as the mirror's (empty: nothing to write), refusal the answer when the start must wait.
type driverDecision struct {
	record  string
	refusal *problem.Problem
}

// decideDriver decides the check from the digest the mirror recorded (empty: none yet), the digests of the kind per server, and the digests an administrator acknowledged.
// With no record, one digest on every server is recorded, and servers that disagree record nothing (the alert cdcDriverDiffers names them); with a record, a server with
// another digest that is not acknowledged refuses the start, and when every server has one acknowledged digest it becomes the record.
func decideDriver(kind, recorded string, byServer map[string]string, acked map[string]bool) driverDecision {
	servers := map[string][]string{}
	for srv, d := range byServer {
		if d != "" {
			servers[d] = append(servers[d], srv)
		}
	}
	if len(servers) == 0 {
		return driverDecision{}
	}
	if recorded == "" {
		if len(servers) == 1 {
			for d := range servers {
				return driverDecision{record: d}
			}
		}
		return driverDecision{}
	}
	var open []string
	for d, srvs := range servers {
		if d == recorded || acked[d] {
			continue
		}
		sort.Strings(srvs)
		open = append(open, fmt.Sprintf("%s on %s", shortDigest(d), strings.Join(srvs, ", ")))
	}
	if len(open) > 0 {
		sort.Strings(open)
		return driverDecision{refusal: problem.New(problem.DriverChanged, fmt.Sprintf(
			"The %s driver is not the one this mirror was started with (%s); the mirror recorded %s. An administrator checks the new file and acknowledges its digest with confirmCdcDriver (kind %q).",
			kind, strings.Join(open, "; "), shortDigest(recorded), kind))}
	}
	if len(servers) == 1 {
		for d := range servers {
			if d != recorded {
				return driverDecision{record: d}
			}
		}
	}
	return driverDecision{}
}

// shortDigest names a digest in a sentence by its first 16 characters.
func shortDigest(d string) string {
	if len(d) > 16 {
		return d[:16] + "…"
	}
	return d
}

// driverDigests collects the digest of the kind's driver per server from the report of the servers.
func driverDigests(list []api.CdcServer, kind string) map[string]string {
	out := map[string]string{}
	for _, sv := range list {
		for _, d := range sv.Drivers {
			if d.Kind == kind && d.Digest != "" {
				out[sv.ServerID] = d.Digest
			}
		}
	}
	return out
}

// checkCdcDriver runs the check for a mirror before its start or its resume. A build without the runtime, a report that cannot be read, or a kind with no driver file (postgres,
// and a server that lacks the driver: driver_missing is the task's) answers nothing here.
func (s *Server) checkCdcDriver(ctx context.Context, rec cdcstore.Records, m cdcstore.Mirror) error {
	if s.deps.Cdc == nil {
		return nil
	}
	src, err := rec.GetSource(ctx, m.SourceID)
	if err != nil {
		return cdcsource.Problem(err)
	}
	if src.Kind == "postgres" {
		return nil
	}
	list, err := s.deps.Cdc.Servers(ctx)
	if err != nil {
		return nil
	}
	byServer := driverDigests(list, src.Kind)
	if len(byServer) == 0 {
		return nil
	}
	recorded, acked, err := rec.DriverRecord(ctx, m.ID, src.Kind)
	if err != nil {
		return cdcsource.Problem(err)
	}
	d := decideDriver(src.Kind, recorded, byServer, acked)
	if d.refusal != nil {
		return d.refusal
	}
	if d.record != "" {
		if err := rec.RecordDriver(ctx, m.ID, src.Kind, d.record); err != nil {
			return cdcsource.Problem(err)
		}
	}
	return nil
}
