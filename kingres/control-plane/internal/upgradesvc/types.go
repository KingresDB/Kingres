// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgradesvc is the service behind the 20 operations of the tag Upgrade (contract 0.39.0, phase 19): the settings, the releases, the
// keys, the preflight, the start and the control of a run, the state of the cluster, and the upload of release files. The HTTP layer is thin: it reads the request, asks
// the service and writes the answer. The service owns the rules (what is refused, with which problem code) and reaches everything else through interfaces, so that it is
// tested with fakes and with the system database of a private PostgreSQL.
package upgradesvc

import "time"

// Settings is the setting of the check for a newer release.
type Settings struct {
	CheckEnabled         bool `json:"checkEnabled"`
	CheckIntervalSeconds int  `json:"checkIntervalSeconds"`
	FetchEnabled         bool `json:"fetchEnabled"`
}

// DefaultSettings is what a cluster has until an administrator changes it: nothing is asked of GitHub and nothing is fetched.
func DefaultSettings() Settings {
	return Settings{CheckEnabled: false, CheckIntervalSeconds: 86400, FetchEnabled: false}
}

// ServerState is one server as the page shows it.
type ServerState struct {
	ServerID      string   `json:"serverId"`
	Name          string   `json:"name,omitempty"`
	Version       string   `json:"version"`
	Platform      string   `json:"platform"`
	Packages      []string `json:"packages"`
	HelperVersion string   `json:"helperVersion,omitempty"`
	HelperPresent bool     `json:"helperPresent"`
	StoreVerified bool     `json:"storeVerified"`
	Keys          []string `json:"keys,omitempty"`
	// FromImage says that the server runs from the container image; Orchestrator is none or kubernetes (what the server says of itself).
	FromImage    bool   `json:"fromImage"`
	Orchestrator string `json:"orchestrator,omitempty"`
}

// Release is a release that the cluster may be upgraded to.
type Release struct {
	Version     string     `json:"version"`
	Source      string     `json:"source"`
	PublishedAt *time.Time `json:"publishedAt,omitempty"`
	Notes       string     `json:"notes,omitempty"`
	Stored      bool       `json:"stored"`
	Verified    bool       `json:"verified"`
	SignedBy    string     `json:"signedBy,omitempty"`
}

// ReleaseList is the answer of listUpgradeReleases and checkUpgrade.
type ReleaseList struct {
	Items     []Release  `json:"items"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

// Status is the answer of getUpgradeStatus.
type Status struct {
	State           string        `json:"state"`
	TargetVersion   string        `json:"targetVersion,omitempty"`
	Servers         []ServerState `json:"servers"`
	Available       *Release      `json:"available,omitempty"`
	TaskID          *int64        `json:"taskId,omitempty"`
	PointOfNoReturn bool          `json:"pointOfNoReturn"`
	// ImageRun says that every server has the image run (the kind cluster.upgrade.image); Variant is the variant of the run that is on (packages or image), empty when none.
	// Awaiting is set only while an image run waits for a server to run the new image.
	ImageRun bool      `json:"imageRun"`
	Variant  string    `json:"variant,omitempty"`
	Awaiting *Awaiting `json:"awaiting,omitempty"`
	// Method says how a cluster that runs from the container image is upgraded; empty for a cluster of packages (or a mixed one).
	Method string `json:"method,omitempty"`
}

// The values of Status.Method.
const (
	MethodContainerImage     = "containerImage"
	MethodKubernetesOperator = "kubernetesOperator"
)

// ImageMethod is the method of a cluster of these servers: empty unless every one runs from the container image.
func ImageMethod(servers []ServerState) string {
	operator := true
	for _, s := range servers {
		if !s.FromImage {
			return ""
		}
		operator = operator && s.Orchestrator == "kubernetes"
	}
	switch {
	case len(servers) == 0:
		return ""
	case operator:
		return MethodKubernetesOperator
	}
	return MethodContainerImage
}

// Awaiting is the server that an image run waits for and the identity of this wait (it changes with every pause and resume of the run).
type Awaiting struct {
	ServerID string    `json:"serverId"`
	Since    time.Time `json:"since"`
}

// Check is one line of the preflight.
type Check struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// GroupPause is the expected pause of the writes of a group.
type GroupPause struct {
	GroupID              int64 `json:"groupId"`
	ExpectedPauseSeconds *int  `json:"expectedPauseSeconds,omitempty"`
	SynchronousStandby   bool  `json:"synchronousStandby"`
}

// Preflight is the answer of getUpgradePreflight.
type Preflight struct {
	Version             string       `json:"version"`
	Checks              []Check      `json:"checks"`
	Groups              []GroupPause `json:"groups"`
	VisibilityDatabases []string     `json:"visibilityDatabases"`
	Startable           bool         `json:"startable"`
}

// StartRequest is the body of startUpgrade.
type StartRequest struct {
	Version             string  `json:"version"`
	Confirm             string  `json:"confirm"`
	ConfirmBackup       bool    `json:"confirmBackup"`
	AcceptOutageGroups  []int64 `json:"acceptOutageGroups"`
	AcceptVisibilityGap bool    `json:"acceptVisibilityGap"`
	// Driver is "console" (the default) or "operator". The operator of Kubernetes starts the run of a cluster that runs from the image and sends who approved it and the digest
	// of the image it approved; both are kept in the audit event of the start.
	Driver      string `json:"driver,omitempty"`
	ApprovedBy  string `json:"approvedBy,omitempty"`
	ImageDigest string `json:"imageDigest,omitempty"`
}

// ClearRequest is the body of declareUpgradeConsistent.
type ClearRequest struct {
	Force   bool     `json:"force"`
	Confirm string   `json:"confirm"`
	Servers []string `json:"servers"`
}

// KeyServer is the state of a key on one server.
type KeyServer struct {
	ServerID string `json:"serverId"`
	State    string `json:"state"`
}

// Key is a release key.
type Key struct {
	Fingerprint string      `json:"fingerprint"`
	State       string      `json:"state"`
	Endorsed    bool        `json:"endorsed"`
	Servers     []KeyServer `json:"servers,omitempty"`
}

// KeyList is the answer of listUpgradeKeys.
type KeyList struct {
	Items []Key `json:"items"`
}

// CreateUploadRequest is the body of createUpgradeUpload.
type CreateUploadRequest struct {
	FileName  string `json:"fileName"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
}

// Upload is an upload of one release file.
type Upload struct {
	UploadID      string    `json:"uploadId"`
	State         string    `json:"state"`
	FileName      string    `json:"fileName"`
	SizeBytes     int64     `json:"sizeBytes"`
	Offset        int64     `json:"offset"`
	ChunkBytesMax int64     `json:"chunkBytesMax"`
	ChunkAlign    int64     `json:"chunkAlign"`
	SHA256        *string   `json:"sha256"`
	ExpiresAt     time.Time `json:"expiresAt"`
}
