// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package clusterupgrade is the task `cluster.upgrade` of phase 19: the run that upgrades every server of a cluster, one at a time, through the root helper of each
// server, and then migrates the system database and updates the extensions (design `cluster-upgrade-phase19.md`, section 9; ADR 0038 and 0039).
//
// This package holds the step list and the logic of every step. It reaches the cluster only through the interface Cluster, so that the steps are tested with a fake
// of the helpers and of the instances (the real implementation, with the store of files, the GitHub client and the internal calls, is increment C1 and is not here).
//
// THE STEP LIST IS A COMPATIBILITY CONTRACT. A run that was started by one release is resumed by the leader of the next one, which runs the rest with its own code, so
// the names and the order of the steps must not change under the kind `cluster.upgrade`: a change is a new kind (`cluster.upgrade.v2`). The test
// TestStepListIsFrozen compares the list with testdata/steps.golden.
package clusterupgrade

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Kind is the task kind, and the subject of every run (one unfinished upgrade at a time).
const (
	Kind        = "cluster.upgrade"
	SubjectType = "cluster"
	SubjectID   = "upgrade"
)

// KindImage is the task kind of the run of a cluster whose servers run from the container image (design kubernetes-upgrade-image-run.md): the same code as Kind, with
// no files to receive and with "Await image on <server>" where the package run installs. It has its own frozen step list.
const KindImage = "cluster.upgrade.image"

// VariantImage is the value of Input.Variant of an image run; the package run has none.
const VariantImage = "image"

// MaxServers is the largest cluster a run is built for (the step list has three steps per server).
const MaxServers = 64

// MaxFilesPerServer is the largest set of packages that the helper takes in one transaction.
const MaxFilesPerServer = 8

// Server is one server of the run with the set of files that its own helper installs.
type Server struct {
	// ID is the server id of the cluster (an address, as everywhere in the contract).
	ID string `json:"id"`
	// Platform is the key of the upgrade manifest for this server: the distribution family and the architecture ("deb-amd64" on Ubuntu, "deb12-amd64" and "deb13-amd64" on Debian, "el9-amd64", "fc45-amd64"); the files of the set are what the manifest lists under it.
	Platform string `json:"platform"`
	// Files are the names of the files of the set, as they are in the store (at most MaxFilesPerServer).
	Files []string `json:"files"`
}

// Input is the input of the task: everything the run needs, decided at the start and never read again from anywhere else.
type Input struct {
	// Version is the target version, three numbers separated by dots.
	Version string `json:"version"`
	// Servers is the order of the run, decided at the start: the servers of the manager leader last (see OrderServers).
	Servers []Server `json:"servers"`
	// SysdbVersion is the schema version of the system database that the target release needs (from its manifest); the migration step compares what it reads back.
	SysdbVersion int `json:"sysdbVersion"`
	// AcceptOutageGroups are the groups whose outage the administrator accepted at the start.
	AcceptOutageGroups []int64 `json:"acceptOutageGroups,omitempty"`
	// AcceptVisibilityGap says that the administrator accepted the gap of the databases in an atomic visibility mode above off.
	AcceptVisibilityGap bool `json:"acceptVisibilityGap,omitempty"`
	// Variant is VariantImage for a run of the kind KindImage and empty for the package run. An image run has no platform and no files for its servers.
	Variant string `json:"variant,omitempty"`
	// Driver, ApprovedBy and ImageDigest come with the start of an image run: who starts it (operator), the Kubernetes user that approved it and the digest of the image that was approved. They are kept
	// in the audit event of the start and are not used by any step.
	Driver      string `json:"driver,omitempty"`
	ApprovedBy  string `json:"approvedBy,omitempty"`
	ImageDigest string `json:"imageDigest,omitempty"`
}

// IsImage says that the input is the one of an image run.
func (in Input) IsImage() bool { return in.Variant == VariantImage }

var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)

// ValidVersion reports whether s is a version of three numbers.
func ValidVersion(s string) bool { return versionRE.MatchString(s) }

// Validate checks an input the way the start does, and the step list does again: a list that cannot be built is not a task.
func (in Input) Validate() error {
	if !ValidVersion(in.Version) {
		return fmt.Errorf("the target version %q is not three numbers separated by dots", in.Version)
	}
	if in.Variant != "" && in.Variant != VariantImage {
		return fmt.Errorf("the variant %q of the upgrade is not known", in.Variant)
	}
	if len(in.Servers) == 0 || len(in.Servers) > MaxServers {
		return fmt.Errorf("the run needs between 1 and %d servers, not %d", MaxServers, len(in.Servers))
	}
	seen := map[string]bool{}
	for _, s := range in.Servers {
		switch {
		case s.ID == "" || strings.TrimSpace(s.ID) != s.ID || strings.ContainsAny(s.ID, "\x00\r\n\t"):
			return fmt.Errorf("a server id %q is empty or has white space or control characters", s.ID)
		case seen[s.ID]:
			return fmt.Errorf("server %s is listed twice", s.ID)
		case in.IsImage() && (len(s.Files) != 0 || s.Platform != ""):
			return fmt.Errorf("server %s of an image run has a platform or files: an image has neither", s.ID)
		case !in.IsImage() && (len(s.Files) == 0 || len(s.Files) > MaxFilesPerServer):
			return fmt.Errorf("server %s has %d files in its set, not between 1 and %d", s.ID, len(s.Files), MaxFilesPerServer)
		case !in.IsImage() && s.Platform == "":
			return fmt.Errorf("server %s has no platform", s.ID)
		}
		seen[s.ID] = true
	}
	if in.SysdbVersion < 0 {
		return fmt.Errorf("the schema version %d is negative", in.SysdbVersion)
	}
	return nil
}

// OrderServers is the order of the run: the server that holds the manager leader (which is also the primary of group 0) is upgraded last, because its own install
// restarts the kingresd that runs the task; the others are in the order of their ids. A leader that is not among the servers changes nothing.
func OrderServers(servers []Server, leaderServer string) []Server {
	out := append([]Server(nil), servers...)
	sort.SliceStable(out, func(i, j int) bool {
		li, lj := out[i].ID == leaderServer, out[j].ID == leaderServer
		if li != lj {
			return lj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

var keyChars = regexp.MustCompile(`[^a-z0-9._+-]+`)

// RequestKey is the key under which the helper of a server remembers the install of this run: `upgrade-<task>-s<position>-<server id>`, cut to the characters and the
// length the helper accepts. The position keeps two ids that cut to the same text apart. The same input gives the same key, so a leader that takes over asks
// the helper about the install that the one before it started.
func RequestKey(taskID int64, position int, serverID string) string {
	id := strings.Trim(keyChars.ReplaceAllString(strings.ToLower(serverID), "-"), "-")
	k := fmt.Sprintf("upgrade-%d-s%d-%s", taskID, position, id)
	if len(k) > 96 {
		k = k[:96]
	}
	return strings.TrimRight(k, "-._+")
}

type inputKey struct{}

// WithInput returns a context that carries the input of the run that makes the call. Every step of the run is given such a context, so a Cluster whose methods take no input
// (the verify of a server, the clean of the store) still knows which release and which servers the run is about; it never reads them from anywhere else.
func WithInput(ctx context.Context, in Input) context.Context {
	return context.WithValue(ctx, inputKey{}, in)
}

// InputFrom returns the input of the run that makes the call.
func InputFrom(ctx context.Context) (Input, bool) {
	in, ok := ctx.Value(inputKey{}).(Input)
	return in, ok
}
