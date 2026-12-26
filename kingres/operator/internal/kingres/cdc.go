// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package kingres

import (
	"context"
	"errors"
	"net/http"
)

// Change data capture on Kubernetes (design docs/design/cdc-kubernetes.md, section 7): the operator reads what the runner sidecar of each server reports and how many mirrors are
// active. It runs no mirror, creates no source and holds no source credential (K7, K-g): the two operations are read-only, and a cluster whose product switch cdc.enabled is off
// answers 403 cdc_disabled, which is not an error here.

// ErrCdcDisabled says that the product's own switch of change data capture is off (403 cdc_disabled): no mirror can exist.
var ErrCdcDisabled = errors.New("change data capture is switched off in the cluster (cdc_disabled)")

// CdcDriver is a driver as a sidecar reports it.
type CdcDriver struct {
	Kind, File, Version, Digest string
}

// CdcServer is one entry of listCdcServers. A member that the server did not report is its zero value; Reported is false when every member is null (the leader could not ask that server).
type CdcServer struct {
	ServerID       string
	PackageVersion string
	HasRuntime     bool
	HasSocket      bool
	Drivers        []CdcDriver
	Runners        int
	MaxRunners     int
	Reported       bool
	// RunnerFailing is the sidecar's own word that its runners keep failing (three failed runs in a row, in the last ten minutes); LastRunnerExit says how the last one ended.
	RunnerFailing  bool
	LastRunnerExit string
}

// CdcMirrors counts the mirrors by what matters to the operator.
type CdcMirrors struct {
	// Active is every mirror that holds a runner or a position at its source: every state except draft, preflight, ready, stopped, finished and failed (the list of kingres_cp.p25_active_state).
	Active int
	// Paused is the mirrors in the state paused.
	Paused int
}

func cdcDisabled(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusForbidden && ae.Code == "cdc_disabled"
}

// CdcServers reads what each server's sidecar reports.
func (c *Client) CdcServers(ctx context.Context, id, bearer string) ([]CdcServer, error) {
	var p struct {
		Items []struct {
			ServerID       string  `json:"serverId"`
			PackageVersion *string `json:"packageVersion"`
			Runtime        *struct {
				Version string `json:"version"`
			} `json:"runtime"`
			Drivers []struct {
				Kind    string `json:"kind"`
				File    string `json:"file"`
				Version string `json:"version"`
				Digest  string `json:"digest"`
			} `json:"drivers"`
			Socket          *string `json:"socket"`
			Runners         []int64 `json:"runners"`
			FreeMemoryBytes *int64  `json:"freeMemoryBytes"`
			MaxRunners      *int    `json:"maxRunners"`
			RunnerFailing   bool    `json:"runnerFailing"`
			LastRunnerExit  *string `json:"lastRunnerExit"`
		} `json:"items"`
	}
	if _, err := c.do(ctx, "listCdcServers", http.MethodGet, id, "/cdc/servers", reqOpts{bearer: bearer}, nil, &p); err != nil {
		if cdcDisabled(err) {
			return nil, ErrCdcDisabled
		}
		return nil, err
	}
	out := make([]CdcServer, 0, len(p.Items))
	for _, it := range p.Items {
		s := CdcServer{ServerID: it.ServerID, HasRuntime: it.Runtime != nil, HasSocket: it.Socket != nil, Runners: len(it.Runners)}
		if it.PackageVersion != nil {
			s.PackageVersion = *it.PackageVersion
		}
		if it.MaxRunners != nil {
			s.MaxRunners = *it.MaxRunners
		}
		for _, d := range it.Drivers {
			s.Drivers = append(s.Drivers, CdcDriver{Kind: d.Kind, File: d.File, Version: d.Version, Digest: d.Digest})
		}
		s.RunnerFailing = it.RunnerFailing
		if it.LastRunnerExit != nil {
			s.LastRunnerExit = *it.LastRunnerExit
		}
		s.Reported = it.PackageVersion != nil || it.Runtime != nil || it.Socket != nil || it.FreeMemoryBytes != nil || it.MaxRunners != nil
		out = append(out, s)
	}
	return out, nil
}

// CdcMirrorCounts counts the mirrors of the cluster.
func (c *Client) CdcMirrorCounts(ctx context.Context, id, bearer string) (CdcMirrors, error) {
	var p struct {
		Items []struct {
			State string `json:"state"`
		} `json:"items"`
	}
	if _, err := c.do(ctx, "listCdcMirrors", http.MethodGet, id, "/cdc/mirrors", reqOpts{bearer: bearer}, nil, &p); err != nil {
		if cdcDisabled(err) {
			return CdcMirrors{}, nil
		}
		return CdcMirrors{}, err
	}
	var m CdcMirrors
	for _, it := range p.Items {
		switch it.State {
		case "draft", "preflight", "ready", "stopped", "finished", "failed", "":
		default:
			m.Active++
			if it.State == "paused" {
				m.Paused++
			}
		}
	}
	return m, nil
}
