// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package hostfacts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// On Kubernetes the runner is a sidecar container of the server's pod (design cdc-kubernetes.md, section 3, ADR 0086). The sidecar shares one directory with kingresd
// (an emptyDir mounted at /run/kingres-cdc in both containers): the launcher listens on runner.sock there and writes report.json, the report that kingresd cannot read from the
// package tree (the tree is in the other container). No secret is in it.

// CdcReportMaxAge is how old the report may be before the sidecar counts as absent (the launcher writes it every 30 s).
const CdcReportMaxAge = 120 * time.Second

// CdcSidecarReport is the content of report.json (schema 1).
type CdcSidecarReport struct {
	Schema   int    `json:"schema"`
	Version  string `json:"version"`
	Protocol int    `json:"protocol"`
	Runtime  *struct {
		Version string `json:"version"`
		Digest  string `json:"digest"`
	} `json:"runtime"`
	Drivers []struct {
		Kind    string `json:"kind"`
		File    string `json:"file"`
		Version string `json:"version"`
		Digest  string `json:"digest"`
	} `json:"drivers"`
	MaxRunners       int64  `json:"maxRunners"`
	MemoryLimitBytes *int64 `json:"memoryLimitBytes"`
	MemoryFreeBytes  *int64 `json:"memoryFreeBytes"`
	Runners          int64  `json:"runners"`
	At               string `json:"at"`
}

// CdcSidecarReportPath is the file the report is read from: KINGRES_CDC_REPORT, else report.json beside the socket.
func (r Reader) CdcSidecarReportPath() string {
	getenv := r.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if p := getenv("KINGRES_CDC_REPORT"); p != "" {
		return p
	}
	return filepath.Join(filepath.Dir(r.cdcSocketPath()), "report.json")
}

func (r Reader) cdcSocketPath() string {
	if r.CdcSocket != "" {
		return r.CdcSocket
	}
	getenv := r.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if p := getenv("KINGRES_CDC_SOCKET"); p != "" {
		return p
	}
	return DefaultCdcSocket
}

// CdcSidecarHost is the report of this server when its runner is the sidecar: the socket must exist and the report must be fresh and readable, else the runner is reported
// absent (no package version, no socket). Every value that cannot be read is nil. now is time.Now by default (tests).
func (r Reader) CdcSidecarHost(now func() time.Time) api.CdcServer {
	if now == nil {
		now = time.Now
	}
	out := api.CdcServer{Runners: []int64{}}
	sock := r.cdcSocketPath()
	if fi, err := os.Stat(sock); err == nil && fi.Mode()&os.ModeSocket != 0 {
		out.Socket = &sock
	}
	b, err := readSmall(r.CdcSidecarReportPath())
	if err != nil {
		out.Socket = nil
		return out
	}
	var rep CdcSidecarReport
	if err := json.Unmarshal(b, &rep); err != nil || rep.Schema != 1 || rep.Version == "" {
		out.Socket = nil
		return out
	}
	at, err := time.Parse(time.RFC3339, rep.At)
	if err != nil || now().Sub(at) > CdcReportMaxAge {
		out.Socket = nil
		return out
	}
	v := rep.Version
	out.PackageVersion = &v
	out.Runtime = rep.Runtime
	if rep.Drivers != nil {
		out.Drivers = rep.Drivers
	}
	out.FreeMemoryBytes = rep.MemoryFreeBytes
	if rep.MaxRunners > 0 {
		m := rep.MaxRunners
		out.MaxRunners = &m
	}
	return out
}
