// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package kingres

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

// The operations of the tag Upgrade that the operator calls (the closed table, design 16.6 and the image run design section 5): the reads of the status, the releases and the settings,
// the preflight, the fetch of a release that the administrator allowed, and the start. Pause, resume, cancel and every other operation of the tag are refused before a request is made.

// UpgradeStatus reads getUpgradeStatus.
func (c *Client) UpgradeStatus(ctx context.Context, id, bearer string) (upgrade.StatusInfo, error) {
	var s struct {
		State         string `json:"state"`
		TargetVersion string `json:"targetVersion"`
		ImageRun      bool   `json:"imageRun"`
		Variant       string `json:"variant"`
		TaskID        *int64 `json:"taskId"`
		Awaiting      *struct {
			ServerID string    `json:"serverId"`
			Since    time.Time `json:"since"`
		} `json:"awaiting"`
		Servers []struct {
			ServerID     string `json:"serverId"`
			Version      string `json:"version"`
			FromImage    bool   `json:"fromImage"`
			Orchestrator string `json:"orchestrator"`
		} `json:"servers"`
	}
	if _, err := c.do(ctx, "getUpgradeStatus", http.MethodGet, id, "/upgrade", reqOpts{bearer: bearer}, nil, &s); err != nil {
		return upgrade.StatusInfo{}, err
	}
	out := upgrade.StatusInfo{State: s.State, Target: s.TargetVersion, ImageRun: s.ImageRun, Variant: s.Variant}
	if s.TaskID != nil {
		out.TaskID = *s.TaskID
	}
	if s.Awaiting != nil {
		out.Awaiting = &upgrade.Awaiting{Server: s.Awaiting.ServerID, Since: s.Awaiting.Since}
	}
	for _, x := range s.Servers {
		out.Servers = append(out.Servers, upgrade.ServerInfo{ID: x.ServerID, Version: x.Version, FromImage: x.FromImage, Orchestrator: x.Orchestrator})
	}
	return out, nil
}

// UpgradePreflight reads getUpgradePreflight for the start of the operator.
func (c *Client) UpgradePreflight(ctx context.Context, id, bearer, version string) (upgrade.Preflight, error) {
	var p struct {
		Checks []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"checks"`
		Groups []struct {
			GroupID            int64 `json:"groupId"`
			SynchronousStandby bool  `json:"synchronousStandby"`
		} `json:"groups"`
		VisibilityDatabases []string `json:"visibilityDatabases"`
		Startable           bool     `json:"startable"`
	}
	if _, err := c.do(ctx, "getUpgradePreflight", http.MethodPost, id, "/upgrade/preflight", reqOpts{bearer: bearer}, map[string]any{"version": version, "driver": "operator"}, &p); err != nil {
		return upgrade.Preflight{}, err
	}
	out := upgrade.Preflight{Startable: p.Startable, VisibilityDatabases: p.VisibilityDatabases}
	for _, k := range p.Checks {
		out.Checks = append(out.Checks, upgrade.Check{ID: k.ID, Status: k.Status, Reason: k.Reason})
	}
	for _, g := range p.Groups {
		if !g.SynchronousStandby {
			out.GroupsWithoutStandby = append(out.GroupsWithoutStandby, g.GroupID)
		}
	}
	return out, nil
}

// UpgradeRelease reads listUpgradeReleases and getUpgradeSettings: whether the release of the version is stored and verified, and whether the cluster may fetch one by itself.
func (c *Client) UpgradeRelease(ctx context.Context, id, bearer, version string) (upgrade.ReleaseState, error) {
	var l struct {
		Items []struct {
			Version  string `json:"version"`
			Stored   bool   `json:"stored"`
			Verified bool   `json:"verified"`
		} `json:"items"`
	}
	if _, err := c.do(ctx, "listUpgradeReleases", http.MethodGet, id, "/upgrade/releases", reqOpts{bearer: bearer}, nil, &l); err != nil {
		return upgrade.ReleaseState{}, err
	}
	var s struct {
		FetchEnabled bool `json:"fetchEnabled"`
	}
	if _, err := c.do(ctx, "getUpgradeSettings", http.MethodGet, id, "/upgrade/settings", reqOpts{bearer: bearer}, nil, &s); err != nil {
		return upgrade.ReleaseState{}, err
	}
	out := upgrade.ReleaseState{FetchEnabled: s.FetchEnabled}
	for _, r := range l.Items {
		if r.Version == version {
			out.Stored, out.Verified = r.Stored, r.Verified
		}
	}
	return out, nil
}

// FetchUpgradeRelease asks the cluster to fetch a release (the task upgrade.fetch). The caller has read that the administrator allowed it: the operator never changes the setting.
func (c *Client) FetchUpgradeRelease(ctx context.Context, id, bearer, version string) error {
	_, err := c.do(ctx, "fetchUpgradeRelease", http.MethodPost, id, "/upgrade/releases/"+version+"/fetch", reqOpts{bearer: bearer}, nil, nil)
	return err
}

// StartUpgrade starts the run of an image cluster: the driver is always operator.
func (c *Client) StartUpgrade(ctx context.Context, id, bearer string, b upgrade.StartBody) (int64, error) {
	groups := b.AcceptOutageGroups
	if groups == nil {
		groups = []int64{}
	}
	var t struct {
		ID int64 `json:"id"`
	}
	_, err := c.do(ctx, "startUpgrade", http.MethodPost, id, "/upgrade/runs", reqOpts{bearer: bearer}, map[string]any{
		"version": b.Version, "confirm": b.Version, "confirmBackup": b.ConfirmBackup, "acceptOutageGroups": groups, "acceptVisibilityGap": b.AcceptVisibilityGap,
		"driver": "operator", "approvedBy": b.ApprovedBy, "imageDigest": b.ImageDigest}, &t)
	return t.ID, err
}

// UpgradeTask reads the task of a run: its state, and the text that says why it is paused or failed.
func (c *Client) UpgradeTask(ctx context.Context, id, bearer string, taskID int64) (string, string, error) {
	var t struct {
		State  string `json:"state"`
		Detail string `json:"detail"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if _, err := c.do(ctx, "getTask", http.MethodGet, id, "/tasks/"+strconv.FormatInt(taskID, 10), reqOpts{bearer: bearer}, nil, &t); err != nil {
		return "", "", err
	}
	msg := t.Detail
	if t.Error != nil && t.Error.Message != "" {
		msg = t.Error.Message
	}
	return t.State, msg, nil
}

// upgradeAPI joins the calls above and the Task read of the run into the interface of the driver.
type upgradeAPI struct{ *Client }

// Task reads a run's task (the text is the detail of a paused task or the error of a failed one).
func (u upgradeAPI) Task(ctx context.Context, id, bearer string, taskID int64) (string, string, error) {
	return u.UpgradeTask(ctx, id, bearer, taskID)
}

// UpgradeAPI is the Client as the REST driver needs it.
func (c *Client) UpgradeAPI() upgrade.API { return upgradeAPI{c} }

var _ upgrade.API = upgradeAPI{}
