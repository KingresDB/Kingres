// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"regexp"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// CdcCapabilityFromPackages is the real gate of switching cdc.enabled on (phase 25, C1 and section 23): the optional package of change data capture (kingres-cdc on Debian,
// kingres-pg<major>-cdc on RPM) must be installed on every server, and every server must be readable, because a server that cannot be read cannot be shown to have it. The
// facts of a server carry no field for the sealed state of its credential store, so the second list is always empty; the seal is checked where a secret is stored (unverified for
// the switch itself).
func (o *Ops) CdcCapabilityFromPackages(ctx context.Context) (noCapability, notSealed []string, err error) {
	states, missing := o.packageStates(ctx)
	for _, m := range missing {
		noCapability = append(noCapability, m.ServerID)
	}
	for _, s := range states {
		if !hasCdcPackage(s.Packages) {
			noCapability = append(noCapability, s.ServerID)
		}
	}
	return noCapability, nil, nil
}

func hasCdcPackage(pkgs []api.InstalledPackage) bool {
	for _, p := range pkgs {
		if p.Name == "kingres-cdc" || (strings.HasPrefix(p.Name, "kingres-pg") && strings.HasSuffix(p.Name, "-cdc")) {
			return true
		}
	}
	return false
}

// CdcCapabilityFromSidecars is the gate when the runner is the sidecar of the pod (Kubernetes, ADR 0086): every server must report a ready runner, that is a socket, a fresh
// report and the version of this server (a runner of another version is never started by kingresd; during an image run the state is expected and passes). A server that cannot be
// asked is listed too: it cannot be shown to have the runner.
func (o *Ops) CdcCapabilityFromSidecars(ctx context.Context) (noCapability, notSealed []string, err error) {
	servers, err := o.CdcServers(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range servers {
		if !CdcRunnerReady(s, o.CdcVersion) {
			noCapability = append(noCapability, s.ServerID)
		}
	}
	return noCapability, nil, nil
}

// CdcRunnerReady says that a server reports a runner it can start mirrors on: the socket exists, the package version is the report's and equals version (an empty version
// accepts any, for a build that does not know its own).
func CdcRunnerReady(s api.CdcServer, version string) bool {
	if s.Unreported || s.Socket == nil || s.PackageVersion == nil {
		return false
	}
	return version == "" || SameRelease(*s.PackageVersion, version)
}

var releaseRE = regexp.MustCompile(`\d+\.\d+\.\d+`)

// SameRelease compares the version of the sidecar's report with the version of kingresd by the three numbers (major.minor.patch): a leading "v", a "-pg18" suffix or build metadata
// on either side does not make two builds of one release differ. A string with no such numbers is compared as it is.
func SameRelease(a, b string) bool {
	x, y := releaseRE.FindString(a), releaseRE.FindString(b)
	if x == "" || y == "" {
		return a == b
	}
	return x == y
}
