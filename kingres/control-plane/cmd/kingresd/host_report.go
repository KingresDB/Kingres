// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"strconv"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/hostcheck"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
)

// callHostReport is the internal call of the host report (phase 20, design section 16): the leader asks each server for its huge pages and memory
// settings. The answer reads /proc and /sys, and the settings of the running instances; it starts no process.
const callHostReport = "POST /host/report"

// localHostReport is the report of this machine: the host files, and for every running instance what PostgreSQL says about its huge pages
// (huge_pages, huge_pages_status, shared_memory_size_in_huge_pages). The planned figure of a scratch directory is not read in this release
// (plannedSource is none), and an instance that cannot be asked shows no need.
func localHostReport(ctx context.Context, svc *cluster.Service) hostcheck.HugePagesInfo {
	h := hostcheck.Read("")
	type inst struct {
		id     int
		needed *int64
	}
	var list []inst
	setting, status := "", "unknown"
	on, off := false, false
	for _, id := range svc.Manager().IDs() {
		if up, err := svc.Manager().Running(ctx, id); err != nil || !up {
			continue
		}
		c, err := svc.InstanceConn(ctx, id, "postgres")
		if err != nil {
			list = append(list, inst{id: id})
			continue
		}
		in := inst{id: id}
		rows, err := c.Query(ctx, `SELECT name, setting FROM pg_catalog.pg_settings WHERE name IN ('huge_pages', 'huge_pages_status', 'shared_memory_size_in_huge_pages')`)
		if err == nil {
			for rows.Next() {
				var name, v string
				if rows.Scan(&name, &v) != nil {
					continue
				}
				switch name {
				case "huge_pages":
					setting = v
				case "huge_pages_status":
					on, off = on || v == "on", off || v == "off"
				case "shared_memory_size_in_huge_pages":
					if n, perr := strconv.ParseInt(v, 10, 64); perr == nil && n >= 0 {
						in.needed = &n
					}
				}
			}
			rows.Close()
		}
		_ = c.Close(context.WithoutCancel(ctx))
		list = append(list, in)
	}
	var need []int64
	for _, in := range list {
		if in.needed != nil {
			need = append(need, *in.needed)
		}
	}
	out := h.Info(need)
	out.Instances = out.Instances[:0]
	for _, in := range list {
		out.Instances = append(out.Instances, hostcheck.InstancePages{InstanceID: in.id, NeededPages: in.needed, PlannedSource: "none"})
	}
	if setting != "" {
		out.HugePagesSetting = setting
	}
	switch {
	case on && !off:
		status = "on"
	case off && !on:
		status = "off"
	}
	out.Status = status
	return out
}

// hostRemote reads the host report of a server: this machine's own directly, another server's over the internal API.
type hostRemote struct {
	self   string
	svc    *cluster.Service
	client *peerclient.Client
}

func (h hostRemote) HostReport(ctx context.Context, server string) (hostcheck.HugePagesInfo, error) {
	if server == h.self {
		return localHostReport(ctx, h.svc), nil
	}
	var out hostcheck.HugePagesInfo
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := h.client.Do(ctx, server, "POST", "/host/report", struct{}{}, &out)
	return out, err
}
