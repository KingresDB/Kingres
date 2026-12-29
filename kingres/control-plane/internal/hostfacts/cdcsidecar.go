// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package hostfacts

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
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
	RunnerFailures   int64  `json:"runnerFailures"`
	LastRunnerExit   string `json:"lastRunnerExit"`
	LastRunnerExitAt string `json:"lastRunnerExitAt"`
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
	path := r.CdcSidecarReportPath()
	b, err := readSmall(path)
	if err != nil {
		out.Socket = nil // no file yet: the sidecar has not started, which is normal for a moment
		return out
	}
	if len(b) >= maxFile {
		warnReportOnce("the report of the runner sidecar is larger than the limit and is ignored", path)
		out.Socket = nil
		return out
	}
	var rep CdcSidecarReport
	if err := json.Unmarshal(b, &rep); err != nil {
		warnReportOnce("the report of the runner sidecar is not valid JSON and is ignored", path)
		out.Socket = nil
		return out
	}
	if rep.Schema != 1 || rep.Version == "" {
		warnReportOnce(fmt.Sprintf("the report of the runner sidecar has schema %d (this server reads schema 1) or no version and is ignored", rep.Schema), path)
		out.Socket = nil
		return out
	}
	at, err := time.Parse(time.RFC3339, rep.At)
	if err != nil {
		warnReportOnce("the report of the runner sidecar has no valid time and is ignored", path)
		out.Socket = nil
		return out
	}
	// older than the limit, or dated more than a minute ahead of this server's clock (a clock that is far off must not keep a dead sidecar looking alive)
	if d := now().Sub(at); d > CdcReportMaxAge || d < -CdcReportMaxFuture {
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
	f := rep.RunnerFailures
	out.RunnerFailures = &f
	out.RunnerFailing = f >= api.CdcRunnerFailingAfter
	if rep.LastRunnerExit != "" {
		e, ea := rep.LastRunnerExit, rep.LastRunnerExitAt
		out.LastRunnerExit = &e
		if ea != "" {
			out.LastRunnerExitAt = &ea
		}
	}
	return out
}

// CdcReportMaxFuture is how far ahead of this server's clock a report may be dated.
const CdcReportMaxFuture = 60 * time.Second

var (
	reportWarnMu   sync.Mutex
	reportWarnLast = map[string]time.Time{}
)

// warnReportOnce logs a problem of the report at most once in ten minutes for each text, so that a report that stays wrong is said once and not at every poll.
func warnReportOnce(msg, path string) {
	reportWarnMu.Lock()
	defer reportWarnMu.Unlock()
	if t, ok := reportWarnLast[msg]; ok && time.Since(t) < 10*time.Minute {
		return
	}
	reportWarnLast[msg] = time.Now()
	slog.Warn(msg, "file", path)
}
