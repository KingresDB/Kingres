// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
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
