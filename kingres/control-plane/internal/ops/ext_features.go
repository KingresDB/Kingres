// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"regexp"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

var extNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// The feature set of a database (design, "Feature sets and mutual locks"). Until the sharding extension has the view kingres.feature_set, kingresd answers
// from what it can read: the use of each feature from the catalogues, and the locks from the installed extensions joined to the registry's locks. The
// answer says so (source catalogues, basis per feature); when the view exists, source is extensionView and the view is the authority.

// GetDatabaseFeatureSet is getDatabaseFeatureSet.
func (o *Ops) GetDatabaseFeatureSet(ctx context.Context, db string) (api.DatabaseFeatureSet, error) {
	out := api.DatabaseFeatureSet{DatabaseName: db, Source: "catalogues", Features: []api.FeatureState{}}
	if err := o.checkDatabase(ctx, db); err != nil {
		return out, err
	}
	g := o.gather(ctx, db, nil)
	out.Partial, out.MissingServers = len(g.missing) > 0, g.missing
	use, err := o.featureUseAll(ctx, db, g)
	if err != nil {
		use = nil
		o.Log.Warn("reading the use of the features failed", "database", db, "error", err)
	}
	locks := map[string]string{} // feature to the extension that locks it
	reasons := map[string]string{}
	for _, l := range lockedBy(o.registry(), g) {
		e, _ := o.registry().Lookup(l.name)
		for _, ft := range extregistry.Features {
			if l.features[ft] && locks[ft] == "" {
				locks[ft] = l.name
				reasons[ft] = e.Reason
				for _, c := range e.Conflicts {
					if c.Feature == ft {
						reasons[ft] = c.Text
					}
				}
			}
		}
	}
	for _, ft := range extregistry.Features {
		fs := api.FeatureState{Feature: ft, State: "unknown", InUseObjects: []string{}, Basis: "notAvailable"}
		if u, ok := use[ft]; ok && u.Known {
			fs.Known, fs.Basis, fs.State = true, "catalogues", "free"
			n := u.Count
			fs.InUseCount = &n
			fs.InUseObjects = firstN(nzs(u.Objects), 20)
			if n > 0 {
				fs.State = "inUse"
			}
		}
		if by := locks[ft]; by != "" {
			fs.State, fs.LockedBy = "locked", strp(by)
			if r := reasons[ft]; r != "" {
				fs.LockReason = strp(r)
			}
		}
		out.Features = append(out.Features, fs)
	}
	return out, nil
}

// ClusterUnsupported reports what makes the cluster unsupported by the project: the escape hatch for unlisted extensions is on in the configuration file.
func (o *Ops) ClusterUnsupported() (bool, []string) {
	var reasons []string
	if o.ExtAllowUnlisted {
		reasons = append(reasons, "The configuration file of this server allows extensions that the registry does not list (extensions-allow-unlisted); such extensions are not supported by the project.")
	}
	if o.ExtTestHook != "" {
		reasons = append(reasons, "This kingresd was built for the tests and adds the library "+o.ExtTestHook+" to the registry (KINGRES_TEST_PRELOAD_LIBRARY); it must not run a production cluster.")
	}
	if len(reasons) == 0 {
		return false, []string{}
	}
	return true, reasons
}
