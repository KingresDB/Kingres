// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"errors"
	"sort"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// DebeziumTest is what the test of a source of a Debezium kind (MySQL, MariaDB, SQL Server, Oracle, Db2) needs from kingresd. The test runs on the server that makes the request, the
// leader, which is the server that would run the mirror (design section 18).
type DebeziumTest struct {
	// Address applies the address rule of the product to the source's host (the same rule as the start).
	Address func(ctx context.Context, host string) error
	// Servers is the report of every server (listCdcServers).
	Servers func(ctx context.Context) ([]api.CdcServer, error)
	// Probe opens a read-only observer session of the local runner against the source (the retention and the head of its log) and ends it. It connects to the source with the stored
	// login, so a refused login, a missing privilege or a log that is off is the runner's error. It writes nothing at the source.
	Probe func(ctx context.Context, src cdcstore.Source) error
}

// The source kinds whose JDBC driver is not part of the package (the administrator adds it with kingres-cdc-driver, kind oracle, db2 or mysql).
var driverKind = map[string]string{"mysql": "mysql", "oracle": "oracle", "db2": "db2"}

// Test answers testCdcSource for a source of a Debezium kind. The checks, in order: the address; on every server the package, the driver (for the kinds that need one) and the runner
// socket; then, only when all of those hold, the session against the source. The code is "ok" or the name of the first check that failed, and for the session the code of the runner's
// error (a closed list of the runner). A server that cannot be read is a 503, never a pass.
func (t DebeziumTest) Test(ctx context.Context, src cdcstore.Source) (api.CdcSourceTest, error) {
	out := api.CdcSourceTest{Code: "ok", Checks: []api.CdcSourceCheck{}}
	fail := func(name string) {
		if out.Code == "ok" {
			out.Code = name
		}
	}
	add := func(name string, ok bool, server string) {
		c := api.CdcSourceCheck{Name: name, OK: ok}
		if server != "" {
			c.ServerID = &server
		}
		out.Checks = append(out.Checks, c)
		if !ok {
			fail(name)
		}
	}
	add("address", t.Address == nil || t.Address(ctx, src.Host) == nil, "")
	list, err := t.Servers(ctx)
	if err != nil {
		return api.CdcSourceTest{}, problem.New(problem.ServiceUnavailable, "The servers cannot be asked what they can run right now.").WithRetryAfter(5)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ServerID < list[j].ServerID })
	// a server that could not be asked (down, or a release that does not know the call yet) is named as that, not as a server without the package; it fails the test all the same
	var asked []api.CdcServer
	for _, sv := range list {
		if sv.Unreported {
			add("server_unreachable", false, sv.ServerID)
			continue
		}
		asked = append(asked, sv)
	}
	list = asked
	for _, sv := range list {
		add("package", sv.PackageVersion != nil, sv.ServerID)
	}
	if k := driverKind[src.Kind]; k != "" {
		for _, sv := range list {
			has := false
			for _, d := range sv.Drivers {
				has = has || (d.Kind == k && d.Digest != "")
			}
			add("driver", has, sv.ServerID)
		}
	}
	for _, sv := range list {
		add("runner", sv.Socket != nil, sv.ServerID)
	}
	if out.Code != "ok" {
		return out, nil
	}
	if err := t.Probe(ctx, src); err != nil {
		var re *cdcframe.Error
		if errors.As(err, &re) && re.Code != "" {
			add("source", false, "")
			out.Code = re.Code
		} else {
			add("source", false, "")
		}
		return out, nil
	}
	add("source", true, "")
	return out, nil
}
